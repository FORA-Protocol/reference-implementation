// Domain enums for obligation rows. The repo layer is the single owner of the
// sqlc-generated PG enum types (ForaValidationOutcome, ForaObligationState);
// services consume these typed string aliases and translate at the repo
// boundary. Enforces transport→service→repository layering: a service-public
// function MUST NOT surface sqlc types.

package repo

import "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"

// ValidationOutcome is the domain view of the fora_validation_outcome PG enum.
type ValidationOutcome string

// ValidationOutcome values. Literals match the PG enum strings 1:1 so the
// domain → sqlc translation is a plain conversion.
const (
	ValidationOutcomeValidated         ValidationOutcome = "VALIDATED"
	ValidationOutcomeRejectedFields    ValidationOutcome = "REJECTED_FIELDS"
	ValidationOutcomeRejectedBillingID ValidationOutcome = "REJECTED_BILLING_ID"
	ValidationOutcomeRejectedTimestamp ValidationOutcome = "REJECTED_TIMESTAMP"
	// ValidationOutcomeRejectedTolerance is no longer produced. A report is now
	// accepted whatever quantity it states: the pinned protocol says the
	// reported quantity is unrestricted, so no difference from the estimate, and
	// no zero or negative value, is a reason to refuse one. The constant stays
	// because the PG enum still carries the value and historical rows still hold
	// it.
	ValidationOutcomeRejectedTolerance ValidationOutcome = "REJECTED_TOLERANCE"
	// ValidationOutcomeRejectedWindow is no longer produced. A report is now
	// accepted whatever the time: rejecting a late report left the obligation
	// PENDING, and a PENDING obligation past its deadline is what the execute
	// gate refuses on, so an agent that missed one window could neither report
	// nor transact. Lateness is no longer marked explicitly — it stays derivable
	// from received_at against deadline on the same row, both written from the
	// service clock. The constant stays because the PG enum still carries the
	// value and historical rows still hold it.
	ValidationOutcomeRejectedWindow ValidationOutcome = "REJECTED_WINDOW"
	// ValidationOutcomeRejectedExchange is no longer produced. A report naming a
	// different Exchange is now refused by the recipient interceptor on the
	// Connect surface, before the handler runs and therefore before any
	// obligation is loaded — that ordering is required, because the obligation is
	// looked up by an identifier only this Exchange can interpret. The constant
	// stays because the PG enum still carries the value and historical rows still
	// hold it; a report rejected this way leaves no obligation-level row.
	ValidationOutcomeRejectedExchange ValidationOutcome = "REJECTED_EXCHANGE"
)

// ObligationState is the domain view of the fora_obligation_state PG enum.
type ObligationState string

// ObligationState values. Literals match the PG enum strings 1:1. The
// Exchange writes only PENDING and RECEIVED; the other three are declared
// because the PG enum carries them, so a reader can name every value a row can
// hold.
const (
	ObligationStatePending    ObligationState = "PENDING"
	ObligationStateReceived   ObligationState = "RECEIVED"
	ObligationStateAccepted   ObligationState = "ACCEPTED"
	ObligationStateChallenged ObligationState = "CHALLENGED"
	ObligationStateExpired    ObligationState = "EXPIRED"
)

// ObligationStates lists every state the fora_obligation_state enum holds, in
// the enum's order. It is read from the list sqlc generates from the schema,
// so a state added by a migration is listed without an edit here.
func ObligationStates() []ObligationState {
	all := sqlc.AllForaObligationStateValues()
	out := make([]ObligationState, 0, len(all))
	for _, s := range all {
		out = append(out, ObligationState(s))
	}
	return out
}

// sqlcValidationOutcome translates a domain enum value to the sqlc-generated
// PG enum. The repo passes the result straight to sqlc query params.
func sqlcValidationOutcome(o ValidationOutcome) sqlc.ForaValidationOutcome {
	return sqlc.ForaValidationOutcome(o)
}

// domainValidationOutcome translates a sqlc-generated enum value back to the
// domain enum. Used when reading sqlc row values into Obligation.
func domainValidationOutcome(o sqlc.ForaValidationOutcome) ValidationOutcome {
	return ValidationOutcome(o)
}

// sqlcObligationState translates a domain state value to the sqlc enum.
func sqlcObligationState(s ObligationState) sqlc.ForaObligationState {
	return sqlc.ForaObligationState(s)
}

// domainObligationState translates a sqlc state value to the domain enum.
func domainObligationState(s sqlc.ForaObligationState) ObligationState {
	return ObligationState(s)
}
