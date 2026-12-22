package service

import (
	"context"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// RejectionReasonInvalidEntry is emitted when a ResourceEntry fails proto→repo
// conversion (entryFromProto): U+0000 in any text value, which the catalog
// cannot store; a missing domain or path; a catalog URI, joined from the two,
// that does not parse, carries userinfo, or names a host other than the domain;
// or terms or metadata that will not marshal. Like every per-entry verdict it
// refuses the whole submission, since a push is all or nothing, and it is
// reported twice: beside the entry's URI in the InvalidArgument message, and in
// the structured rejection log. CatalogPushRejection.Detail says which of these
// refusals also carry a detail.
const RejectionReasonInvalidEntry = "invalid_entry"

// RejectionReasonURIOwnedByOther is emitted when an entry's materialized URI is
// already owned by a DIFFERENT catalog row of the same tenant (a different
// resource_id), or when two entries in the same batch claim the same URI under
// different resource_ids. Within one tenant a URI belongs to exactly one row
// (UNIQUE (tenant_id, uri)): a re-push of the same resource updates in place,
// but a colliding-URI/different-resource_id push would shadow the incumbent
// row's terms in that tenant's discovery index, so it is rejected per-entry
// rather than allowed to overwrite. Another tenant may hold the same URI in its
// own row; that is not a conflict.
const RejectionReasonURIOwnedByOther = "uri_owned_by_other_resource"

// RejectionReasonURIMoved is emitted when an entry re-pushes an EXISTING
// resource_id under a DIFFERENT URI. The catalog URI is immutable per resource:
// a signed offer binds at execute via its Identity.canonical_url, so a URI move
// would free the old URI for another resource to claim, and a still-valid offer
// for the mover would then resolve to that other resource. The guarded upsert
// in the repository (surfaced as repo.ErrCatalogURIImmutable) is the race-safe
// backstop for the window between this precheck and the commit.
const RejectionReasonURIMoved = "uri_immutable_for_resource"

// rejectURIConflicts enforces the URI-ownership invariant before the
// batch upsert: within the selected tenant a URI belongs to exactly one
// resource_id. It partitions the already-classified accepted entries into those
// that may proceed and those that collide on URI with a row owned by a
// DIFFERENT resource_id — either an existing catalog row of the tenant or an
// earlier entry in the same batch.
//
// A re-push of the same resource (same resource_id, hence same URI) is NOT a
// conflict: the URI already maps to that resource_id, so the entry proceeds and
// the repo's ON CONFLICT (resource_id) upsert updates it in place. This keeps the
// failure a per-entry rejection rather than the batch-aborting
// UNIQUE (tenant_id, uri) violation it backstops, and keeps the surviving
// entries' upsert atomic.
//
// The ownership view is read from the database, not from the in-memory
// snapshot. It holds only rows of the selected tenant, and of those only the
// rows that hold a URI or a resource_id this batch names (repo.OwnersOf).
// Every accepted entry carries that tenant and a resource_id derived from it,
// so no other tenant's row can conflict with it. The UNIQUE (tenant_id, uri)
// constraint is the concurrency backstop for the narrow window between this
// read and the commit.
func (s *CatalogService) rejectURIConflicts(
	ctx context.Context,
	tenantID string,
	accepted []repo.CatalogEntry,
) ([]repo.CatalogEntry, []CatalogPushRejection, error) {
	owners, uriByResource, err := s.uriOwners(ctx, tenantID, accepted)
	if err != nil {
		return nil, nil, err
	}
	survivors := make([]repo.CatalogEntry, 0, len(accepted))
	var rejections []CatalogPushRejection
	for _, entry := range accepted {
		// URI immutability comes first: a re-push of an EXISTING resource_id
		// under a different URI is rejected before the ownership check, so a
		// rejected move can never free its old URI for a later entry to claim.
		if prior, exists := uriByResource[entry.ResourceID]; exists && prior != entry.URI {
			rejections = append(rejections, CatalogPushRejection{
				URI:    entry.URI,
				Reason: RejectionReasonURIMoved,
			})
			continue
		}
		if owner, taken := owners[entry.URI]; taken && owner != entry.ResourceID {
			rejections = append(rejections, *reject(entry.URI, RejectionReasonURIOwnedByOther))
			continue
		}
		// Claim the URI for this resource_id so a later same-batch entry that
		// reuses the URI under a different resource_id — or the same
		// resource_id under a different URI — is caught too.
		owners[entry.URI] = entry.ResourceID
		uriByResource[entry.ResourceID] = entry.URI
		survivors = append(survivors, entry)
	}
	return survivors, rejections, nil
}

// uriOwners builds two views of one tenant's committed catalog rows, limited to
// the rows the batch can collide with: uri -> resource_id (ownership) for every
// URI the batch pushes, and resource_id -> uri (the immutability check's
// baseline) for every resource it pushes. A row outside both sets cannot collide
// with the batch, so leaving it out changes no verdict, and the read is as large
// as the batch, not as large as the catalog. A resource_id is derived from its
// tenant, so the immutability baseline needs no other tenant's rows either.
func (s *CatalogService) uriOwners(
	ctx context.Context,
	tenantID string,
	accepted []repo.CatalogEntry,
) (map[string]string, map[string]string, error) {
	uris := make([]string, 0, len(accepted))
	resourceIDs := make([]string, 0, len(accepted))
	for _, entry := range accepted {
		uris = append(uris, entry.URI)
		resourceIDs = append(resourceIDs, entry.ResourceID)
	}
	rows, err := s.repo.OwnersOf(ctx, tenantID, uris, resourceIDs)
	if err != nil {
		return nil, nil, err
	}
	owners := make(map[string]string, len(rows))
	uriByResource := make(map[string]string, len(rows))
	for _, row := range rows {
		owners[row.URI] = row.ResourceID
		uriByResource[row.ResourceID] = row.URI
	}
	return owners, uriByResource, nil
}
