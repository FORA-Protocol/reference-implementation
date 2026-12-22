// Package service holds the Exchange business logic. Services accept narrow
// repo interfaces and return proto types at the boundary so the transport
// layer stays a thin adapter.
package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/agentreg"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// ManifestCache is the narrow port the CatalogService needs from the shared
// publisher-manifest cache: fetch a host's manifest (a 404 surfaces as
// forawellknown.ErrNoDocument, and a document version this build does not accept
// as forawellknown.ErrVersionRefused — both are caller-facing rejections rather
// than internal faults). Composed from forawellknown.Cache at wiring time so the
// service depends only on the read it makes: ports stay narrow.
type ManifestCache interface {
	Get(ctx context.Context, host string) (*forawellknown.Manifest, error)
}

// pushCommitLimit bounds the transaction a push commits its rows in. The
// transaction is detached from the caller's cancellation, so that a caller who
// cancels the request cannot end it between its commit and the snapshot
// publish; this limit, not the caller, is what ends a transaction a slow
// database stalls.
const pushCommitLimit = 30 * time.Second

// CatalogService handles the CatalogService.PushResources RPC and owns the
// in-memory catalog snapshot, which indexes every seat's rows apart. Bootstrap
// loads the whole catalog once; every accepted push then applies only its own
// committed rows to it (ADR-031).
//
// The snapshot is therefore the catalog as this process loaded it at start plus
// every push this process committed since. A row another process writes to the
// same database is not seen until restart: one Exchange process is the single
// writer of its catalog.
type CatalogService struct {
	repo      repo.CatalogRepo
	sites     repo.PublisherDomainReadRepo
	listings  repo.PublisherListingReadRepo
	registry  agentreg.Registry
	manifests ManifestCache
	tx        db.TxRunner
	snapshot  atomic.Pointer[CatalogSnapshot]
	// writeMu serializes the commit of a push's rows with the snapshot update
	// that publishes them, so snapshots follow commit order: two pushes of one
	// resource can never publish the earlier row last. Readers never take it.
	writeMu sync.Mutex
	// clk drives any time-dependent CatalogService state. Defaults to
	// clock.System{} per ADR-008 D1; integration tests inject a DeterministicClock
	// via SetClock. Retained for future per-entry clock hooks (e.g. valid_until).
	clk clock.Clock
	// supportedProfiles is the Exchange's advertised extension-profile set, set
	// via SetSupportedProfiles before Bootstrap. Every row entering the snapshot
	// has its CoMP projection pre-rendered for these profiles; empty = no
	// pre-render (no comp ext). Single source = cmd/server exchangeSupportedProfiles().
	supportedProfiles []string
	// metrics receives every push's outcome and timings and every new
	// snapshot. Defaults to reporting nothing; SetMetrics wires Prometheus.
	metrics CatalogMetrics
}

// CatalogDeps bundles the CatalogService wiring dependencies. Every field is
// required; a zero value is a programmer error, not a supported mode.
type CatalogDeps struct {
	// Catalog persists the accepted entries.
	Catalog repo.CatalogRepo
	// Sites resolves a pushed entry's domain to the registered site, which names
	// the publisher the entry settles to (per ADR-026 D1).
	Sites repo.PublisherDomainReadRepo
	// Listings answers whether the seat actually sells that site: a push is
	// accepted only for a listing in the ACTIVE state.
	Listings repo.PublisherListingReadRepo
	// Registry enforces caller-signature auth (Gate 1).
	Registry agentreg.Registry
	// Manifests serves each site's own /.well-known/fora.json, which carries the
	// contributor list (Gate 2) and the attested payee.
	Manifests ManifestCache
	// TxRunner opens the transaction the accepted batch commits in.
	TxRunner db.TxRunner
}

// NewCatalogService constructs the service from its wiring dependencies.
func NewCatalogService(d CatalogDeps) *CatalogService {
	svc := &CatalogService{
		repo:      d.Catalog,
		sites:     d.Sites,
		listings:  d.Listings,
		registry:  d.Registry,
		manifests: d.Manifests,
		tx:        d.TxRunner,
		clk:       clock.System{},
		metrics:   noCatalogMetrics{},
	}
	// Never nil: discovery before Bootstrap reads an empty catalog.
	svc.snapshot.Store(newEmptySnapshot())
	return svc
}

// SetClock replaces the clock used for time-dependent CatalogService state.
// Test-only seam so integration tests can drive deadline gates without
// sleeping; production wires clock.System{} via NewCatalogService and never
// calls this.
func (s *CatalogService) SetClock(c clock.Clock) {
	s.clk = c
}

// SetMetrics sets where the service reports catalog pushes and snapshot
// updates. Call BEFORE Bootstrap so the start-up load is reported too. A nil m
// reports nothing.
func (s *CatalogService) SetMetrics(m CatalogMetrics) {
	if m == nil {
		m = noCatalogMetrics{}
	}
	s.metrics = m
}

// SetSupportedProfiles sets the extension-profile set pre-rendered into the
// snapshot. Call BEFORE Bootstrap so the first load renders.
// Both production (cmd/server) and the integration harness must call it with the
// SAME list the Exchange advertises, else the CoMP cache is empty.
func (s *CatalogService) SetSupportedProfiles(profiles []string) {
	s.supportedProfiles = profiles
}

// Bootstrap loads the whole catalog (all tenants) into a fresh snapshot, so that
// discovery works after a service restart without requiring a PushResources
// first. It is the only full read of the catalog; pushes apply their own rows.
//
// admin:cross_tenant — the ListAll read is DELIBERATELY un-tenant-filtered
// and carries the explicit cross-tenant marker: one read fills every seat's
// part of the snapshot at once. Each row is indexed under its own tenant_id,
// and every lookup names the seat the request selected by its Host, so a
// request never reads another seat's rows, even where two seats store the same
// URI.
func (s *CatalogService) Bootstrap(ctx context.Context) error {
	// The lock covers the read too: a push that committed between the read and
	// the store would otherwise be overwritten by rows read before its commit.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	start := s.clk.Now()
	rows, err := s.repo.ListAll(ctx) // admin:cross_tenant — one read for every seat's index; see doc above
	if err != nil {
		return err
	}
	snap := newEmptySnapshot().withRows(ctx, rows, s.supportedProfiles)
	s.snapshot.Store(snap)
	s.metrics.ObserveSnapshot(SnapshotTriggerBootstrap, s.clk.Now().Sub(start), snap.Len())
	return nil
}

// Snapshot returns the current catalog snapshot. It is never nil: before
// Bootstrap it is the empty catalog NewCatalogService stored.
func (s *CatalogService) Snapshot() *CatalogSnapshot {
	return s.snapshot.Load()
}

// PushResources upserts the entries and publishes them in the in-memory
// snapshot before it answers, so an accepted entry is discoverable as soon as
// the push returns. Gate 1
// (caller-signature) is enforced by the transport layer before invocation;
// this method enforces Gate 2 (contributor authorization) per entry. source is
// which client made the push, as the transport read it; every row the push
// stores records it.
//
// Every call, whatever its outcome, is reported once to the service's
// CatalogMetrics and written as one exchange.catalog_push log line.
func (s *CatalogService) PushResources(
	ctx context.Context,
	req *forav1.PushResourcesRequest,
	source PushSource,
) (*forav1.PushResourcesResponse, error) {
	s.metrics.PushStarted()
	trace := newPushTrace(s.clk, len(req.GetEntries()))
	out, err := s.pushResources(ctx, req, source, trace)
	trace.report(ctx, s.metrics, req.GetTenantId(), err)
	return out, err
}

// pushResources is PushResources without the reporting: it records the
// phases it reaches and its entry counts in trace.
func (s *CatalogService) pushResources(
	ctx context.Context,
	req *forav1.PushResourcesRequest,
	source PushSource,
	trace *pushTrace,
) (*forav1.PushResourcesResponse, error) {
	if req == nil {
		return nil, exchange.Newf(exchange.KindInvalidRequest, "nil request")
	}
	if req.GetTenantId() == "" {
		return nil, exchange.Newf(exchange.KindInvalidRequest, "tenant_id required")
	}
	if req.GetCallerId() == "" {
		return nil, exchange.Newf(exchange.KindInvalidRequest, "caller_id required")
	}
	if len(req.GetEntries()) == 0 {
		return nil, exchange.Newf(exchange.KindInvalidRequest, "entries required")
	}

	accepted, rejections, warnings, err := s.partitionByContributor(ctx, req)
	trace.lap(PushPhaseValidate)
	if err != nil {
		return nil, err
	}
	trace.rejected = len(rejections)
	// All-or-nothing: a submission is accepted only if EVERY entry is
	// valid. Any per-entry rejection => persist NOTHING and reject the
	// whole submission with per-item reasons, so the publisher fixes and
	// resubmits the whole set. No partial acceptance. Term rules run in two
	// tiers before this point: the wire tier (the protovalidate interceptor —
	// term shape and cross-field rules, refused before this method runs) and
	// the ingest tier (the SDK helpers, in classifyEntry, over canonicalized
	// terms). The gates the Exchange owns — the conversion for storage,
	// contributor authorization, resource-owner attestation, site and listing
	// registration, URI ownership — run in the same per-entry chain, and this
	// refusal of the whole set is the Exchange's.
	if len(rejections) > 0 {
		return nil, exchange.Newf(exchange.KindInvalidRequest,
			"push rejected, nothing persisted; fix and resubmit: %s", formatRejections(rejections))
	}
	// The accepted entries upsert atomically: a mid-batch failure rolls the
	// whole batch back rather than leaving the catalog half-written (Arch rule 7).
	if len(accepted) > 0 {
		stampSource(accepted, source)
		if err := s.commitAndPublish(ctx, accepted, trace); err != nil {
			return nil, err
		}
	}
	return &forav1.PushResourcesResponse{
		Ver:      helpers.ProtocolVersion,
		Accepted: int32(len(accepted)), //nolint:gosec // per-request batch size fits in int32
		Warnings: warnings,
	}, nil
}

// commitAndPublish commits the accepted entries and applies the rows the
// database returned to the snapshot, under writeMu so snapshots follow commit
// order. Only this push's rows are decoded and rendered: the work is as large
// as the push, not as large as the catalog (ADR-031).
//
// A caller that cancelled the request while the push waited for writeMu gets no
// transaction. Once one starts, the caller can no longer interrupt it: it runs
// detached from the caller's cancellation, bounded by pushCommitLimit, so a
// caller cannot cancel between the commit and its publish. The service publishes
// the rows whenever the transaction runner reports a successful commit, also
// when the caller has cancelled meanwhile, so a push a proxy timed out is still
// discoverable. Applying is pure in-memory work that cannot fail.
//
// trace records the wait for writeMu, the transaction and the apply, and the
// rows the push stored.
func (s *CatalogService) commitAndPublish(ctx context.Context, accepted []repo.CatalogEntry, trace *pushTrace) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	trace.lap(PushPhaseWait)
	if err := ctx.Err(); err != nil {
		return exchange.Wrap(exchange.KindUnavailable, err, "push abandoned before its commit, nothing persisted")
	}
	txCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushCommitLimit)
	defer cancel()
	committed, err := s.persistAccepted(txCtx, accepted)
	trace.lap(PushPhasePersist)
	if err != nil {
		return err
	}
	trace.accepted = len(committed)
	snap := s.Snapshot().withRows(txCtx, committed, s.supportedProfiles)
	s.snapshot.Store(snap)
	duration := trace.lap(PushPhaseRebuild)
	// Report under writeMu so overlapping pushes update the gauge in publication order.
	s.metrics.ObserveSnapshot(SnapshotTriggerPush, duration, snap.Len())
	return nil
}

// persistAccepted upserts the accepted entries in one transaction (Arch rule
// 7: a mid-batch failure rolls the whole batch back) and returns the rows as
// committed. The guarded upsert
// refuses two writes, and either refusal rejects the whole push with nothing
// persisted, as a caller error rather than an infrastructure failure. The first
// is a URI move for an existing resource_id: the race-safe backstop behind the
// rejectURIConflicts precheck, reached by a push that loses that race. The
// second is a resource_id whose row belongs to another tenant. A push derives
// every resource_id from its selected tenant, so it does not reach this one;
// the mapping keeps the backstop a refusal should it ever fire.
func (s *CatalogService) persistAccepted(
	ctx context.Context,
	accepted []repo.CatalogEntry,
) ([]repo.CatalogEntry, error) {
	committed := make([]repo.CatalogEntry, 0, len(accepted))
	err := s.tx.WithTx(ctx, func(tx pgx.Tx) error {
		committed = committed[:0]
		for _, entry := range accepted {
			row, err := s.repo.UpsertTx(ctx, tx, entry)
			if err != nil {
				return err
			}
			committed = append(committed, row)
		}
		return nil
	})
	if err == nil {
		return committed, nil
	}
	if errors.Is(err, repo.ErrCatalogURIImmutable) {
		return nil, exchange.Wrap(exchange.KindInvalidRequest, err,
			"push rejected, nothing persisted: catalog uri is immutable for an existing resource")
	}
	if errors.Is(err, repo.ErrCatalogRowOfAnotherTenant) {
		return nil, exchange.Wrap(exchange.KindInvalidRequest, err,
			"push rejected, nothing persisted: the resource belongs to another tenant")
	}
	return nil, exchange.Wrap(exchange.KindInternal, err, "upsert catalog entries")
}

// partitionByContributor walks req.Entries, classifying each through the full
// per-entry gate chain (classifyEntry). Rejected entries are appended to the
// rejections slice; accepted entries are converted to the repo shape and
// returned in accepted order. A non-nil error is an infrastructure failure that
// aborts the whole batch.
func (s *CatalogService) partitionByContributor(
	ctx context.Context,
	req *forav1.PushResourcesRequest,
) ([]repo.CatalogEntry, []CatalogPushRejection, []string, error) {
	seat, err := s.resolveSeat(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	accepted := make([]repo.CatalogEntry, 0, len(req.GetEntries()))
	rejections := make([]CatalogPushRejection, 0)
	var warnings []string
	for _, e := range req.GetEntries() {
		entry, rej, entryWarnings, err := s.classifyEntry(ctx, seat, req, e)
		if err != nil {
			return nil, nil, nil, err
		}
		if rej != nil {
			rejections = append(rejections, *rej)
			continue
		}
		warnings = append(warnings, entryWarnings...)
		accepted = append(accepted, entry)
	}
	// URI-ownership gate: drop any accepted entry whose URI is already
	// owned by a different resource_id of the same tenant (in the catalog or
	// earlier in this batch). Runs after per-entry classification so it sees the
	// materialized URIs and the tenant-scoped resource_ids, and keeps the failure
	// a per-entry rejection rather than the batch-aborting UNIQUE (tenant_id, uri)
	// violation it backstops.
	accepted, uriRejections, err := s.rejectURIConflicts(ctx, seat.ID, accepted)
	if err != nil {
		return nil, nil, nil, err
	}
	rejections = append(rejections, uriRejections...)
	logRejections(ctx, rejections)
	return accepted, rejections, warnings, nil
}

// resolveSeat returns the seat the push selected by its Host. Every entry of
// the push is stored under it (per ADR-026 D1). A catalog push is new business,
// so a seat that may not take it refuses the whole push before any entry is
// read.
func (s *CatalogService) resolveSeat(ctx context.Context) (repo.Tenant, error) {
	seat, serr := selectedTenant(ctx)
	if serr != nil {
		return repo.Tenant{}, serr
	}
	if err := tenantmap.AdmitNewBusiness(ctx); err != nil {
		return repo.Tenant{}, err
	}
	return seat, nil
}

// classifyEntry runs the full per-entry gate chain and returns exactly one of:
// an accepted entry (rej == nil) or a rejection (zero entry, rej != nil). A
// non-nil error is an infrastructure failure that aborts the whole batch.
//
// Chain order: token canonicalization (the SDK's NormalizeResourceEntry, in
// place); the seat check against any caller-supplied tenant_id; proto→repo
// conversion with a seat-scoped resource_id, which refuses an entry holding
// U+0000 in any text value (unstorableTextError) and an entry whose joined URI
// would name a host other than its domain (authorityIsDomain); the site
// lookup, which refuses an unregistered domain; contributor authorization
// (Gate 2) and resource-owner attestation, both read off the site's manifest;
// the remaining registration gates, which check that the attested payee is the
// one the site is registered under and that this seat lists the site as active;
// the SDK's ingest-tier term checks (validateEntryTerms).
//
// Two ordering decisions, and they pull in opposite directions.
//
// The site lookup runs FIRST, before the manifest fetch, because the fetch goes
// to the host the entry names. Without a database precondition ahead of it, any
// caller who clears signature authorization can make the Exchange issue an
// outbound request per entry to a host of their choosing. The cost is that the
// refusal for an unregistered domain is visible to a caller who is not a
// contributor anywhere — the same bit the pre-registration deriveTenantID
// refused on, so this discloses nothing that was hidden before.
//
// Contributor authorization still runs BEFORE the payee comparison and the
// listing check. A caller outside the site's catalog_contributors[] is refused
// as an unauthorized contributor whether or not the payee and the listing check
// out, so a stranger pushing at a REGISTERED site learns nothing about who that
// site settles to or whether this seat sells it.
func (s *CatalogService) classifyEntry(
	ctx context.Context,
	seat repo.Tenant,
	req *forav1.PushResourcesRequest,
	e *forav1.ResourceEntry,
) (repo.CatalogEntry, *CatalogPushRejection, []string, error) {
	// The terms[] length is not checked here. ResourceEntry.terms carries its
	// cap on the wire, so the validate interceptor refuses an over-cap entry —
	// and with it the whole submission — at the RPC boundary, before this chain
	// runs; a per-entry check here would be unreachable.
	//
	// Canonicalize tokens in place before conversion and validation, so the
	// persisted row and the DiscoverResources→Offer.terms projection carry
	// canonical tokens and the ingest-tier checks compare canonical values.
	helpers.NormalizeResourceEntry(e)
	// A caller-supplied tenant_id that disagrees with this deployment's seat is
	// rejected rather than honoured: the seat is server-side and authoritative.
	if req.GetTenantId() != "" && req.GetTenantId() != seat.ID {
		return repo.CatalogEntry{}, reject(uriFromEntry(e), RejectionReasonTenantMismatch), nil, nil
	}
	entry, err := entryFromProto(seat.ID, e)
	if err != nil {
		// A malformed entry drops as a per-entry rejection, not a batch abort.
		// It carries the refusal's detail when the caller may read one.
		rej := reject(uriFromEntry(e), RejectionReasonInvalidEntry)
		rej.Detail = rejectionDetail(err)
		return repo.CatalogEntry{}, rej, nil, nil //nolint:nilerr // err->rejection
	}
	// The site comes from the URI that was just materialized, through the same
	// siteDomainFromURI the delivery path uses, so push and delivery cannot
	// disagree about which site a stored row belongs to. The row stores the
	// registered domain it matched, which every read that narrows the catalog
	// by domain compares.
	domain, err := siteDomainFromURI(entry.URI)
	if err != nil {
		rej := reject(uriFromEntry(e), RejectionReasonInvalidEntry)
		return repo.CatalogEntry{}, rej, nil, nil //nolint:nilerr // err->rejection
	}
	// The site lookup precedes the manifest fetch, so an unregistered domain is
	// refused without any outbound request. See resolveSite.
	site, rej, err := s.resolveSite(ctx, domain, entry.URI)
	if err != nil || rej != nil {
		return repo.CatalogEntry{}, rej, nil, err
	}
	// Contributor authorization (Gate 2) and resource-owner attestation both read
	// the site's manifest; resolveManifestGates fetches it once and runs both. A
	// missing manifest, unlisted caller, or un-attested payee drops the entry.
	ownerID, rej, err := s.resolveManifestGates(ctx, domain, req.GetCallerId(), entry.URI)
	if err != nil || rej != nil {
		return repo.CatalogEntry{}, rej, nil, err
	}
	rej, err = s.checkRegistration(ctx, registrationCheck{
		seatID: seat.ID, site: site, attestedOwnerID: ownerID, uri: entry.URI,
	})
	if err != nil || rej != nil {
		return repo.CatalogEntry{}, rej, nil, err
	}
	entry.ResourceOwnerID = ownerID
	entry.Domain = site.Domain
	// One term failing the SDK's ingest-tier checks drops the whole entry, with
	// the SDK's message as the rejection detail; lint warnings on accepted
	// terms surface in PushResourcesResponse.warnings[].
	entryWarnings, rej := validateEntryTerms(ctx, entry.URI, e)
	if rej != nil {
		return repo.CatalogEntry{}, rej, nil, nil
	}
	return entry, nil, entryWarnings, nil
}
