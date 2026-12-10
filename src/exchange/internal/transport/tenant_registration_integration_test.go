//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync"
	"testing"

	connect "connectrpc.com/connect"

	rwktestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
)

// An agent keeps one identity in the deployment and registers with each seat
// separately: its own billing_ref, terms acceptance, system-of-record account
// and ledger account on each. Register goes in through the RPC on the seat's
// hostname and the result is read back through GetAccountStatus on the same
// hostname, so each leg is a protocol round-trip. Two facts have no public read
// surface and are read one tier lower, as the register tests already do: the
// system-of-record account (through its port) and the audit row (through
// AuditRepo).
//
// The in-memory billing adapter these tests run on keys balances by
// billing_ref alone, so a balance cannot show which seat the Exchange named. The recording decorator
// over the real adapter keeps the (tenant, billing_ref) pair of every
// EnsureAgentAccount and Credit call, and the tests assert those pairs.

// Seat A is the harness seat (environment terms and credit); seat B is
// ownSettingsTenant (its own terms digest and credit).
var (
	tenantAHost = harnessExchangeDomain
	tenantBHost = ownSettingsTenant
	tenantBID   = "t_" + ownSettingsTenant
)

// twoTenantRegister is tenantSettingsExchange with its billing adapter wrapped,
// innermost first, by a Credit fault switch and the recording decorator.
func twoTenantRegister(t *testing.T) (*registerHarness, *recordingAdapter, *creditFailingAdapter) {
	t.Helper()
	return twoTenantRegisterWith(t, func(*exchangeServerDeps) {})
}

// twoTenantRegisterWith is twoTenantRegister whose server dependencies adjust
// changes first: the registration schema it publishes, the billing adapter the
// wrappers go around, or the billing_ref generator.
func twoTenantRegisterWith(
	t *testing.T, adjust func(*exchangeServerDeps),
) (*registerHarness, *recordingAdapter, *creditFailingAdapter) {
	t.Helper()
	base := tenantSettingsExchange(t)
	var (
		rec   *recordingAdapter
		fault *creditFailingAdapter
	)
	h := base.restartedWith(t, func(d *exchangeServerDeps) {
		adjust(d)
		fault = &creditFailingAdapter{Adapter: d.bill, inject: errLedgerDown}
		rec = newRecordingAdapter(fault)
		d.bill = rec
	})
	return h, rec, fault
}

// tenantDigest is the terms digest the seat at host publishes.
func tenantDigest(host string) string {
	if host == tenantBHost {
		return testutil.RevisedTermsDigest
	}
	return testutil.TermsDigest
}

// registerAt registers a on the seat at host with that seat's digest and
// returns the billing_ref.
func registerAt(t *testing.T, h *registerHarness, a *registerAgent, host string) string {
	t.Helper()
	resp, err := tenantClient(h, host, a).Register(h.ctx,
		connect.NewRequest(exchangetest.RegisterRequest(host, nil, tenantDigest(host))))
	if err != nil {
		t.Fatalf("register %s on %s: %v", a.id, host, err)
	}
	return resp.Msg.GetBillingRef()
}

// statusAt reads a's account status on the seat at host.
func statusAt(h *registerHarness, a *registerAgent, host string) (string, string, bool, error) {
	resp, err := tenantClient(h, host, a).GetAccountStatus(h.ctx,
		connect.NewRequest(exchangetest.AccountStatusRequest(host)))
	if err != nil {
		return "", "", false, err
	}
	return resp.Msg.GetBillingRef(), resp.Msg.GetTermsDigest(), resp.Msg.GetActive(), nil
}

func requireNotFoundAt(t *testing.T, h *registerHarness, a *registerAgent, host string) {
	t.Helper()
	if _, _, _, err := statusAt(h, a, host); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("account status of %s on %s = %v, want NotFound", a.id, host, err)
	}
}

// ledgerCallsFor lists the recorded EnsureAgentAccount and Credit calls naming
// ref, as (method, tenant) pairs.
func ledgerCallsFor(rec *recordingAdapter, ref string) []accountEvent {
	var out []accountEvent
	for _, e := range rec.accountEventLog() {
		if e.BillingRef == ref {
			out = append(out, accountEvent{Method: e.Method, TenantID: e.TenantID})
		}
	}
	return out
}

// requireLedgerCallsOn checks that ref's ledger calls were exactly
// EnsureAgentAccount then Credit, repeated times, each naming tenant.
func requireLedgerCallsOn(t *testing.T, rec *recordingAdapter, ref, tenant string, times int) {
	t.Helper()
	calls := ledgerCallsFor(rec, ref)
	if len(calls) != 2*times {
		t.Fatalf("ledger calls for %s = %+v, want %d pairs", ref, calls, times)
	}
	for i, c := range calls {
		want := []string{"EnsureAgentAccount", "Credit"}[i%2]
		if c.Method != want || c.TenantID != tenant {
			t.Errorf("ledger call %d for %s = %+v, want %s on %s", i, ref, c, want, tenant)
		}
	}
}

// registrationAuditOn lists the Register audit rows on tenant.
func registrationAuditOn(t *testing.T, h *registerHarness, tenant string) []repo.AuditRecord {
	t.Helper()
	all, err := repo.NewAuditRepo(h.queries).ByTenant(h.ctx, tenant)
	if err != nil {
		t.Fatalf("audit rows of %s: %v", tenant, err)
	}
	var out []repo.AuditRecord
	for _, r := range all {
		if r.Action == registrationAuditAction {
			out = append(out, r)
		}
	}
	return out
}

// registrationAuditCount counts the Register audit rows of agentID on tenant.
func registrationAuditCount(t *testing.T, h *registerHarness, tenant, agentID string) int {
	t.Helper()
	n := 0
	for _, r := range registrationAuditOn(t, h, tenant) {
		if r.Actor != nil && *r.Actor == agentID {
			n++
		}
	}
	return n
}

// requireOneIdentity checks that a has one identity: the agent row is the same
// whichever seat reads it.
func requireOneIdentity(t *testing.T, h *registerHarness, a *registerAgent) {
	t.Helper()
	agents := repo.NewAgentRepo(h.queries)
	onA, errA := agents.ByIDOnTenant(h.ctx, h.tenantID, a.id)
	onB, errB := agents.ByIDOnTenant(h.ctx, tenantBID, a.id)
	if errA != nil || errB != nil || onA.ID != onB.ID || string(onA.PublicKey) != string(onB.PublicKey) {
		t.Errorf("agent row on A %+v (%v) and on B %+v (%v), want one identity", onA.Agent, errA, onB.Agent, errB)
	}
}

func TestTenantRegistration_OneAgentRegistersSeparatelyOnTwoTenants(t *testing.T) {
	h, rec, _ := twoTenantRegister(t)
	a := newTenantAgent(t, h, "two-seat-agent.example")

	refA := registerAt(t, h, a, tenantAHost)
	// Registered on A only: B knows no account for the agent.
	requireNotFoundAt(t, h, a, tenantBHost)

	refB := registerAt(t, h, a, tenantBHost)
	if refA == "" || refB == "" || refA == refB {
		t.Fatalf("billing_refs = %q on A, %q on B; want two distinct references", refA, refB)
	}
	for host, want := range map[string]string{tenantAHost: refA, tenantBHost: refB} {
		ref, digest, active, err := statusAt(h, a, host)
		if err != nil || ref != want || digest != tenantDigest(host) || !active {
			t.Errorf(
				"status on %s = (%q, %q, %v, %v), want (%q, %q, true)",
				host,
				ref,
				digest,
				active,
				err,
				want,
				tenantDigest(host),
			)
		}
	}
	// Each seat's ledger account was created and credited under its own seat.
	requireLedgerCallsOn(t, rec, refA, h.tenantID, 1)
	requireLedgerCallsOn(t, rec, refB, tenantBID, 1)
	// Two system-of-record accounts, one per seat.
	for _, ref := range []string{refA, refB} {
		if _, err := h.sorAdapter.IsActive(h.ctx, ref); err != nil {
			t.Errorf("system of record has no account %s: %v", ref, err)
		}
	}
	requireOneIdentity(t, h, a)
	if n := len(registrationAuditOn(t, h, tenantBID)); n != 1 {
		t.Errorf("%d Register audit rows on B, want 1", n)
	}
}

func TestTenantRegistration_EachTenantEnforcesItsOwnTerms(t *testing.T) {
	h, rec, _ := twoTenantRegister(t)
	a := newTenantAgent(t, h, "terms-agent.example")
	registerAt(t, h, a, tenantAHost)

	// Seat A's digest is stale on seat B, although the agent holds an account on
	// A: nothing is written on B.
	expectStale(t, h, tenantClient(h, tenantBHost, a), tenantBHost, testutil.TermsDigest)
	requireNotFoundAt(t, h, a, tenantBHost)
	for _, e := range rec.accountEventLog() {
		if e.TenantID == tenantBID {
			t.Errorf("a refused registration on B reached the ledger: %+v", e)
		}
	}
	if _, err := h.sorAdapter.IsActive(h.ctx, "billing-ref-2"); !errors.Is(err, sor.ErrAccountNotFound) {
		t.Errorf("system of record after the refusal on B: %v, want no account for the next candidate", err)
	}

	// B's own digest records B's acceptance; A keeps its own.
	registerAt(t, h, a, tenantBHost)
	for _, host := range []string{tenantAHost, tenantBHost} {
		if _, digest, _, err := statusAt(h, a, host); err != nil || digest != tenantDigest(host) {
			t.Errorf("terms digest on %s = %q (%v), want %q", host, digest, err, tenantDigest(host))
		}
	}
}

func TestTenantRegistration_RepeatAndConcurrentRegistrations(t *testing.T) {
	h, rec, _ := twoTenantRegister(t)

	t.Run("a repeat on A with other data returns the stored account and writes nothing", func(t *testing.T) {
		a := newTenantAgent(t, h, "repeat-agent.example")
		ref := registerAt(t, h, a, tenantAHost)
		before := len(rec.accountEventLog())
		other := testutil.RegistrationStruct(t, map[string]any{"company_name": "Harmonia Records"})
		resp, err := tenantClient(h, tenantAHost, a).Register(h.ctx,
			connect.NewRequest(exchangetest.RegisterRequest(tenantAHost, other, tenantDigest(tenantAHost))))
		if err != nil || resp.Msg.GetBillingRef() != ref {
			t.Fatalf("repeat with other data = %v (%v), want billing_ref %q", resp, err, ref)
		}
		if after := len(rec.accountEventLog()); after != before {
			t.Errorf("a repeat made %d ledger calls, want none", after-before)
		}
		gotRef, digest, active, err := statusAt(h, a, tenantAHost)
		if err != nil || gotRef != ref || digest != tenantDigest(tenantAHost) || !active {
			t.Errorf("status after the repeat = (%q, %q, %v, %v), want (%q, %q, true)",
				gotRef, digest, active, err, ref, tenantDigest(tenantAHost))
		}
		if n := registrationAuditCount(t, h, h.tenantID, a.id); n != 1 {
			t.Errorf("%d Register audit rows for the agent on A after the repeat, want 1", n)
		}
		requireNotFoundAt(t, h, a, tenantBHost)
	})
	t.Run("first registrations on A and B at once make one account on each", func(t *testing.T) {
		a := newTenantAgent(t, h, "concurrent-agent.example")
		refs := map[string]string{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, host := range []string{tenantAHost, tenantBHost} {
			wg.Go(func() {
				ref := registerAt(t, h, a, host)
				mu.Lock()
				refs[host] = ref
				mu.Unlock()
			})
		}
		wg.Wait()
		if refs[tenantAHost] == refs[tenantBHost] {
			t.Fatalf("both seats answered %q, want two accounts", refs[tenantAHost])
		}
		requireLedgerCallsOn(t, rec, refs[tenantAHost], h.tenantID, 1)
		requireLedgerCallsOn(t, rec, refs[tenantBHost], tenantBID, 1)
	})
}

// A key rotation re-pins the identity and keeps the registration on each seat:
// registering again with the new key on A and on B returns each seat's own
// reference and writes nothing.
func TestTenantRegistration_KeyRotationKeepsEachTenantsRegistration(t *testing.T) {
	h, rec, _ := twoTenantRegister(t)
	a := newTenantAgent(t, h, "rotate-agent.example")
	refs := map[string]string{tenantAHost: registerAt(t, h, a, tenantAHost), tenantBHost: registerAt(t, h, a, tenantBHost)}

	rotated := rotateKey(t, h, a)
	before := len(rec.accountEventLog())

	for host, ref := range refs {
		if again := registerAt(t, h, rotated, host); again != ref {
			t.Errorf("billing_ref on %s after rotation = %q, want %q", host, again, ref)
		}
		if got, digest, _, err := statusAt(h, rotated, host); err != nil || got != ref || digest != tenantDigest(host) {
			t.Errorf(
				"status on %s after rotation = (%q, %q, %v), want (%q, %q)",
				host,
				got,
				digest,
				err,
				ref,
				tenantDigest(host),
			)
		}
	}
	if after := len(rec.accountEventLog()); after != before {
		t.Errorf("the rotation made %d ledger calls, want none", after-before)
	}
}

// The new key alone grants nothing on a seat the agent never registered on: B
// still knows no account for it, and no ledger call names B.
func TestTenantRegistration_KeyRotationGrantsNothingOnAnotherTenant(t *testing.T) {
	h, rec, _ := twoTenantRegister(t)
	a := newTenantAgent(t, h, "rotate-one-seat-agent.example")
	ref := registerAt(t, h, a, tenantAHost)

	rotated := rotateKey(t, h, a)
	if again := registerAt(t, h, rotated, tenantAHost); again != ref {
		t.Fatalf("billing_ref on A after rotation = %q, want %q", again, ref)
	}
	requireNotFoundAt(t, h, rotated, tenantBHost)
	requireNoLedgerCallsOn(t, rec, tenantBID)
}

// rotateKey gives a a new key, published at its directory, and returns the
// agent signing with it.
func rotateKey(t *testing.T, h *registerHarness, a *registerAgent) *registerAgent {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h.registerHost(a.id, newPushAgentOrigin(t, a.id, priv).server.URL)
	h.resolver.Put(rwktestutil.MustThumbprintPriv(priv), pub)
	return &registerAgent{id: a.id, pub: pub, priv: priv}
}

// An interrupted first registration on B, retried on B, ends with the account
// the system of record stored for (B, agent), ledger calls naming B with that
// reference on both attempts, one registration and one audit row. A first
// registration on A afterwards gets its own reference.
func TestTenantRegistration_InterruptedFirstRegistrationRetriesOnTheSameTenant(t *testing.T) {
	h, rec, fault := twoTenantRegister(t)
	a := newTenantAgent(t, h, "retry-agent.example")
	clientB := tenantClient(h, tenantBHost, a)

	fault.failures.Store(1)
	_, err := clientB.Register(
		h.ctx,
		connect.NewRequest(exchangetest.RegisterRequest(tenantBHost, nil, testutil.RevisedTermsDigest)),
	)
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("register on B with a failing credit = %v, want Internal", err)
	}
	requireNotFoundAt(t, h, a, tenantBHost)

	refB := registerAt(t, h, a, tenantBHost)
	requireLedgerCallsOn(t, rec, refB, tenantBID, 2)
	if n := len(registrationAuditOn(t, h, tenantBID)); n != 1 {
		t.Errorf("%d Register audit rows on B, want 1", n)
	}
	if refA := registerAt(t, h, a, tenantAHost); refA == refB {
		t.Errorf("A answered B's reference %q, want its own", refA)
	}
}
