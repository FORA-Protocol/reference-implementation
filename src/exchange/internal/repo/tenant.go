// Package repo wraps sqlc's fat Querier interface with narrow per-domain
// interfaces. Services depend only on the interface they need; wiring
// composes them at startup — interface segregation at the ports.
//
// Error convention: exported sentinels carry a "repo:" prefix (e.g.
// ErrTenantNotFound); operational wrap errors do not — they read as a bare verb
// phrase ("get tenant by id: %w") because the call stack already localizes them.
// New code follows this split rather than prefixing wraps.
package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// Tenant is the domain-layer view of a tenant row: one Exchange SEAT. Decouples
// the service from sqlc-generated pgtype values so tests can construct fixtures
// without touching the DB layer.
//
// Domain is the hostname the seat answers on -- the Host every public request
// to the seat arrives with, and what a publisher's manifest names in
// exchanges[].domain. It is
// NOT a publisher's site; that is PublisherDomain.Domain, a separate namespace.
//
// The seat holds the PRIVATE half of the URL-signing key material, one
// reference per scheme. Which scheme a delivery URL is signed under, and the
// CloudFront key-pair id that goes with it, are facts about the site being
// delivered and are read from its PublisherDomain row (per ADR-026 D5).
type Tenant struct {
	ID            string
	Domain        string
	Ed25519KeyRef string
	RSAKeyRef     string
	// ReportingPolicy carries the raw tenants.reporting_policy JSONB. The
	// service decodes it (e.g. for default required_fields) close to the
	// callsite that needs the shape; storing as []byte keeps this repo type
	// shape-agnostic so adding a policy key does not ripple through every
	// service that reads a tenant.
	ReportingPolicy []byte
	// AllowBrokerRelay is the per-tenant opt-in for broker-on-behalf
	// reporting. When false, ReportUsage requires the verified httpsig
	// keyID to equal the obligation's agent_id; when true, a registered
	// BROKER caller is also accepted.
	AllowBrokerRelay bool
	// FeeRateBps is the tenant-level default platform commission in integer
	// basis points (1 bp = 0.01%), resolved at Authorize. A per-(tenant,
	// resource_owner) override (FeeOverrideRepo) supersedes it where present.
	// Server-side commercial term, never on the wire.
	FeeRateBps int
	// FeeRateNotes is optional operator commentary attached to the fee rate.
	// nil is SQL NULL (no note); a non-nil pointer is the stored note. The
	// admin SetTenantFeeRate write path sets it as a full replace.
	FeeRateNotes *string
	// ActivateNewAgentsByDefault is the per-tenant policy for whether a newly
	// registered agent starts active in the billing system-of-record. TRUE by
	// default; set out of band like the other tenant configuration columns.
	ActivateNewAgentsByDefault bool
	// Status is the seat's lifecycle state; StatusReason is the operator's
	// reason for it (empty when none was recorded) and StatusChangedAt when it
	// was set.
	Status          TenantStatus
	StatusReason    string
	StatusChangedAt time.Time
	// ConsoleHostname is the hostname of the seat's publisher console, empty
	// until the seat has one.
	ConsoleHostname string
	// TermsURI, TermsDigest and DefaultAgentCredits are the seat's own
	// settings. nil is SQL NULL: the Exchange's environment setting applies.
	TermsURI            *string
	TermsDigest         *string
	DefaultAgentCredits []byte
	// LedgerNamespace is the text put in front of every ledger id the seat
	// derives. nil is SQL NULL: unassigned; the seat must not use the ledger
	// until it has one. The empty string is the current seat of an upgraded
	// deployment; every other seat holds its tenant id and a colon.
	LedgerNamespace *string
}

// TenantStatus is a seat's lifecycle state.
type TenantStatus string

// The three seat states. A pending seat is being set up, an active seat does
// business, a suspended seat refuses new business and serves old business.
const (
	TenantStatusPending   TenantStatus = TenantStatus(sqlc.ForaTenantStatusPending)
	TenantStatusActive    TenantStatus = TenantStatus(sqlc.ForaTenantStatusActive)
	TenantStatusSuspended TenantStatus = TenantStatus(sqlc.ForaTenantStatusSuspended)
)

// TenantReadRepo is the read-only tenant contract the agent hot path depends on:
// ExchangeService (ByID) and CatalogService (ByDomain) resolve a tenant with no
// write capability in their dependency surface (interface segregation,
// Architecture Rule 3).
type TenantReadRepo interface {
	ByID(ctx context.Context, tenantID string) (Tenant, error)
	ByDomain(ctx context.Context, domain string) (Tenant, error)
}

// TenantWriteRepo is the admin control-plane write contract: AdminService's
// setters, and the activation policy the e2e control service (ADR-028 D6) sets.
// Every port takes an explicit pgx.Tx, so a caller can commit the write with
// whatever else belongs to it in one transaction (Architecture Rule 7):
// AdminService commits each setter and its audit-log row together, and the e2e
// control runs the activation write in a transaction of its own and writes no
// audit row. Every port returns rows-affected, so a call for a missing tenant is
// a detectable no-op rather than a silent success.
type TenantWriteRepo interface {
	// SetFeeRate replaces the tenant-level default commission (basis points) and
	// its operator note in one write. A nil notes clears the column to NULL.
	// Returns ErrFeeRateOutOfRange if bps violates the 0 <= bps < 10000 CHECK.
	SetFeeRate(ctx context.Context, tx pgx.Tx, tenantID string, bps int, notes *string) (int64, error)
	// SetReportingPolicy replaces the reporting_policy JSONB for a tenant.
	SetReportingPolicy(ctx context.Context, tx pgx.Tx, tenantID string, policyJSON []byte) (int64, error)
	// SetActivateNewAgentsByDefault flips whether a newly registered agent
	// starts active in the billing system-of-record. The column defaults to
	// TRUE on insert; this sets it either way. No admin RPC writes it yet, so
	// this port is currently the highest surface that reaches the column; the
	// e2e control service writes it through this port.
	SetActivateNewAgentsByDefault(ctx context.Context, tx pgx.Tx, tenantID string, active bool) (int64, error)
}

// TenantRelayPolicyRepo writes a tenant's broker-relay opt-in
// (tenants.allow_broker_relay). No admin RPC writes it: the seat's deployment
// sets it, and the e2e control service (ADR-028 D6) and the integration
// harnesses set it through this port rather than through a raw query. It
// returns rows-affected, so a call for a missing tenant is a detectable no-op.
type TenantRelayPolicyRepo interface {
	SetAllowBrokerRelay(ctx context.Context, tenantID string, allow bool) (int64, error)
}

// TenantListRepo reads every seat of the deployment. Its consumers are the
// seat map, which must know every seat before a request selects one, the
// catalog import job, which serves every seat in one run, and the start-up
// warning about seats left over from before the upgrade, which looks at every
// seat. So it is unfiltered by tenant_id by design.
type TenantListRepo interface {
	ListAll(ctx context.Context) ([]Tenant, error)
}

// NewTenantListRepo composes the seat-list port over the fat sqlc.Querier.
func NewTenantListRepo(q sqlc.Querier) TenantListRepo { return &tenantRepo{q: q} }

func (r *tenantRepo) ListAll(ctx context.Context) ([]Tenant, error) {
	rows, err := r.q.ListTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	out := make([]Tenant, 0, len(rows))
	for _, row := range rows {
		out = append(out, tenantFromRow(row))
	}
	return out, nil
}

// TenantConsoleLookupRepo finds the seat whose publisher console answers on a
// hostname. Its one consumer is the console's seat lookup, which names the
// console hostname instead of selecting a seat by Host, so it is unfiltered by
// tenant_id by design.
type TenantConsoleLookupRepo interface {
	// ByConsoleHostname returns the seat with that console hostname, compared
	// without case, or ErrTenantNotFound.
	ByConsoleHostname(ctx context.Context, hostname string) (Tenant, error)
}

// NewTenantConsoleLookupRepo composes the console-hostname read over the fat
// sqlc.Querier.
func NewTenantConsoleLookupRepo(q sqlc.Querier) TenantConsoleLookupRepo { return &tenantRepo{q: q} }

func (r *tenantRepo) ByConsoleHostname(ctx context.Context, hostname string) (Tenant, error) {
	row, err := r.q.GetTenantByConsoleHostname(ctx, hostname)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Tenant{}, ErrTenantNotFound
		}
		return Tenant{}, fmt.Errorf("get tenant by console hostname: %w", err)
	}
	return tenantFromRow(row), nil
}

// NewTenantRelayPolicyRepo composes the relay-policy write port over the fat
// sqlc.Querier.
func NewTenantRelayPolicyRepo(q sqlc.Querier) TenantRelayPolicyRepo { return &tenantRepo{q: q} }

// NewTenantReadRepo composes the read-only tenant ports over the fat sqlc.Querier.
func NewTenantReadRepo(q sqlc.Querier) TenantReadRepo { return &tenantRepo{q: q} }

// NewTenantWriteRepo composes the admin write ports over the fat sqlc.Querier.
// Same concrete *tenantRepo as NewTenantReadRepo — the split is at the interface,
// not the implementation.
func NewTenantWriteRepo(q sqlc.Querier) TenantWriteRepo { return &tenantRepo{q: q} }

type tenantRepo struct{ q sqlc.Querier }

// ErrTenantNotFound is returned when a tenant lookup has no match.
var ErrTenantNotFound = errors.New("repo: tenant not found")

func (r *tenantRepo) ByID(ctx context.Context, tenantID string) (Tenant, error) {
	row, err := r.q.GetTenantByID(ctx, tenantID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Tenant{}, ErrTenantNotFound
		}
		return Tenant{}, fmt.Errorf("get tenant by id: %w", err)
	}
	return tenantFromRow(row), nil
}

func (r *tenantRepo) ByDomain(ctx context.Context, domain string) (Tenant, error) {
	row, err := r.q.GetTenantByDomain(ctx, domain)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Tenant{}, ErrTenantNotFound
		}
		return Tenant{}, fmt.Errorf("get tenant by domain: %w", err)
	}
	return tenantFromRow(row), nil
}

func (r *tenantRepo) SetFeeRate(
	ctx context.Context, tx pgx.Tx, tenantID string, bps int, notes *string,
) (int64, error) {
	v, err := guardFeeRateBps(bps)
	if err != nil {
		return 0, err
	}
	n, err := sqlc.New(tx).SetTenantFeeRateBps(ctx, sqlc.SetTenantFeeRateBpsParams{
		TenantID:     tenantID,
		FeeRateBps:   v,
		FeeRateNotes: pgTextPtr(notes),
	})
	return n, mapCheckWriteErr(err, "set tenant fee rate", ErrFeeRateOutOfRange)
}

func (r *tenantRepo) SetReportingPolicy(
	ctx context.Context, tx pgx.Tx, tenantID string, policyJSON []byte,
) (int64, error) {
	n, err := sqlc.New(tx).SetTenantReportingPolicy(ctx, sqlc.SetTenantReportingPolicyParams{
		TenantID:        tenantID,
		ReportingPolicy: policyJSON,
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant reporting policy: %w", err)
	}
	return n, nil
}

func (r *tenantRepo) SetActivateNewAgentsByDefault(
	ctx context.Context, tx pgx.Tx, tenantID string, active bool,
) (int64, error) {
	n, err := sqlc.New(tx).SetTenantActivateNewAgentsByDefault(ctx,
		sqlc.SetTenantActivateNewAgentsByDefaultParams{
			TenantID:                   tenantID,
			ActivateNewAgentsByDefault: active,
		})
	if err != nil {
		return 0, fmt.Errorf("set tenant activate_new_agents_by_default: %w", err)
	}
	return n, nil
}

func (r *tenantRepo) SetAllowBrokerRelay(ctx context.Context, tenantID string, allow bool) (int64, error) {
	n, err := r.q.SetTenantAllowBrokerRelay(ctx, sqlc.SetTenantAllowBrokerRelayParams{
		TenantID:         tenantID,
		AllowBrokerRelay: allow,
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant allow_broker_relay: %w", err)
	}
	return n, nil
}

func tenantFromRow(row sqlc.ForaTenant) Tenant {
	return Tenant{
		ID:                         row.TenantID,
		Domain:                     row.Domain,
		Ed25519KeyRef:              row.Ed25519KeyRef,
		RSAKeyRef:                  textOrEmpty(row.RsaKeyRef),
		ReportingPolicy:            row.ReportingPolicy,
		AllowBrokerRelay:           row.AllowBrokerRelay,
		FeeRateBps:                 int(row.FeeRateBps),
		FeeRateNotes:               textFromPG(row.FeeRateNotes),
		ActivateNewAgentsByDefault: row.ActivateNewAgentsByDefault,
		Status:                     TenantStatus(row.Status),
		StatusReason:               textOrEmpty(row.StatusReason),
		StatusChangedAt:            row.StatusChangedAt.Time,
		ConsoleHostname:            textOrEmpty(row.ConsoleHostname),
		TermsURI:                   textFromPG(row.TermsUri),
		TermsDigest:                textFromPG(row.TermsDigest),
		DefaultAgentCredits:        row.DefaultAgentCredits,
		LedgerNamespace:            textFromPG(row.LedgerNamespace),
	}
}

func textOrEmpty(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}
