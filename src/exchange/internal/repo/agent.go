package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/agentid"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// Agent is the domain view of an agents row: the agent's identity, which is
// global to the deployment (ADR-026 S2). What the agent holds on a seat is its
// AgentRegistration there.
type Agent struct {
	ID            string
	PublicKey     []byte
	DiscoveryURL  string
	RequesterType string
	// RegisteredAt is when the agent's row was first written. Every read fills
	// it, and so does Upsert's answer. Upsert never writes it: the database sets
	// it on the first insert and a later upsert, a key rotation included, keeps
	// that first value.
	RegisteredAt time.Time
}

// AgentRegistration is an agent's registration on one seat: the billing
// account id the Exchange minted for it there and the terms it accepted. It is
// written once, by Register, and never overwritten.
type AgentRegistration struct {
	TenantID   string
	AgentID    string
	BillingRef string
	// AcceptedTermsDigest is the digest of the licensing terms this registration
	// accepted. It is a POINTER, not a string: nil means the seat published no
	// digest when the agent registered, which is a different fact from an
	// accepted digest.
	AcceptedTermsDigest *string
	RegisteredAt        time.Time
}

// AgentOnTenant is an agent row with its registration on the seat TenantID.
// Registration is nil when the agent has not registered on that seat.
type AgentOnTenant struct {
	Agent
	TenantID     string
	Registration *AgentRegistration
}

// BillingRef is the agent's billing account id on the seat, or "" when it has
// not registered there.
func (a AgentOnTenant) BillingRef() string {
	if a.Registration == nil {
		return ""
	}
	return a.Registration.BillingRef
}

// AgentRepo is the narrow agent contract.
//
// Every method's agent id is reduced through agentid.FromDirectory before it
// reaches SQL — see agentKey. The agents table is keyed on an agent's CANONICAL
// directory host, and that invariant used to hold only because each of six call
// sites across three layers remembered to normalize first. It held by audit
// rather than by construction, so the seventh caller to write
// s.agents.ByID(ctx, someDirectory) would silently create the duplicate row the
// whole derivation exists to prevent. Enforcing it here makes the column's owner
// responsible for its own column, which is the one place a caller cannot forget.
//
// Callers that already normalize are unaffected: agentid.FromDirectory is
// idempotent, so the second pass is a documented no-op rather than a second
// derivation that has to agree with the first.
type AgentRepo interface {
	// ByID reads the agent's identity alone.
	ByID(ctx context.Context, agentID string) (Agent, error)
	// ByIDOnTenant reads the agent and its registration on tenantID in one
	// query. ErrAgentNotFound when the agent row does not exist; a nil
	// Registration when the agent has not registered on that seat.
	ByIDOnTenant(ctx context.Context, tenantID, agentID string) (AgentOnTenant, error)
	// Upsert writes the identity. It never touches a registration, so a key
	// rotation leaves every seat's registration intact.
	Upsert(ctx context.Context, a Agent) (Agent, error)
	// CreateRegistrationIfAbsent stores reg, first write wins per (seat,
	// agent). It returns the stored registration and whether this call wrote
	// it. It takes the transaction because its caller writes the audit row in
	// the same commit.
	CreateRegistrationIfAbsent(ctx context.Context, tx pgx.Tx, reg AgentRegistration) (AgentRegistration, bool, error)
}

// ErrAgentNotFound is returned when an agent lookup has no match.
var ErrAgentNotFound = errors.New("repo: agent not found")

// ErrAgentIDNotAHost is returned when a value handed to this repo as an agent id
// does not name a host. Such a value can never key a row — the column holds
// canonical directory hosts — so it is refused rather than passed to SQL, where
// it would either miss silently on a read or create an unreachable row on a
// write.
//
// It is an alias of agentid.ErrNotAHost, not a second sentinel: one condition,
// one thing to match on. A caller may use either name; errors.Is answers the same.
var ErrAgentIDNotAHost = agentid.ErrNotAHost

// NewAgentRepo composes an AgentRepo over a sqlc.Querier.
func NewAgentRepo(q sqlc.Querier) AgentRepo { return &agentRepo{q: q} }

type agentRepo struct{ q sqlc.Querier }

// agentKey reduces a caller-supplied agent id to the string the column is keyed
// on. It is the single gate every method below passes through, so the invariant
// is a property of the repository rather than of the callers.
func agentKey(agentID string) (string, error) {
	// No re-wrap: FromDirectory already reports agentid.ErrNotAHost, which is what
	// ErrAgentIDNotAHost names. Wrapping it again only lengthened the chain.
	return agentid.FromDirectory(agentID)
}

func (r *agentRepo) ByID(ctx context.Context, agentID string) (Agent, error) {
	key, err := agentKey(agentID)
	if err != nil {
		return Agent{}, err
	}
	row, err := r.q.GetAgent(ctx, key)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Agent{}, ErrAgentNotFound
		}
		return Agent{}, fmt.Errorf("get agent: %w", err)
	}
	return agentFromRow(row), nil
}

func (r *agentRepo) Upsert(ctx context.Context, a Agent) (Agent, error) {
	key, err := agentKey(a.ID)
	if err != nil {
		return Agent{}, err
	}
	row, err := r.q.UpsertAgent(ctx, sqlc.UpsertAgentParams{
		AgentID:       key,
		PublicKey:     a.PublicKey,
		DiscoveryUrl:  pgText(a.DiscoveryURL),
		RequesterType: sqlc.ForaRequesterType(a.RequesterType),
	})
	if err != nil {
		return Agent{}, fmt.Errorf("upsert agent: %w", err)
	}
	return agentFromRow(row), nil
}

func (r *agentRepo) ByIDOnTenant(ctx context.Context, tenantID, agentID string) (AgentOnTenant, error) {
	key, err := agentKey(agentID)
	if err != nil {
		return AgentOnTenant{}, err
	}
	row, err := r.q.GetAgentOnTenant(ctx, sqlc.GetAgentOnTenantParams{TenantID: tenantID, AgentID: key})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AgentOnTenant{}, ErrAgentNotFound
		}
		return AgentOnTenant{}, fmt.Errorf("get agent on tenant: %w", err)
	}
	out := AgentOnTenant{TenantID: tenantID, Agent: Agent{
		ID:            row.AgentID,
		PublicKey:     row.PublicKey,
		DiscoveryURL:  textOrEmpty(row.DiscoveryUrl),
		RequesterType: string(row.RequesterType),
		RegisteredAt:  row.RegisteredAt.Time,
	}}
	if row.RegistrationBillingRef.Valid {
		out.Registration = &AgentRegistration{
			TenantID:            tenantID,
			AgentID:             row.AgentID,
			BillingRef:          row.RegistrationBillingRef.String,
			AcceptedTermsDigest: textFromPG(row.RegistrationAcceptedTermsDigest),
			RegisteredAt:        row.RegistrationRegisteredAt.Time,
		}
	}
	return out, nil
}

// CreateRegistrationIfAbsent stores the registration, first write wins. The
// INSERT ... ON CONFLICT DO NOTHING makes a repeat a no-op; on zero rows the
// stored registration is re-read and returned, and the stored billing_ref wins
// (ADR-021 D4).
//
// The SECOND return says whether this call's INSERT won. A caller that only
// reads the returned registration cannot tell the winner from the loser, and a
// caller that writes an audit row on every success would then record two
// registrations for one account. Two concurrent first registrations of one
// agent on one seat reach exactly that.
//
// Both statements bind the caller's transaction: a pool-bound re-read inside a
// transaction takes a second connection, which can deadlock when the
// transaction holds the last one, and reads outside the transaction's snapshot.
func (r *agentRepo) CreateRegistrationIfAbsent(
	ctx context.Context, tx pgx.Tx, reg AgentRegistration,
) (AgentRegistration, bool, error) {
	key, err := agentKey(reg.AgentID)
	if err != nil {
		return AgentRegistration{}, false, err
	}
	q := sqlc.New(tx)
	row, err := q.InsertAgentRegistrationIfAbsent(ctx, sqlc.InsertAgentRegistrationIfAbsentParams{
		TenantID:            reg.TenantID,
		AgentID:             key,
		BillingRef:          reg.BillingRef,
		AcceptedTermsDigest: pgTextPtr(reg.AcceptedTermsDigest),
	})
	if err == nil {
		return registrationFromRow(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return AgentRegistration{}, false, mapInsertErr(err, "insert agent registration", nil,
			fkSentinel{constraint: "agent_registrations_tenant_id_fkey", err: ErrTenantNotFound},
			fkSentinel{constraint: "agent_registrations_agent_id_fkey", err: ErrAgentNotFound})
	}
	row, err = q.GetAgentRegistration(ctx, sqlc.GetAgentRegistrationParams{TenantID: reg.TenantID, AgentID: key})
	if err != nil {
		return AgentRegistration{}, false, fmt.Errorf("get agent registration: %w", err)
	}
	return registrationFromRow(row), false, nil
}

func registrationFromRow(row sqlc.ForaAgentRegistration) AgentRegistration {
	return AgentRegistration{
		TenantID:            row.TenantID,
		AgentID:             row.AgentID,
		BillingRef:          row.BillingRef,
		AcceptedTermsDigest: textFromPG(row.AcceptedTermsDigest),
		RegisteredAt:        row.RegisteredAt.Time,
	}
}

func agentFromRow(row sqlc.ForaAgent) Agent {
	return Agent{
		ID:            row.AgentID,
		PublicKey:     row.PublicKey,
		DiscoveryURL:  textOrEmpty(row.DiscoveryUrl),
		RequesterType: string(row.RequesterType),
		RegisteredAt:  row.RegisteredAt.Time,
	}
}
