//go:build integration

package transport_test

import (
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// The assertions every catalog push refusal test shares: which tier refused
// the push, the reject line the server logs for each refused entry, and the
// text a refused entry takes in the InvalidArgument message.

// assertCatalogRejectLogged fails unless the server recorded the entry at path
// as refused, under the machine-readable reason it expects, and returns that
// record.
//
// It is the uniform half of a catalog refusal's audit trail: every refused
// entry gets one of these lines whatever gate refused it, so a reason that
// never had a line of its own is covered here rather than needing a bespoke
// assertion per gate. The record is selected by URI, because the harness's log
// sink accumulates one line per refused entry of every push a test makes.
func assertCatalogRejectLogged(t *testing.T, h *pushHarness, path, wantReason string) map[string]any {
	t.Helper()
	return assertCatalogRejectLoggedForURI(t, h.logs, "https://"+h.publisherDom+path, wantReason)
}

// assertCatalogRejectLoggedForURI is assertCatalogRejectLogged for an entry that
// was pushed for some other site than the harness's default one, or through a
// harness other than pushHarness, where the caller already holds the whole URI
// and the server's captured log.
func assertCatalogRejectLoggedForURI(t *testing.T, logs *safeBuffer, uri, wantReason string) map[string]any {
	t.Helper()
	line := findLogRecord(t, logs.String(), "exchange.catalog_push.reject",
		func(rec map[string]any) bool { return rec["uri"] == uri })
	if got, _ := line["reason"].(string); got != wantReason {
		t.Errorf("catalog reject line reason = %q, want %q (line: %v)", got, wantReason, line)
	}
	if got, _ := line["level"].(string); got != "WARN" {
		t.Errorf("catalog reject line level = %q, want WARN (line: %v)", got, line)
	}
	if got, _ := line["request_id"].(string); got == "" {
		t.Errorf("catalog reject line carries no request_id (line: %v)", line)
	}
	return line
}

// assertRejectDetail checks the detail on a reject record that
// assertCatalogRejectLoggedForURI returned. An empty want means the refusal
// carries no detail, so the record must have no detail key at all.
func assertRejectDetail(t *testing.T, rec map[string]any, want string) {
	t.Helper()
	got, present := rec["detail"]
	if want == "" {
		if present {
			t.Errorf("catalog reject line carries detail %v, want none (line: %v)", got, rec)
		}
		return
	}
	if got != want {
		t.Errorf("catalog reject line detail = %v, want %q (line: %v)", got, want, rec)
	}
}

// rejectionText is how one refused entry reads in the InvalidArgument message:
// "uri (reason)", or "uri (reason: detail)" when the refusal carries a detail.
// It states the shape once for every test that checks a refusal's text.
func rejectionText(uri, reason, detail string) string {
	if detail == "" {
		return uri + " (" + reason + ")"
	}
	return uri + " (" + reason + ": " + detail + ")"
}

// assertWireViolation fails unless err carries the buf.validate.Violations
// detail the validate interceptor attaches, with a violation on fieldPath under
// ruleID. It is what tells a wire-tier refusal apart from every later gate: all
// of them answer InvalidArgument, and only the interceptor attaches this detail,
// so a test that read the code alone would keep passing while a cap quietly
// moved from the wire to a gate further in.
func assertWireViolation(t *testing.T, err error, fieldPath, ruleID string) {
	t.Helper()
	violations := testutil.ValidationViolations(t, err)
	for _, v := range violations {
		if testutil.ViolationFieldPath(v) == fieldPath && v.GetRuleId() == ruleID {
			return
		}
	}
	t.Fatalf("no wire violation on %s under %s; %d violation(s) attached (err=%v)",
		fieldPath, ruleID, len(violations), err)
}

// assertNoWireViolation is the other half of assertWireViolation: it fails if
// err carries any Violations detail, because the refusal under test belongs to
// a gate past the wire tier. why says which refusal that is.
func assertNoWireViolation(t *testing.T, err error, why string) {
	t.Helper()
	if violations := testutil.ValidationViolations(t, err); len(violations) != 0 {
		t.Fatalf("%s, yet the wire tier attached %d violation(s) (err=%v)", why, len(violations), err)
	}
}

// assertNoIngestReason checks that a refusal did not come from the ingest tier:
// the Exchange stops at the first tier that fails, so a wire-tier refusal never
// carries the ingest tier's reason.
func assertNoIngestReason(t *testing.T, err error) {
	t.Helper()
	if strings.Contains(err.Error(), service.RejectionReasonInvalidTerms) {
		t.Fatalf("a wire-tier refusal carries the ingest-tier reason %q, so the ingest tier ran: %v",
			service.RejectionReasonInvalidTerms, err)
	}
}
