//go:build integration

package repo_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/agentid/agentidtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// These are persistence round-trips (repo → sqlc → Postgres and back) that
// arrange and assert through the production repository surfaces. They stay at
// the repository tier deliberately: what they pin is the registration insert's
// first-write-wins behaviour and its winner flag, which no RPC exposes —
// Register answers the same billing_ref to the winner and the loser, so a test
// driven through it could not tell the two apart.

// createRegistration drives AgentRepo.CreateRegistrationIfAbsent through a real
// transaction, which is the only way to call it: its production caller writes
// an audit row in the same commit.
func createRegistration(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, agents repo.AgentRepo, reg repo.AgentRegistration,
) (repo.AgentRegistration, bool, error) {
	t.Helper()
	var (
		got repo.AgentRegistration
		won bool
	)
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var terr error
		got, won, terr = agents.CreateRegistrationIfAbsent(ctx, tx, reg)
		return terr
	})
	return got, won, err
}

// seedAgent registers an agent through the production write surface
// (AgentRepo.Upsert), the same path the httpsig registry uses.
func seedAgent(t *testing.T, ctx context.Context, agents repo.AgentRepo, id string) repo.Agent {
	t.Helper()
	a, err := agents.Upsert(ctx, repo.Agent{ID: id, PublicKey: []byte{0x01}, RequesterType: "AGENT"})
	if err != nil {
		t.Fatalf("seed agent %s: %v", id, err)
	}
	return a
}

func readOnTenant(
	t *testing.T,
	ctx context.Context,
	agents repo.AgentRepo,
	tenantID, agentID string,
) repo.AgentOnTenant {
	t.Helper()
	got, err := agents.ByIDOnTenant(ctx, tenantID, agentID)
	if err != nil {
		t.Fatalf("ByIDOnTenant(%s, %s): %v", tenantID, agentID, err)
	}
	return got
}

// TestAgentRegistration_FirstWriteWinsPerTenant: the first registration on a
// seat is stored and reported as the winner; a second one with another
// billing_ref and digest is not, returns the stored row, and changes nothing.
func TestAgentRegistration_FirstWriteWinsPerTenant(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	const agentID = "agent.example.com"
	seedTenantRow(t, ctx, pool, "t-a", "a.exchange.example")
	seedAgent(t, ctx, agents, agentID)
	if reg := readOnTenant(t, ctx, agents, "t-a", agentID).Registration; reg != nil {
		t.Fatalf("fresh agent registration = %+v, want none", reg)
	}

	digest := "sha256:" + strings.Repeat("a", 64)
	first, won, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-a", AgentID: agentID, BillingRef: "br-first", AcceptedTermsDigest: &digest,
	})
	if err != nil || !won {
		t.Fatalf("first CreateRegistrationIfAbsent = (won %v, %v), want (true, nil)", won, err)
	}
	other := "sha256:" + strings.Repeat("b", 64)
	second, won, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-a", AgentID: agentID, BillingRef: "br-second", AcceptedTermsDigest: &other,
	})
	if err != nil || won {
		t.Fatalf("second CreateRegistrationIfAbsent = (won %v, %v), want (false, nil)", won, err)
	}
	if second.BillingRef != "br-first" || second.AcceptedTermsDigest == nil || *second.AcceptedTermsDigest != digest {
		t.Errorf("second call returned %+v, want the stored br-first with the first digest", second)
	}
	reg := readOnTenant(t, ctx, agents, "t-a", agentID).Registration
	if reg == nil || reg.BillingRef != "br-first" || *reg.AcceptedTermsDigest != digest ||
		!reg.RegisteredAt.Equal(first.RegisteredAt) {
		t.Errorf("stored registration = %+v, want the first write unchanged", reg)
	}
}

// TestAgentRegistration_NoDigestStoresNull: a seat that publishes no terms
// digest stores none, and the read keeps nil distinct from an empty string.
func TestAgentRegistration_NoDigestStoresNull(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	seedTenantRow(t, ctx, pool, "t-a", "a.exchange.example")
	seedAgent(t, ctx, agents, "nodigest.example.com")
	if _, _, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-a", AgentID: "nodigest.example.com", BillingRef: "br-nodigest",
	}); err != nil {
		t.Fatalf("CreateRegistrationIfAbsent: %v", err)
	}
	if reg := readOnTenant(t, ctx, agents, "t-a", "nodigest.example.com").Registration; reg.AcceptedTermsDigest != nil {
		t.Errorf("AcceptedTermsDigest = %q, want nil", *reg.AcceptedTermsDigest)
	}
}

// TestAgentRegistration_OneAgentTwoTenants: one agent row holds a separate
// registration on each seat, and a seat it never registered on reads none.
func TestAgentRegistration_OneAgentTwoTenants(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	const agentID = "two-seats.example.com"
	for _, tenant := range []string{"t-a", "t-b", "t-c"} {
		seedTenantRow(t, ctx, pool, tenant, tenant+".exchange.example")
	}
	seedAgent(t, ctx, agents, agentID)
	for _, tenant := range []string{"t-a", "t-b"} {
		if _, won, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
			TenantID: tenant, AgentID: agentID, BillingRef: "br-" + tenant,
		}); err != nil || !won {
			t.Fatalf("register on %s = (won %v, %v), want (true, nil)", tenant, won, err)
		}
	}
	for tenant, want := range map[string]string{"t-a": "br-t-a", "t-b": "br-t-b", "t-c": ""} {
		got := readOnTenant(t, ctx, agents, tenant, agentID)
		if got.BillingRef() != want || got.ID != agentID || got.TenantID != tenant {
			t.Errorf("on %s: (id %q, tenant %q, ref %q), want (%q, %q, %q)",
				tenant, got.ID, got.TenantID, got.BillingRef(), agentID, tenant, want)
		}
	}
}

// TestAgentRegistration_UnknownTenantOrAgentRefused: a registration must name a
// seat and an agent that exist; each refusal maps to its own sentinel and
// stores nothing.
func TestAgentRegistration_UnknownTenantOrAgentRefused(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	seedTenantRow(t, ctx, pool, "t-a", "a.exchange.example")
	seedAgent(t, ctx, agents, "known.example.com")

	_, _, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-missing", AgentID: "known.example.com", BillingRef: "br-x",
	})
	if !errors.Is(err, repo.ErrTenantNotFound) {
		t.Errorf("register on an unknown seat = %v, want ErrTenantNotFound", err)
	}
	_, _, err = createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-a", AgentID: "ghost.example.com", BillingRef: "br-y",
	})
	if !errors.Is(err, repo.ErrAgentNotFound) {
		t.Errorf("register an unknown agent = %v, want ErrAgentNotFound", err)
	}
	if _, err := agents.ByIDOnTenant(ctx, "t-a", "ghost.example.com"); !errors.Is(err, repo.ErrAgentNotFound) {
		t.Errorf("ByIDOnTenant(unknown agent) = %v, want ErrAgentNotFound", err)
	}
	if reg := readOnTenant(t, ctx, agents, "t-a", "known.example.com").Registration; reg != nil {
		t.Errorf("registration after the refusals = %+v, want none", reg)
	}
}

// TestAgentRegistration_UpsertOnKeyRotationKeepsRegistrations is the ADR-021 D3
// promise carried to seats: a key rotation re-upserts the identity and leaves
// every seat's registration intact.
func TestAgentRegistration_UpsertOnKeyRotationKeepsRegistrations(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	const agentID = "rotating.example.com"
	seedTenantRow(t, ctx, pool, "t-a", "a.exchange.example")
	seedTenantRow(t, ctx, pool, "t-b", "b.exchange.example")
	seedAgent(t, ctx, agents, agentID)
	for _, tenant := range []string{"t-a", "t-b"} {
		if _, _, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
			TenantID: tenant, AgentID: agentID, BillingRef: "br-" + tenant,
		}); err != nil {
			t.Fatalf("register on %s: %v", tenant, err)
		}
	}
	if _, err := agents.Upsert(ctx, repo.Agent{ID: agentID, PublicKey: []byte{0x99}, RequesterType: "AGENT"}); err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	for _, tenant := range []string{"t-a", "t-b"} {
		got := readOnTenant(t, ctx, agents, tenant, agentID)
		if got.BillingRef() != "br-"+tenant || got.PublicKey[0] != 0x99 {
			t.Errorf(
				"on %s after rotation: ref %q key %x, want br-%s with the new key",
				tenant,
				got.BillingRef(),
				got.PublicKey,
				tenant,
			)
		}
	}
}

// TestTenantActivateNewAgentsByDefault drives the activation policy through the
// tenant repository ports: read TRUE on a fresh tenant with TenantReadRepo, flip
// it with TenantWriteRepo.SetActivateNewAgentsByDefault, read FALSE back. The
// write port is the highest surface that reaches this column — no admin RPC
// writes it — and the missing public surface is filed as its own task.
//
// The seat is arranged through repo.SeatProvisionRepo, the port a deployment's
// boot fixture provisions its seats through, with the schema's default policy.
func TestTenantActivateNewAgentsByDefault(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	q := sqlc.New(pool)
	const tenantID = "t-activation"
	seedTenantRow(t, ctx, pool, tenantID, "activation.example.com")
	tenants := repo.NewTenantReadRepo(q)

	fresh, err := tenants.ByID(ctx, tenantID)
	if err != nil {
		t.Fatalf("ByID (fresh tenant): %v", err)
	}
	if !fresh.ActivateNewAgentsByDefault {
		t.Error("fresh tenant ActivateNewAgentsByDefault = false, want true (column default)")
	}

	writer := repo.NewTenantWriteRepo(q)
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		n, err := writer.SetActivateNewAgentsByDefault(ctx, tx, tenantID, false)
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("rows affected = %d, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("flip activation default: %v", err)
	}
	flipped, err := tenants.ByID(ctx, tenantID)
	if err != nil {
		t.Fatalf("ByID (after flip): %v", err)
	}
	if flipped.ActivateNewAgentsByDefault {
		t.Error("ActivateNewAgentsByDefault after flip = true, want false")
	}

	// A write for a tenant that does not exist reports 0 rows affected instead
	// of succeeding silently. This is what the query's :execrows annotation
	// buys: with :exec the call below would be indistinguishable from a real
	// update, and a typo in a tenant id would look like a working flip.
	if err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		n, err := writer.SetActivateNewAgentsByDefault(ctx, tx, "t-does-not-exist", false)
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("rows affected = %d, want 0 for a missing tenant", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("flip activation default for a missing tenant: %v", err)
	}
}

// TestAgentRepo_KeysOnCanonicalHost pins the invariant at its owner. The agents
// table is keyed on an agent's canonical directory host, and that used to hold
// only because six call sites across three layers each remembered to normalize
// before calling in — by audit rather than by construction, so the seventh caller
// would silently create the duplicate row the whole derivation exists to prevent.
//
// Written through the raw spelling, read back through several others, and the
// stored key itself asserted: Agent.ID is the column value the row came back
// with, so it is the identity, not an echo of the argument.
func TestAgentRepo_KeysOnCanonicalHost(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))

	const canonical = "repo-canon.example"
	// Every folding axis at once, on the WRITE side.
	written, err := agents.Upsert(ctx, repo.Agent{
		ID: "https://Repo-Canon.Example:0443", PublicKey: []byte{0x11}, RequesterType: "AGENT",
	})
	if err != nil {
		t.Fatalf("Upsert with a raw spelling: %v", err)
	}
	if written.ID != canonical {
		t.Fatalf("Upsert stored agent_id %q; want %q — the column holds the identity, "+
			"not the spelling the caller happened to use", written.ID, canonical)
	}

	for _, spelling := range []string{
		canonical,
		"https://repo-canon.example",
		"HTTPS://Repo-Canon.Example.",
		"repo-canon.example:443",
		"http://repo-canon.example:80",
	} {
		got, err := agents.ByID(ctx, spelling)
		if err != nil {
			t.Errorf("ByID(%q): %v — this spelling names the same agent", spelling, err)
			continue
		}
		if got.ID != canonical {
			t.Errorf("ByID(%q).ID = %q; want %q", spelling, got.ID, canonical)
		}
	}

	// A second write under yet another spelling must update the one row rather
	// than add a second: the registration made under the first survives, which is
	// the consequence that made duplicate rows expensive.
	seedTenantRow(t, ctx, pool, "t-canon", "canon.exchange.example")
	if _, _, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
		TenantID: "t-canon", AgentID: "HTTPS://REPO-CANON.EXAMPLE", BillingRef: "br-canon",
	}); err != nil {
		t.Fatalf("CreateRegistrationIfAbsent under another spelling: %v", err)
	}
	if _, err := agents.Upsert(ctx, repo.Agent{
		ID: "http://repo-canon.example:80", PublicKey: []byte{0x22}, RequesterType: "AGENT",
	}); err != nil {
		t.Fatalf("re-Upsert: %v", err)
	}
	if got := readOnTenant(t, ctx, agents, "t-canon", "repo-canon.example:443").BillingRef(); got != "br-canon" {
		t.Errorf("BillingRef = %q after re-upsert under another spelling; want %q — a second "+
			"row would have carried none", got, "br-canon")
	}
}

// TestAgentRepo_RefusesNonHostAgentID is the negative half. A value that names no
// host can never key a row, so the repo refuses it rather than passing it to SQL,
// where a read would miss silently and a write would create a row nothing can
// reach.
func TestAgentRepo_RefusesNonHostAgentID(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))

	// The shared corpus, so a new refusal class added to agentid reaches this layer
	// without anyone remembering this file. The empty string is kept separately: it
	// is a missing value rather than a malformed one, and the corpus draws that line.
	cases := append([]agentidtest.NonHostValue{{Name: "empty", Value: ""}},
		agentidtest.NonHostValues()...)
	for _, tc := range cases {
		bad := tc.Value
		t.Run(tc.Name, func(t *testing.T) {
			if _, err := agents.ByID(ctx, bad); !errors.Is(err, repo.ErrAgentIDNotAHost) {
				t.Errorf("ByID(%q) = %v; want ErrAgentIDNotAHost", bad, err)
			}
			if _, err := agents.Upsert(ctx, repo.Agent{
				ID: bad, PublicKey: []byte{0x33}, RequesterType: "AGENT",
			}); !errors.Is(err, repo.ErrAgentIDNotAHost) {
				t.Errorf("Upsert(%q) = %v; want ErrAgentIDNotAHost — this value would have "+
					"become an agents-table key", bad, err)
			}
			if _, err := agents.ByIDOnTenant(ctx, "t-any", bad); !errors.Is(err, repo.ErrAgentIDNotAHost) {
				t.Errorf("ByIDOnTenant(%q) = %v; want ErrAgentIDNotAHost", bad, err)
			}
			if _, _, err := createRegistration(t, ctx, pool, agents, repo.AgentRegistration{
				TenantID: "t-any", AgentID: bad, BillingRef: "br-x",
			}); !errors.Is(err, repo.ErrAgentIDNotAHost) {
				t.Errorf("CreateRegistrationIfAbsent(%q) = %v; want ErrAgentIDNotAHost", bad, err)
			}
		})
	}
}

// TestAgentRepo_EveryReadCarriesTheFirstRegisteredAt pins Agent.RegisteredAt as
// its comment states it: Upsert's answer, ByID and ByIDOnTenant all carry the
// time the row was first written, and a later Upsert keeps it, whatever value
// the caller put in the field. A persistence round-trip (repo → sqlc → Postgres
// and back): no RPC reads agents.registered_at back.
func TestAgentRepo_EveryReadCarriesTheFirstRegisteredAt(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	agents := repo.NewAgentRepo(sqlc.New(pool))
	seedTenantRow(t, ctx, pool, "t-first", "first.exchange.example")

	const id = "repo-first.example"
	written, err := agents.Upsert(ctx, repo.Agent{ID: id, PublicKey: []byte{0x01}, RequesterType: "AGENT"})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	first := written.RegisteredAt
	if first.IsZero() {
		t.Fatal("Upsert answered no RegisteredAt")
	}
	byID, err := agents.ByID(ctx, id)
	if err != nil {
		t.Fatalf("ByID: %v", err)
	}
	onTenant := readOnTenant(t, ctx, agents, "t-first", id)
	rotated, err := agents.Upsert(ctx, repo.Agent{
		ID: id, PublicKey: []byte{0x02}, RequesterType: "AGENT", RegisteredAt: first.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("re-Upsert: %v", err)
	}
	for read, got := range map[string]time.Time{
		"ByID": byID.RegisteredAt, "ByIDOnTenant": onTenant.RegisteredAt, "the rotating Upsert": rotated.RegisteredAt,
	} {
		if !got.Equal(first) {
			t.Errorf("%s carries RegisteredAt %v, want the first write's %v", read, got, first)
		}
	}
}
