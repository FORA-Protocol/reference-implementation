package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// CatalogEntry is the domain view of a catalog row.
type CatalogEntry struct {
	ResourceID     string
	TenantID       string
	URI            string
	URIPrefix      string
	PricingJSON    []byte
	TermsJSON      []byte
	DeliveryMethod string
	// MetadataJSON is the serialized resource extension metadata,
	// nullable: nil round-trips to a NULL column and back to nil.
	MetadataJSON []byte
	// ResourceOwnerID is the owner-attested payee the entry's revenue settles to,
	// distinct from TenantID (the operational slot). Sourced server-side from the
	// owner manifest at push; the push gate guarantees it is non-empty.
	ResourceOwnerID string
	// Title is the resource's human-readable label, taken from the pushed
	// ResourceEntry.title and projected onto Offer.title before the offer is
	// signed. Nullable: nil round-trips to a NULL column and back to nil, which
	// is how "the push carried no title" stays distinct from an empty string.
	// It is stored in its own column rather than in MetadataJSON because that
	// document projects only the extension-metadata fields.
	Title *string
	// AutoImported is true when the last accepted push that wrote the row
	// carried the automatic import's label, and false otherwise -- which is
	// also what every row written before the label existed reads. The
	// automatic import refreshes only rows that read true; a false row is
	// protected, left to whoever pushed it.
	AutoImported bool
	// Domain is the registered publisher domain the push matched the entry
	// against, the host of URI in the lower-case form every publisher_domains
	// row keys on. Reads that narrow the catalog by domain compare this value
	// rather than parsing URI.
	Domain string
}

// CatalogRepo is the narrow contract CatalogService needs.
type CatalogRepo interface {
	Upsert(ctx context.Context, e CatalogEntry) (CatalogEntry, error)
	// UpsertTx runs the same upsert inside an open transaction so a batch of
	// entries commits atomically (Arch rule 7).
	UpsertTx(ctx context.Context, tx pgx.Tx, e CatalogEntry) (CatalogEntry, error)
	// ListAll reads every tenant's rows (admin:cross_tenant). Its one
	// production caller is the catalog snapshot's load at Bootstrap, which
	// indexes every tenant's rows from a single read; every other production
	// read names its tenant.
	ListAll(ctx context.Context) ([]CatalogEntry, error)
	// ListByTenant reads the rows of one tenant.
	ListByTenant(ctx context.Context, tenantID string) ([]CatalogEntry, error)
	// ByID reads one tenant's row by its resource_id. A row of another tenant
	// reads as ErrCatalogNotFound.
	ByID(ctx context.Context, tenantID, resourceID string) (CatalogEntry, error)
	// OwnersOf returns, for one tenant, who holds each of uris and where each of
	// resourceIDs is stored: one CatalogURIOwner per row of that tenant whose
	// uri is in uris or whose resource_id is in resourceIDs. The read is indexed
	// on both columns, so it reads as many rows as the request names, however
	// large the catalog is.
	OwnersOf(ctx context.Context, tenantID string, uris, resourceIDs []string) ([]CatalogURIOwner, error)
}

// CatalogURIOwner pairs a stored catalog row's resource_id with its URI: which
// resource owns a URI, and which URI a resource is fixed to.
type CatalogURIOwner struct {
	ResourceID string
	URI        string
}

// ErrCatalogNotFound is returned when a catalog lookup has no match.
var ErrCatalogNotFound = errors.New("repo: catalog entry not found")

// ErrCatalogURIImmutable is returned when an upsert would change the URI of an
// existing resource_id. The catalog URI is immutable per resource: a signed
// offer binds at execute via its Identity.canonical_url, so a URI move would
// free the old URI for another resource and let a still-valid offer rebind to
// it. The service precheck rejects the move per-entry; this error is the
// race-safe database backstop (the upsert's DO UPDATE is guarded on an
// unchanged uri and returns no row when the guard fails).
var ErrCatalogURIImmutable = errors.New("repo: catalog uri is immutable for an existing resource_id")

// ErrCatalogRowOfAnotherTenant is returned when an upsert names a resource_id
// whose row belongs to a different tenant. The upsert never moves a row
// between tenants: its DO UPDATE is guarded on an unchanged tenant_id and
// returns no row when the guard fails. A public push cannot reach this, because
// the service derives every resource_id from the selected tenant; the guard is
// the database backstop should a write ever name another tenant's row.
var ErrCatalogRowOfAnotherTenant = errors.New("repo: catalog resource_id belongs to another tenant")

// ErrCatalogOwnerNotRegistered is returned when an entry names a payee that is
// not a registered publisher. The push gate already refuses an entry whose
// manifest attests no owner at all; this is the case it cannot see -- an owner
// id that is present and well-formed but belongs to nobody on this deployment.
// Kept distinct from a wrapped Postgres error so the handler above can answer it
// as the caller's mistake rather than as an internal failure.
var ErrCatalogOwnerNotRegistered = errors.New("repo: catalog resource owner is not a registered publisher")

// NewCatalogRepo composes a CatalogRepo over a sqlc.Querier.
func NewCatalogRepo(q sqlc.Querier) CatalogRepo { return &catalogRepo{q: q} }

type catalogRepo struct{ q sqlc.Querier }

func (r *catalogRepo) Upsert(ctx context.Context, e CatalogEntry) (CatalogEntry, error) {
	return upsertCatalog(ctx, r.q, e)
}

func (r *catalogRepo) UpsertTx(ctx context.Context, tx pgx.Tx, e CatalogEntry) (CatalogEntry, error) {
	return upsertCatalog(ctx, sqlc.New(tx), e)
}

// upsertCatalog performs the upsert against any sqlc.Querier — the pool-bound
// querier (Upsert) or a tx-bound one created via sqlc.New(tx) (UpsertTx).
func upsertCatalog(ctx context.Context, q sqlc.Querier, e CatalogEntry) (CatalogEntry, error) {
	row, err := q.UpsertCatalogEntry(ctx, sqlc.UpsertCatalogEntryParams{
		ResourceID:      e.ResourceID,
		TenantID:        e.TenantID,
		Uri:             e.URI,
		UriPrefix:       e.URIPrefix,
		Pricing:         e.PricingJSON,
		Terms:           termsOrEmpty(e.TermsJSON),
		DeliveryMethod:  sqlc.ForaDeliveryMethod(e.DeliveryMethod),
		Metadata:        e.MetadataJSON,
		ResourceOwnerID: e.ResourceOwnerID,
		Title:           pgTextPtr(e.Title),
		AutoImported:    e.AutoImported,
		Domain:          e.Domain,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CatalogEntry{}, refusedUpsertCause(ctx, q, e)
		}
		return CatalogEntry{}, mapInsertErr(
			err, "upsert catalog entry", nil,
			fkSentinel{"catalog_resource_owner_fk", ErrCatalogOwnerNotRegistered})
	}
	return catalogFromRow(row), nil
}

// refusedUpsertCause names why the guarded DO UPDATE returned no row. The
// guard (same uri AND same tenant_id) fails for one of two reasons. When the
// writer's own tenant holds the resource_id, the push tried to move its URI.
// Otherwise the row belongs to another tenant. The check reads only the
// writer's tenant, through the same querier, so inside UpsertTx it sees the
// same transaction.
func refusedUpsertCause(ctx context.Context, q sqlc.Querier, e CatalogEntry) error {
	_, err := q.GetCatalogEntry(ctx, sqlc.GetCatalogEntryParams{
		ResourceID: e.ResourceID, TenantID: e.TenantID,
	})
	switch {
	case err == nil:
		return ErrCatalogURIImmutable
	case errors.Is(err, pgx.ErrNoRows):
		return ErrCatalogRowOfAnotherTenant
	default:
		return fmt.Errorf("read catalog entry after refused upsert: %w", err)
	}
}

func (r *catalogRepo) ListAll(ctx context.Context) ([]CatalogEntry, error) {
	rows, err := r.q.ListAllCatalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("list all catalog: %w", err)
	}
	return catalogFromRows(rows), nil
}

func catalogFromRows(rows []sqlc.ForaCatalog) []CatalogEntry {
	out := make([]CatalogEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, catalogFromRow(row))
	}
	return out
}

func (r *catalogRepo) OwnersOf(
	ctx context.Context,
	tenantID string,
	uris, resourceIDs []string,
) ([]CatalogURIOwner, error) {
	rows, err := r.q.ListCatalogOwnership(ctx, sqlc.ListCatalogOwnershipParams{
		TenantID: tenantID, Uris: uris, ResourceIds: resourceIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list catalog ownership: %w", err)
	}
	out := make([]CatalogURIOwner, 0, len(rows))
	for _, row := range rows {
		out = append(out, CatalogURIOwner{ResourceID: row.ResourceID, URI: row.Uri})
	}
	return out, nil
}

func (r *catalogRepo) ListByTenant(ctx context.Context, tenantID string) ([]CatalogEntry, error) {
	rows, err := r.q.ListCatalogByTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list catalog by tenant: %w", err)
	}
	return catalogFromRows(rows), nil
}

func (r *catalogRepo) ByID(ctx context.Context, tenantID, resourceID string) (CatalogEntry, error) {
	row, err := r.q.GetCatalogEntry(ctx, sqlc.GetCatalogEntryParams{
		ResourceID: resourceID, TenantID: tenantID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CatalogEntry{}, ErrCatalogNotFound
		}
		return CatalogEntry{}, fmt.Errorf("get catalog entry: %w", err)
	}
	return catalogFromRow(row), nil
}

func catalogFromRow(row sqlc.ForaCatalog) CatalogEntry {
	return CatalogEntry{
		ResourceID:      row.ResourceID,
		TenantID:        row.TenantID,
		URI:             row.Uri,
		URIPrefix:       row.UriPrefix,
		PricingJSON:     row.Pricing,
		TermsJSON:       row.Terms,
		DeliveryMethod:  string(row.DeliveryMethod),
		MetadataJSON:    row.Metadata,
		ResourceOwnerID: row.ResourceOwnerID,
		Title:           textFromPG(row.Title),
		AutoImported:    row.AutoImported,
		Domain:          row.Domain,
	}
}

// termsOrEmpty defaults an absent terms payload to an empty JSON array so the
// NOT NULL terms JSONB column (DEFAULT '[]') always receives a well-formed
// array, matching the repeated LicenseTerm shape the publisher pushes.
func termsOrEmpty(b []byte) []byte {
	if len(b) == 0 {
		return []byte(`[]`)
	}
	return b
}
