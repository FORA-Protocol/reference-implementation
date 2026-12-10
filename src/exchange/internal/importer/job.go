package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/termspreset"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk"
)

// LockKey is the advisory lock every run of the import job takes on the
// Exchange database. One fixed key: there is one importer per deployment and
// its runs must never overlap.
const LockKey int64 = 0x464F5241494D5054 // "FORAIMPT"

// Config is everything one run of the import job reads. The fora-import
// command reads it from the environment once, at start; each field names the
// variable it comes from.
type Config struct {
	// DSN is the Exchange database (EXCHANGE_DSN), the value the server uses.
	DSN string
	// KeyPath is the contributor keypair JSON (IMPORT_KEY_FILE); its kid is the
	// contributor hostname. One contributor signs for every tenant.
	KeyPath string
	// Fetch is the client every sitemap of the run is read through, so its
	// timeout bounds one sitemap fetch. It is required, and RunAll builds no
	// client of its own. The fora-import command fills it with the SSRF-guarded
	// sitemapwalk.NewClient under IMPORT_REQUEST_TIMEOUT; a test fills the same
	// field with the client it needs.
	Fetch sitemapwalk.HTTPDoer
	// ListingTimeout bounds the walk plus submission for one listing
	// (IMPORT_LISTING_TIMEOUT).
	ListingTimeout time.Duration
	// Limits bound one listing's walk (IMPORT_MAX_DOC_BYTES,
	// IMPORT_MAX_DOCUMENTS, IMPORT_MAX_RESOURCES).
	Limits sitemapwalk.Limits
	// TermsDefaults is the denomination terms are priced in
	// (EXCHANGE_TERMS_CURRENCY, EXCHANGE_TERMS_UNIT). It must match the
	// server's, which previews terms to publishers in it, so both read it
	// through denomination.FromEnv.
	TermsDefaults termspreset.Defaults
}

// Validate names the first setting that is missing or malformed. An
// environment setting is named by the variable an operator sets it with. The
// sitemap fetch client is the one setting no variable sets, since the command
// builds it, and it is named as that client.
func (c Config) Validate() error {
	switch {
	case c.DSN == "":
		return errors.New("EXCHANGE_DSN is required")
	case c.KeyPath == "":
		return errors.New("IMPORT_KEY_FILE is required")
	case c.Fetch == nil:
		return errors.New("the sitemap fetch client is required")
	}
	return nil
}

// ErrIncomplete is the run's failure when it processed every listing and at
// least one did not end complete, or an outcome could not be recorded.
var ErrIncomplete = errors.New("importer: not every listing completed")

// tenantListings is one active tenant and the listings it made eligible.
type tenantListings struct {
	tenant   repo.Tenant
	listings []repo.ImportListing
}

// RunAll is one run of the import job over every eligible listing of every
// active tenant, and the job's composition root: what the fora-import command
// runs.
//
// It checks the configuration before anything connects and reads the
// contributor key, then takes the job's session-level advisory lock, which it
// holds until it returns. A run that finds the lock held logs one line, writes
// no outcome and returns nil. It then opens the Exchange database and reads
// every tenant. A tenant that is not active is skipped with one line naming
// its status: nothing is sent for it and its listings keep their last outcome.
// For each active tenant it reads the eligible listings and imports them one
// after another through RunAndRecord, with a catalog client addressed to the
// tenant's own hostname, so the Host selects the tenant and the recipient is
// the tenant's domain. One listing's failure does not stop the next listing or
// the next tenant. The result is nil when every listing completed,
// ErrIncomplete when any did not or its outcome could not be recorded, and any
// other error for a configuration, key or database failure.
func RunAll(ctx context.Context, cfg Config, logger *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	// One request id per run: on every log line below and, through the
	// clients, on every push's X-Request-ID, so the Exchange's lines for a
	// scheduled push and this run's lines can be read as one story. An id the
	// context already carries is kept.
	ctx = reqctx.WithID(ctx, reqctx.IDOrNew(ctx))
	logger = logger.With("request_id", reqctx.IDFromContext(ctx))
	kid, priv, err := ingest.LoadContributorKey(cfg.KeyPath)
	if err != nil {
		return err
	}
	signatureAgent, err := ingest.SignatureAgentFor(kid)
	if err != nil {
		return fmt.Errorf("IMPORT_KEY_FILE: %w", err)
	}
	clients := clientFactory{
		signatureAgent: signatureAgent, priv: priv,
		requestID: func() string { return reqctx.IDOrNew(ctx) },
	}

	release, held, err := db.TryAdvisoryLock(ctx, cfg.DSN, LockKey)
	if err != nil {
		return fmt.Errorf("importer: %w", err)
	}
	if !held {
		logger.Info("importer.skipped", "reason", "another import run holds the lock; no listing outcome was written")
		return nil
	}
	defer release()

	pool, err := db.Open(ctx, db.Config{DSN: cfg.DSN}, logger)
	if err != nil {
		return fmt.Errorf("importer: open database: %w", err)
	}
	defer pool.Close()
	queries := sqlc.New(pool)
	imports := repo.NewListingImportRepo(queries)
	plan, err := activeTenantListings(ctx, repo.NewTenantListRepo(queries), imports, logger)
	if err != nil {
		return err
	}
	deps := Deps{
		Pages:          repo.NewSitePagesRepo(queries),
		Fetch:          cfg.Fetch,
		CallerID:       kid,
		TermsDefaults:  cfg.TermsDefaults,
		Limits:         cfg.Limits,
		ListingTimeout: cfg.ListingTimeout,
	}
	run := tenantRun{deps: deps, clients: clients, imports: imports, logger: logger}
	return run.importAll(ctx, plan)
}

// activeTenantListings reads every tenant and, for each active one, its
// eligible listings. A tenant in any other state is logged as skipped and its
// listings are not read, so nothing is sent for it and nothing is written.
//
// Reading every tenant crosses the tenant boundary by design: the job serves
// the whole deployment, and each tenant's listings are then read under its own
// tenant id.
func activeTenantListings(
	ctx context.Context, tenants repo.TenantListRepo, imports repo.ListingImportRepo, logger *slog.Logger,
) ([]tenantListings, error) {
	all, err := tenants.ListAll(ctx) // admin:cross_tenant — the job serves every tenant; see doc above
	if err != nil {
		return nil, fmt.Errorf("importer: %w", err)
	}
	return planListings(all, func(tenantID string) ([]repo.ImportListing, error) {
		return imports.Eligible(ctx, tenantID)
	}, logger)
}

// planListings is the run's work: each active tenant in tenants, in order,
// with the listings eligible returns for it. A site listed on two tenants is
// in both tenants' listings, so it is imported once for each. A tenant in any
// other state gets one importer.seat.skipped line naming its status, and
// eligible is never called for it.
func planListings(
	tenants []repo.Tenant, eligible func(tenantID string) ([]repo.ImportListing, error), logger *slog.Logger,
) ([]tenantListings, error) {
	plan := make([]tenantListings, 0, len(tenants))
	for _, tenant := range tenants {
		if tenant.Status != repo.TenantStatusActive {
			logger.Info("importer.seat.skipped", "tenant_id", tenant.ID, "domain", tenant.Domain,
				"status", tenant.Status)
			continue
		}
		listings, err := eligible(tenant.ID)
		if err != nil {
			return nil, fmt.Errorf("importer: tenant %s: %w", tenant.ID, err)
		}
		plan = append(plan, tenantListings{tenant: tenant, listings: listings})
	}
	return plan, nil
}

// runCounts is what the run's importer.start and importer.done lines count:
// the tenants in the plan, every listing in it, and each tenant's listings by
// tenant id.
type runCounts struct {
	tenants  int
	listings int
	byTenant map[string]int
}

// countPlan counts plan for the run's importer.start and importer.done lines.
func countPlan(plan []tenantListings) runCounts {
	counts := runCounts{tenants: len(plan), byTenant: make(map[string]int, len(plan))}
	for _, p := range plan {
		counts.byTenant[p.tenant.ID] = len(p.listings)
		counts.listings += len(p.listings)
	}
	return counts
}

// tenantRun is what importing every tenant shares: the deps every listing
// takes, where each tenant's client comes from, the listing rows, and the log.
type tenantRun struct {
	deps    Deps
	clients clientFactory
	imports repo.ListingImportRepo
	logger  *slog.Logger
}

// importAll imports every planned tenant's listings through a client
// addressed to that tenant, logs the run's start and end, and turns the count
// of listings that did not complete into the run's result.
func (r tenantRun) importAll(ctx context.Context, plan []tenantListings) error {
	counts := countPlan(plan)
	denomination := r.deps.TermsDefaults.Resolved()
	r.logger.Info("importer.start", "tenants", counts.tenants, "contributor", r.deps.CallerID,
		"listings", counts.listings, "listings_by_tenant", counts.byTenant,
		"currency", denomination.Currency, "unit", denomination.Unit)

	incomplete := 0
	for _, p := range plan {
		if len(p.listings) == 0 {
			continue
		}
		client, err := r.clients.forTenant(p.tenant.Domain)
		if err != nil {
			return err
		}
		deps := r.deps
		deps.Client = client
		deps.Exchange = p.tenant.Domain
		incomplete += importListings(ctx, deps, r.imports, p.listings, r.logger)
	}
	r.logger.Info("importer.done", "tenants", counts.tenants, "listings", counts.listings,
		"listings_by_tenant", counts.byTenant, "incomplete", incomplete)
	if incomplete > 0 {
		return fmt.Errorf("%w: %d of %d", ErrIncomplete, incomplete, counts.listings)
	}
	return nil
}

// RunAndRecord imports one listing with Run and records the outcome on the
// listing's own row: the step every run of the job takes for each listing. The
// outcome is returned with the error when it could not be recorded, so the
// caller can still report what the run did.
func RunAndRecord(
	ctx context.Context, deps Deps, imports repo.ListingImportRepo, listing repo.ImportListing,
) (repo.ImportOutcome, error) {
	out := Run(ctx, deps, listing)
	n, err := imports.RecordOutcome(ctx, listing.TenantID, listing.Domain, out)
	if err != nil {
		return out, fmt.Errorf("importer: record the outcome of %s: %w", listing.Domain, err)
	}
	if n != 1 {
		return out, fmt.Errorf("importer: record the outcome of %s: %d rows written, want 1", listing.Domain, n)
	}
	return out, nil
}

// importListings runs every listing in turn, records each outcome and logs
// it, and returns how many listings did not complete: a failed, partial or
// unconfirmed run, or an outcome that could not be recorded. Each line names
// the listing's tenant, because one site listed on two tenants is imported,
// and logged, once for each.
func importListings(
	ctx context.Context, deps Deps, imports repo.ListingImportRepo,
	listings []repo.ImportListing, logger *slog.Logger,
) int {
	incomplete := 0
	for _, listing := range listings {
		out, err := RunAndRecord(ctx, deps, imports, listing)
		attrs := []any{
			"tenant_id", listing.TenantID,
			"domain", listing.Domain, "publisher", listing.PublisherID, "outcome", out.Outcome,
			"entries", out.Entries, "accepted", out.Accepted, "refused", out.Refused,
			"unconfirmed", out.Unconfirmed, "unsent", out.Unsent, "skipped", out.Skipped,
			"reason", out.FailureReason,
		}
		if err != nil {
			incomplete++
			logger.Error("importer.listing.unrecorded", append(attrs, "err", err)...)
			continue
		}
		failsRun, level := listingVerdict(out.Outcome)
		if failsRun {
			incomplete++
		}
		logger.Log(ctx, level, "importer.listing", attrs...)
	}
	return incomplete
}

// listingVerdict says whether a recorded outcome fails the run, and the level
// its importer.listing line is logged at. Anything but complete fails the run.
func listingVerdict(outcome string) (failsRun bool, level slog.Level) {
	if outcome != repo.ImportOutcomeComplete {
		return true, slog.LevelWarn
	}
	return false, slog.LevelInfo
}
