package service

import (
	"context"
	"log/slog"
	"slices"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	iradix "github.com/hashicorp/go-immutable-radix/v2"
	"google.golang.org/protobuf/types/known/structpb"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metadatacodec"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/termscodec"
)

// CatalogSnapshot is the published, read-only view consumed by the
// Exchange service. Built by the CatalogService and swapped atomically.
//
// A snapshot is never changed once published. A push derives the next one with
// withRows, which applies only the pushed rows: the three indexes are
// persistent radix trees, so the next snapshot shares every untouched node with
// this one and a reader still holding this one keeps reading it unchanged. The
// cost of a push is therefore the size of the push, not of the catalog
// (ADR-031).
type CatalogSnapshot struct {
	// byPrefix serves discovery's longest-prefix lookup: catalog.uri_prefix ->
	// resource_id.
	byPrefix *iradix.Tree[string]
	// byURI is the execute-time binding index: exact match on the stored
	// catalog.uri (globally UNIQUE), keyed by the signed offer's
	// Identity.canonical_url, -> resource_id. Distinct from byPrefix, which keys
	// on URIPrefix.
	byURI *iradix.Tree[string]
	// resources holds, per resource_id, the stored row and everything decoded and
	// rendered from it once, when the row entered the snapshot, so nothing on the
	// discovery or billing path decodes per request.
	resources *iradix.Tree[*snapshotResource]
}

// snapshotResource is one catalog row as the snapshot serves it: the row
// itself, its protojson-decoded license terms and extension metadata, and the
// CoMP projection pre-rendered per stored term index and profile.
type snapshotResource struct {
	entry    repo.CatalogEntry
	terms    []*forav1.LicenseTerm
	metadata *forav1.ResourceEntry
	rendered map[int]map[string]*structpb.Struct
}

// newEmptySnapshot constructs a snapshot with no rows.
func newEmptySnapshot() *CatalogSnapshot {
	return &CatalogSnapshot{
		byPrefix:  iradix.New[string](),
		byURI:     iradix.New[string](),
		resources: iradix.New[*snapshotResource](),
	}
}

// withRows returns a new snapshot that holds rows on top of this one: a row
// whose resource_id is already present replaces it, any other row is added.
// This snapshot is left as it was. rows are committed catalog rows as the
// database returned them, so the result answers exactly as a snapshot loaded
// from the whole table would. Each row is decoded and rendered here, once;
// a row that fails to decode is cached without terms or metadata rather than
// failing the apply (see decodeRowTerms), so applying cannot fail.
func (s *CatalogSnapshot) withRows(ctx context.Context, rows []repo.CatalogEntry, profiles []string) *CatalogSnapshot {
	byPrefix, byURI, resources := s.byPrefix.Txn(), s.byURI.Txn(), s.resources.Txn()
	for _, row := range rows {
		// The database keeps a resource's URI fixed, so a re-push lands on the
		// keys it already holds. Should a row still arrive under other keys, the
		// old ones are dropped, so they cannot keep resolving to it.
		if prior, ok := resources.Get([]byte(row.ResourceID)); ok {
			dropKey(byPrefix, prior.entry.URIPrefix, row.URIPrefix, row.ResourceID)
			dropKey(byURI, prior.entry.URI, row.URI, row.ResourceID)
		}
		res := &snapshotResource{
			entry:    row,
			terms:    decodeRowTerms(ctx, row),
			metadata: decodeRowMetadata(ctx, row),
		}
		res.rendered = renderRowProfiles(ctx, res, profiles)
		byPrefix.Insert([]byte(row.URIPrefix), row.ResourceID)
		byURI.Insert([]byte(row.URI), row.ResourceID)
		resources.Insert([]byte(row.ResourceID), res)
	}
	return &CatalogSnapshot{
		byPrefix:  byPrefix.CommitOnly(),
		byURI:     byURI.CommitOnly(),
		resources: resources.CommitOnly(),
	}
}

// dropKey deletes old from an index when the row moved off it and the key still
// names resourceID. A key some other resource holds by now is left alone.
func dropKey(index *iradix.Txn[string], old, current, resourceID string) {
	if old == current {
		return
	}
	if owner, ok := index.Get([]byte(old)); ok && owner == resourceID {
		index.Delete([]byte(old))
	}
}

// LookupVerdict describes how a catalog lookup resolved.
type LookupVerdict int

const (
	// LookupMiss means no catalog entry matches the requested URI.
	LookupMiss LookupVerdict = iota
	// LookupHitPublic means an entry matched. The v1 surface emits a
	// per-request offer.
	LookupHitPublic
)

// Lookup returns the single catalog entry that matches uri by longest prefix.
// Returns (entry, LookupHitPublic) on hit; (zero, LookupMiss) on miss.
func (s *CatalogSnapshot) Lookup(uri string) (repo.CatalogEntry, LookupVerdict) {
	if s == nil {
		return repo.CatalogEntry{}, LookupMiss
	}
	_, resourceID, ok := s.byPrefix.Root().LongestPrefix([]byte(uri))
	if !ok {
		return repo.CatalogEntry{}, LookupMiss
	}
	res := s.resource(resourceID)
	if res == nil {
		return repo.CatalogEntry{}, LookupMiss
	}
	return res.entry, LookupHitPublic
}

// EntryByURI returns the catalog entry stored under exactly uri: the
// execute-time binding of a signed offer's Identity.canonical_url. ok is false
// when no row holds that URI.
func (s *CatalogSnapshot) EntryByURI(uri string) (repo.CatalogEntry, bool) {
	if s == nil {
		return repo.CatalogEntry{}, false
	}
	resourceID, ok := s.byURI.Get([]byte(uri))
	if !ok {
		return repo.CatalogEntry{}, false
	}
	res := s.resource(resourceID)
	if res == nil {
		return repo.CatalogEntry{}, false
	}
	return res.entry, true
}

// Len is the number of catalog rows the snapshot holds.
func (s *CatalogSnapshot) Len() int {
	if s == nil {
		return 0
	}
	return s.resources.Len()
}

func (s *CatalogSnapshot) resource(resourceID string) *snapshotResource {
	if s == nil {
		return nil
	}
	res, _ := s.resources.Get([]byte(resourceID))
	return res
}

// DecodedTerms returns the license terms cached for resourceID when its row
// entered the snapshot, without a per-call decode. Returns nil for an unknown id
// or a row whose terms failed to decode — both surface as "no terms", which the
// discovery path treats as "no offer".
func (s *CatalogSnapshot) DecodedTerms(resourceID string) []*forav1.LicenseTerm {
	if res := s.resource(resourceID); res != nil {
		return res.terms
	}
	return nil
}

// DecodedMetadata returns the resource extension metadata cached for resourceID
// when its row entered the snapshot, without a per-call decode (mirrors
// DecodedTerms). Returns nil for an unknown id, a row with no metadata (NULL
// column), or a row whose metadata failed to decode — all surface as "no
// metadata", which the discovery path treats as an Offer with empty metadata.
func (s *CatalogSnapshot) DecodedMetadata(resourceID string) *forav1.ResourceEntry {
	if res := s.resource(resourceID); res != nil {
		return res.metadata
	}
	return nil
}

// RenderedProfile returns the CoMP projection precomputed for (resourceID, the
// sold term's stored index, profile), or nil for any missing level (unknown
// resource/index/profile, or a row not rendered). Nil-receiver safe and nil-safe
// through the nested maps, so the discovery path treats "not cached" as "no comp
// blob". Mirrors DecodedMetadata.
func (s *CatalogSnapshot) RenderedProfile(resourceID string, termIndex int, profile string) *structpb.Struct {
	if res := s.resource(resourceID); res != nil {
		return res.rendered[termIndex][profile]
	}
	return nil
}

// renderRowProfiles precomputes the CoMP projection for every stored term of a
// row when fora-comp-v1 is advertised — the only profile with a renderer
// today. The render is a pure fn of stored state (term[i] + metadata), keyed on
// the term's ORIGINAL stored index, so the discovery path looks up each sold
// term's blob by index. A render error is logged and the term is skipped (no
// cached blob -> that offer emits no comp ext); unlike the old inline path which
// failed the discovery, but renderCompProfile is effectively infallible for an
// ingest-validated term (mirrors decodeRowMetadata "one bad row must not poison
// the snapshot"). Returns nil when nothing was rendered.
func renderRowProfiles(
	ctx context.Context,
	res *snapshotResource,
	profiles []string,
) map[int]map[string]*structpb.Struct {
	if !slices.Contains(profiles, profileCoMPV1) {
		return nil
	}
	resourceID := res.entry.ResourceID
	byIndex := map[int]map[string]*structpb.Struct{}
	for i, term := range res.terms {
		rendered, err := renderCompProfile(compRenderInput{
			term: term, resourceID: resourceID, termIndex: i, md: res.metadata,
		})
		if err != nil {
			reqctx.FromContext(ctx).WarnContext(
				ctx,
				"catalog snapshot: skipping comp render for term; offer emits no comp ext",
				slog.String("resource_id", resourceID),
				slog.Int("term_index", i),
				slog.Any("error", err),
			)
			continue
		}
		byIndex[i] = map[string]*structpb.Struct{profileCoMPV1: rendered}
	}
	if len(byIndex) == 0 {
		return nil
	}
	return byIndex
}

// decodeRowTerms decodes one catalog row's persisted terms JSONB ONCE, when the
// row enters the snapshot. The stored JSONB is UNTRUSTED on read: a row
// whose document fails to decode MUST NOT poison the whole snapshot, so a decode
// error is logged and the row is cached with zero terms rather than aborting
// the load or the push. A zero-term row simply yields no offer on the discovery path,
// exactly as an entry whose terms all filtered out would. Decoding here (vs
// per-discovery-call) does not make the JSONB trusted — the error is still
// handled gracefully; it only moves the cost off the hot read path.
func decodeRowTerms(ctx context.Context, row repo.CatalogEntry) []*forav1.LicenseTerm {
	terms, err := termscodec.Unmarshal(row.TermsJSON)
	if err != nil {
		reqctx.FromContext(ctx).WarnContext(
			ctx,
			"catalog snapshot: skipping undecodable terms for resource; treating as zero terms",
			slog.String("resource_id", row.ResourceID),
			slog.String("tenant_id", row.TenantID),
			slog.Any("error", err),
		)
		return nil
	}
	return terms
}

// decodeRowMetadata decodes one catalog row's persisted metadata JSONB ONCE,
// when the row enters the snapshot (mirrors decodeRowTerms). A NULL/empty column
// yields nil (the common legacy case). The stored JSONB is UNTRUSTED on read: a
// row whose document fails to decode is logged and cached as nil rather than
// aborting the load or the push, so one bad row cannot poison the snapshot. A nil result surfaces as
// an Offer with empty metadata on the discovery path.
func decodeRowMetadata(ctx context.Context, row repo.CatalogEntry) *forav1.ResourceEntry {
	md, err := metadatacodec.Unmarshal(row.MetadataJSON)
	if err != nil {
		reqctx.FromContext(ctx).WarnContext(
			ctx,
			"catalog snapshot: skipping undecodable metadata for resource; treating as no metadata",
			slog.String("resource_id", row.ResourceID),
			slog.String("tenant_id", row.TenantID),
			slog.Any("error", err),
		)
		return nil
	}
	return md
}
