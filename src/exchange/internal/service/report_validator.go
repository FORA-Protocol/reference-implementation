package service

import (
	"crypto/subtle"
	"time"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// timestampSkewFuture caps how far in the future a UsageReport.timestamp may
// drift before we treat it as broken-clock / clock-shift abuse. Matches the
// five minutes the inbound signature gate already tolerates for a signature's
// created time, so honest clock skew that passed signature verification will
// not be rejected by the report-timestamp check.
const timestampSkewFuture = 5 * time.Minute

// timestampSkewPast caps how far before the originating transaction the
// report's timestamp may sit. A few seconds of negative skew is tolerated;
// older claims mean the report's wall-clock either lies about consumption
// time or comes from an unrelated transaction reused by the caller.
const timestampSkewPast = 5 * time.Second

// ReportInput carries every input ValidateUsageReport consumes. Pure data; no DB access.
//
// It carries no exchange domain. Whether the report names THIS Exchange is
// decided before the handler runs, by the recipient interceptor mounted on the
// Connect surface, because that question has to be answered before any database
// lookup: the identifiers this struct is built from are themselves loaded from
// the obligation the report claims. A report that reaches here has already named
// us correctly.
type ReportInput struct {
	Obligation    repo.Obligation
	TransactionID string
	BillingID     string
	CreatedAt     time.Time
	Report        *forav1.UsageReport
	// Now is the service clock's instant. Its only remaining use is the
	// timestamp skew check — no check here compares it against the deadline.
	Now time.Time
}

// ValidateUsageReport runs the report checks in order: required fields,
// billing_id and timestamp. Whether the report names this Exchange is not among
// them — see ReportInput above for where that is decided and why it cannot be
// decided here. Returns (repo.ValidationOutcomeValidated, nil) on success and
// (outcome, *exchange.Error) on the first failing check.
//
// The consumed quantity is deliberately NOT among the checks. A usage report is
// a record of the quantity consumed, and the pinned protocol says the reported
// quantity is unrestricted: no check on it refuses a report (UsageReport). So no
// value is refused — above or below the estimate, against an offer that states
// no estimate, zero or negative. The charge was final at purchase, so nothing
// reads the number to move money, and a refusal would leave the obligation
// PENDING: the lockout the window rule below exists to avoid.
//
// The reporting window is deliberately NOT among the checks. Rejecting a report
// for arriving after its deadline left the obligation PENDING, and a PENDING
// obligation past its deadline is what the execute gate refuses on — so an agent
// that missed one window could neither report nor transact, with no way back.
// A report is now accepted whatever the time, which is what gives the gate a
// remedy the agent can actually apply. Lateness stays visible: received_at and
// deadline sit on the same row and are written from the same clock.
//
// The validator is a pure function (no struct receiver, no state, no allocations
// on the happy path) so the service can call it without wiring a dep and tests
// drive it without constructing a fixture.
func ValidateUsageReport(in ReportInput) (repo.ValidationOutcome, *exchange.Error) {
	if out, err := validateRequiredFields(in); err != nil {
		return out, err
	}
	if out, err := validateBillingID(in); err != nil {
		return out, err
	}
	if out, err := validateTimestamp(in); err != nil {
		return out, err
	}
	return repo.ValidationOutcomeValidated, nil
}

func validateRequiredFields(in ReportInput) (repo.ValidationOutcome, *exchange.Error) {
	for _, field := range in.Obligation.RequiredFields {
		if !reportHasField(in.Report, field) {
			return repo.ValidationOutcomeRejectedFields, exchange.Newf(
				exchange.KindInvalidRequest,
				"required field %q missing or empty", field,
			).WithField(field)
		}
	}
	return repo.ValidationOutcomeValidated, nil
}

func validateBillingID(in ReportInput) (repo.ValidationOutcome, *exchange.Error) {
	// The report's billing_id must equal the transaction's (FORA §3.2 #4). A
	// free-tier transaction reserved no funds and stored an empty billing_id
	// (ADR-009 D5), so a conformant report carries an empty billing_id too; a
	// non-empty value names a reservation handle absent from this Exchange's
	// transaction log and is rejected as a forged handle (threat model T25 — the
	// Exchange validates the reported billing_id exists before accepting).
	got := []byte(in.Report.GetBillingId())
	want := []byte(in.BillingID)
	// Constant-time compare (defence-in-depth). A length mismatch returns 0 from
	// subtle.ConstantTimeCompare without leaking the length via timing — a length
	// difference is itself a mismatch. Two empty values compare equal, so a
	// free-tier report that carries no billing_id validates.
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return repo.ValidationOutcomeRejectedBillingID, exchange.Newf(
			exchange.KindInvalidRequest,
			"billing_id mismatch",
		).WithField("billing_id")
	}
	return repo.ValidationOutcomeValidated, nil
}

func validateTimestamp(in ReportInput) (repo.ValidationOutcome, *exchange.Error) {
	ts := in.Report.GetTimestamp()
	if ts == nil {
		// Timestamp is optional in the proto — caller didn't claim one, so we
		// have nothing to check.
		return repo.ValidationOutcomeValidated, nil
	}
	reported := ts.AsTime()
	if !in.CreatedAt.IsZero() && reported.Before(in.CreatedAt.Add(-timestampSkewPast)) {
		return repo.ValidationOutcomeRejectedTimestamp, exchange.Newf(
			exchange.KindInvalidRequest,
			"report timestamp %s precedes transaction created_at %s",
			reported.UTC().Format(time.RFC3339Nano),
			in.CreatedAt.UTC().Format(time.RFC3339Nano),
		).WithField("timestamp")
	}
	if reported.After(in.Now.Add(timestampSkewFuture)) {
		return repo.ValidationOutcomeRejectedTimestamp, exchange.Newf(
			exchange.KindInvalidRequest,
			"report timestamp %s is more than %s in the future",
			reported.UTC().Format(time.RFC3339Nano), timestampSkewFuture,
		).WithField("timestamp")
	}
	return repo.ValidationOutcomeValidated, nil
}

// knownReportFields is the canonical set of usage-report field names the
// Exchange understands. It is the single source of truth shared by reportHasField
// (which rejects an unknown name fail-closed) and the admin SetReportingPolicy
// write-side check ValidateRequiredFieldNames (which rejects a policy naming an
// unknown field up front). Keep it in lockstep with reportHasField's switch —
// TestReportHasFieldCoversKnownFields fails if they drift.
var knownReportFields = map[string]struct{}{
	"billing_id":        {},
	"transaction_id":    {},
	"consumed_quantity": {},
	"function":          {},
	"exchange":          {},
	"timestamp":         {},
	"id":                {},
}

// ValidateRequiredFieldNames rejects a reporting policy that names a field the
// validator cannot enforce. Every required_fields token must be a member of the
// canonical known set; an unknown token would make reportHasField return false
// for every report, permanently failing validation for that tenant — an
// availability lever on a plane with no per-operator identity. Names are matched
// literally: the '*' the wire pattern permits is a character, not a glob.
func ValidateRequiredFieldNames(names []string) *exchange.Error {
	for _, name := range names {
		if _, ok := knownReportFields[name]; !ok {
			return exchange.Newf(
				exchange.KindInvalidRequest,
				"unknown required_fields token %q", name,
			)
		}
	}
	return nil
}

// reportHasField returns true when the named protocol field is present and
// non-empty in the report. A name outside knownReportFields returns FALSE
// (fail-closed) so a typo in tenants.reporting_policy.required_fields surfaces
// as a rejected report rather than a silently disabled check.
func reportHasField(report *forav1.UsageReport, field string) bool {
	if _, ok := knownReportFields[field]; !ok {
		return false
	}
	switch field {
	case "billing_id":
		return report.GetBillingId() != ""
	case "transaction_id":
		return report.GetTransactionId() != ""
	case "consumed_quantity":
		return report.GetUsage() != nil
	case "function":
		return len(report.GetUsage().GetFunction()) > 0
	case "exchange":
		return report.GetExchange() != ""
	case "timestamp":
		return report.GetTimestamp() != nil
	case "id":
		return report.GetIdempotencyKey() != ""
	default:
		return false
	}
}
