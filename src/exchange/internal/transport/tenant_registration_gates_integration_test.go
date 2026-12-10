//go:build integration

package transport_test

import (
	"errors"
	"strings"
	"testing"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
)

// The gates and the account state of one seat do not depend on the agent's
// registration on another seat. Each leg goes in through Register on the seat's
// hostname and is read back through GetAccountStatus on the same hostname. The
// ledger calls are read from the recording decorator, the system-of-record
// account through its port, and the seat state is changed through the
// production provisioning repository, as the sibling two-seat and lifecycle
// tests do, because no public surface reads or changes them.

// requireNoLedgerCallsOn checks that no EnsureAgentAccount or Credit call named
// tenant.
func requireNoLedgerCallsOn(t *testing.T, rec *recordingAdapter, tenant string) {
	t.Helper()
	for _, e := range rec.accountEventLog() {
		if e.TenantID == tenant {
			t.Errorf("a refused registration on %s reached the ledger: %+v", tenant, e)
		}
	}
}

// requireNoSoRAccount checks that the system of record holds no account ref.
func requireNoSoRAccount(t *testing.T, h *registerHarness, ref string) {
	t.Helper()
	if _, err := h.sorAdapter.IsActive(h.ctx, ref); !errors.Is(err, sor.ErrAccountNotFound) {
		t.Errorf("system of record account %s: %v, want none", ref, err)
	}
}

func TestTenantRegistration_EachTenantEnforcesTheRegistrationSchema(t *testing.T) {
	h, rec, _ := twoTenantRegisterWith(t, func(d *exchangeServerDeps) { d.regSchema = mustSchema(t) })
	a := newTenantAgent(t, h, "schema-agent.example")
	conforming := testutil.RegistrationStruct(t, conformingRegistration())
	if _, err := tenantClient(h, tenantAHost, a).Register(h.ctx, connect.NewRequest(
		exchangetest.RegisterRequest(tenantAHost, conforming, tenantDigest(tenantAHost)))); err != nil {
		t.Fatalf("register on A with a conforming payload: %v", err)
	}

	// A registration on A does not excuse the payload on B.
	clientB := tenantClient(h, tenantBHost, a)
	_, err := clientB.Register(h.ctx, connect.NewRequest(exchangetest.RegisterRequest(
		tenantBHost, testutil.RegistrationStruct(t, nonConformingRegistration()), tenantDigest(tenantBHost))))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("register on B with a non-conforming payload = %v, want InvalidArgument", err)
	}
	requireNotFoundAt(t, h, a, tenantBHost)
	requireNoLedgerCallsOn(t, rec, tenantBID)
	requireNoSoRAccount(t, h, "billing-ref-2")

	if _, err := clientB.Register(h.ctx, connect.NewRequest(
		exchangetest.RegisterRequest(tenantBHost, conforming, tenantDigest(tenantBHost)))); err != nil {
		t.Fatalf("register on B with a conforming payload: %v", err)
	}
}

func TestTenantRegistration_AnInactiveAccountOnOneTenantLeavesTheOther(t *testing.T) {
	h, _, _ := twoTenantRegister(t)
	a := newTenantAgent(t, h, "inactive-agent.example")
	refA := registerAt(t, h, a, tenantAHost)
	refB := registerAt(t, h, a, tenantBHost)
	if err := h.sorAdapter.SetActive(h.ctx, refB, false); err != nil {
		t.Fatalf("switch B's account off: %v", err)
	}

	// B answers inactive with its own reference, digest and balance.
	resp, err := tenantClient(h, tenantBHost, a).GetAccountStatus(h.ctx,
		connect.NewRequest(exchangetest.AccountStatusRequest(tenantBHost)))
	if err != nil {
		t.Fatalf("status on B: %v", err)
	}
	st := resp.Msg
	if st.GetActive() || st.GetBillingRef() != refB || st.GetTermsDigest() != tenantDigest(tenantBHost) ||
		len(st.GetBalances()) != 1 || !sameAmount(st.GetBalances()[0].GetAmount(), ownCredit) {
		t.Errorf("status on B = %v, want inactive with ref %q, digest %q and a balance of %s",
			st, refB, tenantDigest(tenantBHost), ownCredit)
	}
	// A is untouched.
	if ref, digest, active, err := statusAt(h, a, tenantAHost); err != nil || ref != refA ||
		digest != tenantDigest(tenantAHost) || !active {
		t.Errorf(
			"status on A = (%q, %q, %v, %v), want (%q, %q, true)",
			ref,
			digest,
			active,
			err,
			refA,
			tenantDigest(tenantAHost),
		)
	}
}

func TestTenantRegistration_APendingOrSuspendedTenantRefusesAFirstRegistration(t *testing.T) {
	cases := []struct {
		status repo.TenantStatus
		kind   string
	}{
		{repo.TenantStatusPending, kindTenantNotActive},
		{repo.TenantStatusSuspended, kindTenantSuspended},
	}
	for _, c := range cases {
		t.Run(string(c.status), func(t *testing.T) {
			h, rec, _ := twoTenantRegister(t)
			a := newTenantAgent(t, h, "lifecycle-agent.example")
			setTenantStatusOf(t, h.pool, tenantBID, c.status)
			if err := h.deps.tenants.Load(h.ctx); err != nil {
				t.Fatalf("reread seats: %v", err)
			}

			_, err := tenantClient(h, tenantBHost, a).Register(h.ctx, connect.NewRequest(
				exchangetest.RegisterRequest(tenantBHost, nil, tenantDigest(tenantBHost))))
			if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), c.kind) {
				t.Fatalf("register on a %s B = %v, want failed_precondition %s", c.status, err, c.kind)
			}
			requireNoLedgerCallsOn(t, rec, tenantBID)
			requireNoSoRAccount(t, h, "billing-ref-1")
			if n := registrationAuditCount(t, h, tenantBID, a.id); n != 0 {
				t.Errorf("%d Register audit rows on B after the refusal, want 0", n)
			}

			// A still registers the agent.
			refA := registerAt(t, h, a, tenantAHost)
			requireLedgerCallsOn(t, rec, refA, h.tenantID, 1)

			// Once B is active again it holds no registration from the refusal.
			setTenantStatusOf(t, h.pool, tenantBID, repo.TenantStatusActive)
			if err := h.deps.tenants.Load(h.ctx); err != nil {
				t.Fatalf("reread seats: %v", err)
			}
			requireNotFoundAt(t, h, a, tenantBHost)
		})
	}
}
