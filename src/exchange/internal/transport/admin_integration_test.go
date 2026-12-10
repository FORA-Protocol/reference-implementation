//go:build integration

package transport_test

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"testing"

	connect "connectrpc.com/connect"
	foraadminv1 "github.com/FORA-Protocol/protocol/gen/go/fora/admin/v1"
	"github.com/FORA-Protocol/protocol/gen/go/fora/admin/v1/foraadminv1connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	audiencetest "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraaudience/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// startAdminServer stands up the SEPARATE admin listener sharing h's pool/queries by
// calling the SAME transport.WrapAdminSurface the production cmd/server path uses, so
// the test exercises production's wiring (emit-unpopulated codec + the bidirectional
// protovalidate interceptor + NO request-signing, RequestID outermost → IP-allowlist)
// rather than a hand-rebuilt replica. The client is PLAIN (unsigned): the admin plane
// has no verified signer; the allowlist is the only gate. allowCIDRs configures the
// allowlist (e.g. "127.0.0.0/8" to admit the httptest loopback client, or a non-loopback
// range to drive the 403 path). Returns the client and the base URL (the latter for the
// raw-HTTP codec/403 tests).
func startAdminServer(t testing.TB, h *testHarness, allowCIDRs string) (foraadminv1connect.AdminServiceClient, string) {
	t.Helper()
	return startAdminServerWithLogger(t, h, allowCIDRs, testutil.DiscardLogger())
}

// startAdminServerWithLogger is startAdminServer with the surface's logger
// supplied by the caller, so a test can read what the plane logged. The logger
// reaches the handlers only through RequestIDMiddleware, which binds it onto the
// context — which is exactly the path a request-id correlation test has to
// exercise.
func startAdminServerWithLogger(
	t testing.TB, h *testHarness, allowCIDRs string, logger *slog.Logger,
) (foraadminv1connect.AdminServiceClient, string) {
	t.Helper()
	adminSvc := service.NewAdminServiceFromPool(h.pool, h.queries)
	evidenceSvc := service.NewEvidenceReadService(h.queries)
	audience := audiencetest.MustInterceptor(t, harnessExchangeDomain)
	// The logger is the caller's, not a discard: this helper exists so a
	// request-id correlation test can read what the surface recorded.
	wrapped, err := transport.WrapAdminSurface(logger, adminSvc, evidenceSvc, allowCIDRs, audience)
	if err != nil {
		t.Fatalf("build admin handler: %v", err)
	}
	srv := httptest.NewServer(wrapped)
	t.Cleanup(srv.Close)
	client := foraadminv1connect.NewAdminServiceClient(srv.Client(), srv.URL)
	return client, srv.URL
}

// mustSetFee drives SetTenantFeeRate for h's tenant and fails on error.
func mustSetFee(
	t *testing.T, h *testHarness, admin foraadminv1connect.AdminServiceClient, bps int32, notes *string,
) *connect.Response[foraadminv1.SetTenantFeeRateResponse] {
	t.Helper()
	resp, err := admin.SetTenantFeeRate(h.ctx, connect.NewRequest(&foraadminv1.SetTenantFeeRateRequest{
		Ver:  helpers.ProtocolVersion,
		Rate: &foraadminv1.TenantFeeRate{TenantId: h.tenantID, FeeRateBps: bps, Notes: notes},
	}))
	if err != nil {
		t.Fatalf("SetTenantFeeRate(bps=%d): %v", bps, err)
	}
	return resp
}

// mustSetPolicy drives SetReportingPolicy for h's tenant (stamping the tenant id
// onto the payload) and fails on error.
func mustSetPolicy(
	t *testing.T, h *testHarness, admin foraadminv1connect.AdminServiceClient, policy *foraadminv1.ReportingPolicy,
) *connect.Response[foraadminv1.SetReportingPolicyResponse] {
	t.Helper()
	policy.TenantId = h.tenantID
	resp, err := admin.SetReportingPolicy(h.ctx, connect.NewRequest(&foraadminv1.SetReportingPolicyRequest{
		Ver:    helpers.ProtocolVersion,
		Policy: policy,
	}))
	if err != nil {
		t.Fatalf("SetReportingPolicy: %v", err)
	}
	return resp
}

// TestAdmin_SetTenantFeeRate_AppliedAtRecord drives the fee through the admin RPC
// and asserts the settled split on the real TigerBeetle ledger. Order matters: the
// rate is set BEFORE ExecuteTransaction — it is resolved live from the tenant row
// at Authorize and frozen on the hold, then recovered at Record. The default owner
// has no per-owner override, so the tenant default applies.
func TestAdmin_SetTenantFeeRate_AppliedAtRecord(t *testing.T) {
	salt := sharedTB.Salt(t)
	h, _ := newTBHarness(t, salt, 0, harnessOptions{}) // start at 0; set via the admin RPC below
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")
	fundTBAgent(t, salt, h.ledgerSeat().LedgerNamespace, h.billingRef, "10.00")

	mustSetFee(t, h, admin, 1000, nil) // 10% via the admin plane

	executeTransactionFor(t, h, 20) // gross = 0.05 × 20 = 1.00
	// Split at 10%: agent −1.00 → 9.00; owner +0.90; platform +0.10.
	h.assertSplitBalances(t, salt, "9.00", "0.90", "0.10")
}

// TestAdmin_SetReportingPolicy_DeprecatedToleranceIsIgnored sets the deprecated
// quantity_tolerance to 0 through the admin RPC and shows it has no effect. The
// pinned protocol deprecates the field and says an Exchange must not refuse a
// usage report on it, so a report one unit above the estimate is accepted.
func TestAdmin_SetReportingPolicy_DeprecatedToleranceIsIgnored(t *testing.T) {
	h := newTestHarness(t)
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")

	tol := 0.0
	mustSetPolicy(t, h, admin, &foraadminv1.ReportingPolicy{QuantityTolerance: &tol})

	txID, billingID := executeTransactionFor(t, h, 100)
	_, err := h.exchangeClient.ReportUsage(
		h.ctx,
		connect.NewRequest(newUsageReport("r-tol0", txID, billingID, &forav1.Usage{ConsumedQuantity: 101})),
	)
	if err != nil {
		t.Fatalf("a report one unit above the estimate was refused under the ignored tolerance: %v", err)
	}
	assertObligationState(t, h, txID, "RECEIVED", "VALIDATED")
}

// TestAdmin_SetReportingPolicy_RequiredFields_Enforced drives a required_fields
// policy through the admin RPC and confirms a report missing that field is
// rejected at ReportUsage. Set BEFORE ExecuteTransaction (snapshot-at-Execute).
func TestAdmin_SetReportingPolicy_RequiredFields_Enforced(t *testing.T) {
	h := newTestHarness(t)
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")

	mustSetPolicy(t, h, admin, &foraadminv1.ReportingPolicy{RequiredFields: []string{"billing_id"}})

	txID, _ := executeTransactionFor(t, h, 100)
	_, err := h.exchangeClient.ReportUsage(
		h.ctx,
		connect.NewRequest(newUsageReport("r-req", txID, "", &forav1.Usage{ConsumedQuantity: 100})),
	)
	assertConnectError(t, err, connect.CodeInvalidArgument, "billing_id")
	assertReportRejectionField(t, err, "billing_id")
	assertObligationState(t, h, txID, "PENDING", "REJECTED_FIELDS")
}

// reportingPolicyJSON mirrors the reporting_policy JSONB shape — shared by the
// persisted-tenant read-back and the audit-detail read-back (both carry the same
// three policy fields).
type reportingPolicyJSON struct {
	RequiredFields    []string `json:"required_fields"`
	QuantityTolerance *float64 `json:"quantity_tolerance"`
	WindowSeconds     *int32   `json:"window_seconds"`
}

// TestAdmin_SetReportingPolicy_PersistsAndAudits asserts the echo, the persisted
// reporting_policy JSONB, and the audit row (action + detail) for a successful
// policy change — the SetReportingPolicy positive that pins the audit-detail
// reconstruction record. Read-backs use the production repository interface
// (tier-2 Testing-Doctrine §9 fallback — no public read RPC yet).
func TestAdmin_SetReportingPolicy_PersistsAndAudits(t *testing.T) {
	h := newTestHarness(t)
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")

	tol := 0.1
	var win int32 = 3600
	resp := mustSetPolicy(t, h, admin, &foraadminv1.ReportingPolicy{
		RequiredFields:    []string{"billing_id", "timestamp"},
		QuantityTolerance: &tol,
		WindowSeconds:     &win,
	})

	// Echo mirrors the persisted payload.
	if resp.Msg.GetVer() != "1.0" {
		t.Errorf("ver = %q, want 1.0", resp.Msg.GetVer())
	}
	if got := resp.Msg.GetPolicy().GetWindowSeconds(); got != win {
		t.Errorf("echoed window_seconds = %d, want %d", got, win)
	}
	// The deprecated quantity_tolerance is accepted and ignored, so the echo
	// leaves it unset. Read by field name rather than through the deprecated
	// accessor.
	echoed := resp.Msg.GetPolicy().ProtoReflect()
	if fd := echoed.Descriptor().Fields().ByName("quantity_tolerance"); fd == nil || echoed.Has(fd) {
		t.Errorf("the echo carries quantity_tolerance (descriptor field %v)", fd)
	}

	// Persisted reporting_policy JSONB (tier-2 repo fallback — no public read RPC).
	// The deprecated quantity_tolerance is accepted and ignored, so it is neither
	// persisted nor audited.
	tenant := readTenant(t, h)
	var policy reportingPolicyJSON
	if err := json.Unmarshal(tenant.ReportingPolicy, &policy); err != nil {
		t.Fatalf("unmarshal reporting_policy %s: %v", tenant.ReportingPolicy, err)
	}
	if len(policy.RequiredFields) != 2 || policy.RequiredFields[0] != "billing_id" {
		t.Errorf("persisted required_fields = %v, want [billing_id timestamp]", policy.RequiredFields)
	}
	if policy.QuantityTolerance != nil {
		t.Errorf("persisted quantity_tolerance = %v, want none", *policy.QuantityTolerance)
	}
	if policy.WindowSeconds == nil || *policy.WindowSeconds != win {
		t.Errorf("persisted window_seconds = %v, want %d", policy.WindowSeconds, win)
	}

	assertPolicyAuditRow(t, h, win)
}

// assertPolicyAuditRow checks the audit row a successful SetReportingPolicy
// writes: action, attribution, and the applied-values detail. On a plane with
// no per-operator identity source_addr is the only attribution signal, so the
// caller attribution is asserted too (parity with the fee-rate twin).
func assertPolicyAuditRow(t *testing.T, h *testHarness, win int32) {
	t.Helper()
	r := readSingleAuditRow(t, h, h.tenantID)
	if r.Action != "SetReportingPolicy" {
		t.Errorf("audit action = %q, want SetReportingPolicy", r.Action)
	}
	assertAuditAttribution(t, h, r)
	var detail reportingPolicyJSON
	if err := json.Unmarshal(r.Detail, &detail); err != nil {
		t.Fatalf("unmarshal audit detail %s: %v", r.Detail, err)
	}
	if len(detail.RequiredFields) != 2 {
		t.Errorf("detail required_fields = %v, want 2 entries", detail.RequiredFields)
	}
	if detail.QuantityTolerance != nil {
		t.Errorf("detail quantity_tolerance = %v, want none", *detail.QuantityTolerance)
	}
	if detail.WindowSeconds == nil || *detail.WindowSeconds != win {
		t.Errorf("detail window_seconds = %v, want %d", detail.WindowSeconds, win)
	}
}

// TestAdmin_SetTenantFeeRate_PersistsAndAudits asserts the echo, the persisted
// tenant row, and the audit row for a successful fee change. The read-backs use the
// production repository interface — the documented Testing-Doctrine §9 tier-2
// fallback, because no public tenant-config or audit read RPC exists yet.
func TestAdmin_SetTenantFeeRate_PersistsAndAudits(t *testing.T) {
	h := newTestHarness(t)
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")

	notes := "q3 promo rate"
	resp := mustSetFee(t, h, admin, 250, &notes)

	// Echo mirrors the persisted payload.
	if resp.Msg.GetVer() != "1.0" {
		t.Errorf("ver = %q, want 1.0", resp.Msg.GetVer())
	}
	if got := resp.Msg.GetRate().GetFeeRateBps(); got != 250 {
		t.Errorf("echoed fee_rate_bps = %d, want 250", got)
	}
	if got := resp.Msg.GetRate().GetNotes(); got != notes {
		t.Errorf("echoed notes = %q, want %q", got, notes)
	}

	// Persisted tenant row (tier-2 repo fallback — no public read RPC).
	tenant := readTenant(t, h)
	if tenant.FeeRateBps != 250 {
		t.Errorf("persisted fee_rate_bps = %d, want 250", tenant.FeeRateBps)
	}
	if tenant.FeeRateNotes == nil || *tenant.FeeRateNotes != notes {
		t.Errorf("persisted notes = %v, want %q", tenant.FeeRateNotes, notes)
	}

	// Audit row (tier-2 repo fallback — no public read RPC).
	r := readSingleAuditRow(t, h, h.tenantID)
	if r.Action != "SetTenantFeeRate" {
		t.Errorf("audit action = %q, want SetTenantFeeRate", r.Action)
	}
	assertAuditAttribution(t, h, r)
	// The audit detail JSONB is the sole reconstruction record on this plane — assert
	// the applied values were captured, not merely the action.
	var detail struct {
		TenantID   string  `json:"tenant_id"`
		FeeRateBps int     `json:"fee_rate_bps"`
		Notes      *string `json:"notes"`
	}
	if err := json.Unmarshal(r.Detail, &detail); err != nil {
		t.Fatalf("unmarshal audit detail %s: %v", r.Detail, err)
	}
	if detail.TenantID != h.tenantID {
		t.Errorf("detail tenant_id = %q, want %q", detail.TenantID, h.tenantID)
	}
	if detail.FeeRateBps != 250 {
		t.Errorf("detail fee_rate_bps = %d, want 250", detail.FeeRateBps)
	}
	if detail.Notes == nil || *detail.Notes != notes {
		t.Errorf("detail notes = %v, want %q", detail.Notes, notes)
	}
}

// TestAdmin_SetTenantFeeRate_OmittedNotesClears proves full-replace semantics for
// the note: a second call without a note clears the column to NULL and echoes it
// as absent.
func TestAdmin_SetTenantFeeRate_OmittedNotesClears(t *testing.T) {
	h := newTestHarness(t)
	admin, _ := startAdminServer(t, h, "127.0.0.0/8")

	notes := "temporary"
	mustSetFee(t, h, admin, 250, &notes)

	resp := mustSetFee(t, h, admin, 300, nil) // full replace, no note
	if resp.Msg.GetRate().Notes != nil {
		t.Errorf("echoed notes = %v, want absent after clear", resp.Msg.GetRate().Notes)
	}

	tenant := readTenant(t, h)
	if tenant.FeeRateNotes != nil {
		t.Errorf("persisted notes = %q, want nil (cleared)", *tenant.FeeRateNotes)
	}
	if tenant.FeeRateBps != 300 {
		t.Errorf("persisted fee_rate_bps = %d, want 300", tenant.FeeRateBps)
	}
}
