// Package exchange holds cross-cutting domain types for the Exchange service.
// The canonical error type lives here so service and transport layers share
// the same vocabulary without importing each other.
package exchange

import (
	"errors"
	"fmt"

	connect "connectrpc.com/connect"
)

// Kind enumerates the failure modes the Exchange classifies. Each Kind maps
// to a connect.Code at the transport boundary (see ConnectCode).
type Kind int

// Kind values. Each maps to a connect.Code at the handler boundary.
const (
	KindUnspecified Kind = iota
	KindInvalidRequest
	KindNotFound
	KindSignatureInvalid
	KindBillingDenied
	KindIdempotent // already-processed idempotency replay
	KindInternal
	// KindUnauthenticated is for caller-attributable authentication failures
	// (no verified transport signature, an unknown caller).
	KindUnauthenticated
	// KindFailedPrecondition signals state-level invariants (e.g. a
	// post-verification identity-mismatch check on ReportUsage).
	KindFailedPrecondition
	// KindPermissionDenied signals that a caller authenticated but the
	// Exchange policy layer refused the operation. Maps to
	// connect.CodePermissionDenied.
	KindPermissionDenied
	// KindUnimplemented signals an operation the adapter or handler does not
	// implement — e.g. a billing adapter with no reverse-transfer primitive
	// returning ErrRefundUnsupported. Maps to connect.CodeUnimplemented.
	KindUnimplemented
	// Entitlement refusal taxonomy. The six kinds below keep their wire
	// mappings (the protocol still defines the six DenialReason values) but the
	// Exchange no longer emits any of them: every failure of the holder-bound
	// JWT delegation chain a subscription-gated term is bought under is
	// KindDelegationInvalid, and the specific failure is journaled, not
	// returned. They map to CodeUnauthenticated at the Connect layer.
	//
	// KindEntitlementMissing — no delegation token was presented for a
	// subscription-gated term.
	KindEntitlementMissing
	// KindEntitlementMalformed — the delegation token did not parse as the
	// profile's compact JWS.
	KindEntitlementMalformed
	// KindEntitlementExpired — the chain's earliest exp has passed.
	KindEntitlementExpired
	// KindEntitlementWrongBuyer — the chain's holder binding (cnf.jkt) is not the
	// key the request proved.
	KindEntitlementWrongBuyer
	// KindSubscriptionLapsed — the subscription record itself has ended on the
	// resource owner's side, independent of the token's exp. Reserved; ending a
	// record today leaves its keys trusted.
	KindSubscriptionLapsed
	// KindEntitlementNotGranted — the chain verifies but its scopes do not cover
	// the term.
	KindEntitlementNotGranted
	// KindOfferExpired signals that a presented offer's signature verified but
	// its signed expires_at is in the past (or absent — fail-closed). Distinct
	// from KindSignatureInvalid so the wire surfaces DENIAL_REASON_OFFER_EXPIRED
	// rather than mislabeling a stale-but-authentic offer as a signature failure.
	// Maps to connect.CodeUnauthenticated (the offer is no longer a valid bearer
	// credential), like the signature-invalid family.
	KindOfferExpired
	// KindUnavailable signals a transient upstream dependency failure (e.g.
	// the host serving the caller's Web Bot Auth key directory is unreachable
	// during ADR-009 D2 lazy registration). Distinct from KindInternal so the
	// caller learns the request is retryable rather than a server fault.
	KindUnavailable
	// KindAccountNotRegistered signals that a paid transaction came from an agent
	// with no billing_ref — it never registered, so it has no account to charge
	// (ADR-021 D5). A per-item business denial: it maps to the wire reason
	// DENIAL_REASON_ACCOUNT_NOT_REGISTERED, not a server fault. The remedy the
	// agent is being told to apply is to call Register.
	KindAccountNotRegistered
	// KindAccountInactive signals that a paid transaction came from a registered
	// agent whose account the operator switched off in the system of record (or
	// whose account the SoR does not know at all). It maps to a wire reason of
	// its own, DENIAL_REASON_ACCOUNT_INACTIVE: the account exists, so registering
	// again is the wrong move — the agent waits for the operator to activate it.
	// That is why the two kinds stay apart in logs and messages as well.
	KindAccountInactive
	// KindRegistrationDataInvalid signals that a registration payload did not
	// conform to the JSON Schema the Exchange publishes in its manifest. An
	// Exchange that publishes a schema has committed to refusing a payload that
	// does not match it, so this is a caller fault the agent can act on: the
	// per-field list travels with it as a typed detail, built in the service
	// layer (this package stays protobuf-free).
	KindRegistrationDataInvalid
	// KindTermsDigestStale signals that a registration named a different digest
	// of the licensing terms than the one the Exchange currently publishes, or
	// named none while a digest is published. Both cases have the same remedy —
	// re-fetch the terms, hash them again, and register with the new digest — so
	// they share one kind. It is a precondition on the CALLER's copy of the
	// terms, not a malformed request, which is why it is distinct from
	// KindInvalidRequest.
	KindTermsDigestStale
	// KindContentUnavailable signals that an offer verified but the resource it
	// binds to is no longer in the catalog: the signed canonical_url matches no
	// entry. It is a per-item business denial carrying
	// DENIAL_REASON_CONTENT_UNAVAILABLE, not a request fault, because the agent
	// holds an authentic offer and the publisher withdrew the content behind it.
	// Distinct from KindNotFound, which the Exchange also returns for a missing
	// agent, tenant, evidence row, obligation, or system-of-record account —
	// none of which is a transaction denial. It maps to connect.CodeNotFound for
	// any path where it escapes as a transport error, matching what a catalog
	// miss returned before it became a denial.
	KindContentUnavailable
	// KindReportingOverdue signals that the calling agent is far enough behind on
	// usage reports for this tenant that the Exchange refuses its next
	// transaction. A per-item business denial like the two account kinds above:
	// it maps to the wire reason DENIAL_REASON_REPORTING_OVERDUE, so a batch
	// denies the affected items and returns the rest rather than aborting.
	//
	// Distinct from KindFailedPrecondition, which the gate used to return. That
	// kind carries no wire reason, so DenialReasonForKind reported ok=false and
	// one overdue obligation killed every item in a multi-item request. The
	// remedy the agent is being told to apply is to file the missing reports;
	// they are accepted however late they are.
	KindReportingOverdue
	// KindRelayNotAccepted signals that the tenant selling an item does not
	// accept purchases relayed by a Broker. It maps to the wire reason
	// DENIAL_REASON_RELAY_NOT_ACCEPTED, whose remedy is to buy the offer
	// directly at this Exchange. It is decided per item and always answered in
	// the body, because the protocol never lets it refuse a whole request: the
	// item pipeline is the only place that raises it. Its PERMISSION_DENIED
	// mapping in ConnectCode keeps that mapping complete and never reaches the
	// wire.
	KindRelayNotAccepted
	// KindDelegationInvalid signals that a subscription-gated item was bought
	// without a delegation chain that verifies for it: no token, a malformed or
	// oversized token, an untrusted root key, a broken chain, an expired or not
	// yet valid token, a holder binding that is not the key the acceptance
	// proved, verified scopes that do not cover the term, or a restriction this
	// Exchange does not meter. Every one of those is the same per-item denial on
	// the wire, DENIAL_REASON_DELEGATION_INVALID; the failure name is journaled,
	// never returned, so the response does not say which check refused. Other
	// items in the batch proceed.
	KindDelegationInvalid
	// KindTenantNotActive signals that the selected tenant is still pending:
	// its setup has not finished, so it takes no new business yet. Its
	// manifest and key directory are served.
	KindTenantNotActive
	// KindTenantSuspended signals that the operator suspended the selected
	// tenant: it takes no new business, and old business (the retry of a
	// completed purchase, paid URL delivery, usage reports, refunds, history
	// reads) still proceeds.
	KindTenantSuspended
)

// Error is the canonical domain error. Handlers receive it from the service
// layer and convert it to a connect.Error at the boundary.
type Error struct {
	Kind    Kind
	Message string
	Err     error
	// Metadata carries structured, machine-readable context (e.g. the offending
	// field name) that the transport boundary stamps onto ErrorDetail.metadata
	// (ADR-019). It exists so callers stop baking such context into the
	// non-authoritative Message string. Optional; nil when there is none.
	Metadata map[string]string
}

// Error implements error.
func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Kind, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Kind, e.Message)
}

// Unwrap exposes the underlying cause for errors.Is/As.
func (e *Error) Unwrap() error { return e.Err }

// kindStrings maps each Kind to its lowercase log token. Map dispatch
// keeps Kind.String under the cyclomatic-complexity cap as new families are added.
var kindStrings = map[Kind]string{
	KindInvalidRequest:        "invalid_request",
	KindNotFound:              "not_found",
	KindSignatureInvalid:      "signature_invalid",
	KindBillingDenied:         "billing_denied",
	KindIdempotent:            "idempotent",
	KindInternal:              "internal",
	KindUnauthenticated:       "unauthenticated",
	KindFailedPrecondition:    "failed_precondition",
	KindPermissionDenied:      "permission_denied",
	KindUnimplemented:         "unimplemented",
	KindEntitlementMissing:    "entitlement_missing",
	KindEntitlementMalformed:  "entitlement_malformed",
	KindEntitlementExpired:    "entitlement_expired",
	KindEntitlementWrongBuyer: "entitlement_wrong_buyer",
	KindSubscriptionLapsed:    "subscription_lapsed",
	KindEntitlementNotGranted: "entitlement_not_granted",
	KindOfferExpired:          "offer_expired",
	KindUnavailable:           "unavailable",
	KindAccountNotRegistered:  "account_not_registered",
	KindAccountInactive:       "account_inactive",
	KindReportingOverdue:      "reporting_overdue",
	KindRelayNotAccepted:      "relay_not_accepted",
	KindDelegationInvalid:     "delegation_invalid",
	KindTenantNotActive:       "tenant_not_active",
	KindTenantSuspended:       "tenant_suspended",

	KindRegistrationDataInvalid: "registration_data_invalid",
	KindTermsDigestStale:        "terms_digest_stale",
	KindContentUnavailable:      "content_unavailable",
}

// String renders Kind for logging.
func (k Kind) String() string {
	if s, ok := kindStrings[k]; ok {
		return s
	}
	return "unspecified"
}

// ConnectCode maps a Kind to the connect.Code the transport layer returns.
func (k Kind) ConnectCode() connect.Code {
	switch k {
	case KindInvalidRequest, KindRegistrationDataInvalid:
		return connect.CodeInvalidArgument
	case KindNotFound, KindContentUnavailable:
		return connect.CodeNotFound
	case KindSignatureInvalid:
		return connect.CodeUnauthenticated
	case KindBillingDenied, KindAccountNotRegistered, KindAccountInactive, KindReportingOverdue,
		KindRelayNotAccepted, KindDelegationInvalid:
		return connect.CodePermissionDenied
	case KindIdempotent:
		return connect.CodeAlreadyExists
	case KindInternal:
		return connect.CodeInternal
	case KindUnauthenticated:
		return connect.CodeUnauthenticated
	case KindFailedPrecondition, KindTermsDigestStale, KindTenantNotActive, KindTenantSuspended:
		return connect.CodeFailedPrecondition
	case KindPermissionDenied:
		return connect.CodePermissionDenied
	case KindUnimplemented:
		return connect.CodeUnimplemented
	case KindOfferExpired:
		return connect.CodeUnauthenticated
	case KindUnavailable:
		return connect.CodeUnavailable
	case KindEntitlementMissing,
		KindEntitlementMalformed,
		KindEntitlementExpired,
		KindEntitlementWrongBuyer,
		KindSubscriptionLapsed,
		KindEntitlementNotGranted:
		return connect.CodeUnauthenticated
	default:
		return connect.CodeUnknown
	}
}

// Newf wraps a domain error with formatted message.
func Newf(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Wrap wraps an existing cause with a domain error Kind.
func Wrap(kind Kind, cause error, msg string) *Error {
	return &Error{Kind: kind, Message: msg, Err: cause}
}

// WithMeta records a structured, machine-readable key/value as Metadata so the
// transport boundary stamps it onto ErrorDetail.metadata (ADR-019) instead of
// the caller embedding it in the non-authoritative Message string. It is the
// general API for axes other than the offending field — for example the
// item_index that tells a client WHICH item of a batch envelope was rejected.
// Returns the receiver for fluent chaining off Newf/Wrap.
func (e *Error) WithMeta(key, value string) *Error {
	if e.Metadata == nil {
		e.Metadata = make(map[string]string, 1)
	}
	e.Metadata[key] = value
	return e
}

// WithField is the ergonomic shortcut for the common case — the offending input
// field's identity, recorded under the conventional "field" key.
func (e *Error) WithField(name string) *Error {
	return e.WithMeta("field", name)
}

// ToConnect converts any error into a connect.Error, preserving Kind mapping
// when err is a *exchange.Error. Non-domain errors are surfaced as Internal.
func ToConnect(err error) *connect.Error {
	if err == nil {
		return nil
	}
	var de *Error
	if errors.As(err, &de) {
		return connect.NewError(de.Kind.ConnectCode(), de)
	}
	return connect.NewError(connect.CodeInternal, err)
}
