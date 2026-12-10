// Package billing abstracts the money movement for Exchange transactions.
//
// Protocol sequence for ExecuteTransaction:
//
//  1. Authorize  — MAY reserve funds against the estimated quantity.
//  2. Signed URL — minted after Authorize succeeds.
//  3. WAL write  — transaction row committed to the DB.
//  4. Record     — confirms the transaction in the billing system, called
//     synchronously at the end of ExecuteTransaction with the
//     estimated quantity. Best-effort: failure is logged and
//     the transaction stays committed.
//
// Release is called only when ExecuteTransaction fails AFTER Authorize but
// BEFORE completion (URL signing failed, persist failed). Never called on the
// success path. Never called by ReportUsage.
//
// Refund reverses a settled charge (post-Record). It has no caller in v1 —
// the dispute path (proto §2226-2349) is deferred — but it completes the
// adapter contract so the persisted-ledger adapter (TigerBeetle) does not have
// to reshape the interface. Internals are adapter-specific: a ledger reverses
// the capture, a metered adapter books a forward credit, a demo adapter has no
// charge to reverse and reports ErrRefundUnsupported.
//
// ReportUsage is a pure audit endpoint and does not move money. Estimated vs
// actual quantity reconciliation is the adapter implementation's concern.
//
// Idempotency. Every state-changing method takes a caller-supplied
// idempotencyKey (Authorize via AuthorizeRequest.IdempotencyKey). For the
// transaction-lifecycle methods the key is opt-in: an empty key disables dedup
// and the call always executes. A persisted adapter MAY instead REQUIRE a
// non-empty key and soft-deny an empty one (Approved=false): a
// deterministic-id ledger cannot execute a keyless hold without collapsing
// every hold to one shared id, so it refuses rather than risk a cross-settle.
// The RPC boundary supplies a non-empty key on every call. With a non-empty
// key:
//   - Authorize dedups on (billing_ref, key) WHILE the resulting hold is live —
//     a repeat returns the same BillingID without a second reservation. Record
//     or Release of that hold FREES the key, so a later Authorize with the same
//     key mints a fresh BillingID. (Freeing on resolve is load-bearing: a hold
//     voided by Release must not be handed back to a retry, or the subsequent
//     Record settles nothing and the agent is never charged.)
//   - Record / Release / Refund are idempotent on (billingID, op, key): a
//     replay with the same key is a no-op success. Distinct ops do not collide.
//
// Credit is the one exception to the opt-in rule: its key is REQUIRED, because
// the key alone names the grant's ledger slot. A replay — or an operator
// prefund that already occupied the same slot — is a no-op success even when
// the amounts differ: the first credit wins, the grant never tops up. The key
// must not start with a reserved id-namespace prefix (pending:/post:/void:/
// fee:/refund:), so a grant can never occupy a slot the transaction lifecycle
// derives for its own transfers; the shared argument gate rejects such keys on
// every adapter.
package billing

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
)

// Amount is the currency-normalized value transferred in a single operation.
// Stored as big.Rat to avoid float rounding when aggregating balances.
type Amount struct {
	Value    *big.Rat
	Currency string
}

// NewAmount parses a decimal string (e.g. "0.05") into an Amount.
func NewAmount(raw, currency string) (Amount, error) {
	r := new(big.Rat)
	if _, ok := r.SetString(raw); !ok {
		return Amount{}, fmt.Errorf("billing: cannot parse amount %q", raw)
	}
	return Amount{Value: r, Currency: currency}, nil
}

// totalCharge is the gross charge for a line item — unit cost × quantity, in the
// unit cost's currency. Shared by the adapters so the "gross = unit × qty" rule is
// expressed once.
func totalCharge(unitCost Amount, quantity int64) Amount {
	return Amount{
		Value:    new(big.Rat).Mul(unitCost.Value, new(big.Rat).SetInt64(quantity)),
		Currency: unitCost.Currency,
	}
}

// AuthorizeRequest captures what the Exchange needs billing to evaluate.
type AuthorizeRequest struct {
	// Seat is the seat the charge is taken on. Its namespace selects the
	// ledger accounts, and the hold belongs to it.
	Seat Seat
	// BillingRef is the paying account handle minted by Register and stored on
	// the agent's fora.agents row (ADR-021). It is NEVER the caller's wire
	// label: the service reads it from the row keyed by the verified signature
	// identity, so a caller cannot pick which account it charges. An empty ref
	// means the agent never registered and cannot buy paid content.
	BillingRef string
	UnitCost   Amount
	Quantity   int64  // unit count from the Offer (e.g. estimated_quantity)
	Unit       string // e.g. "tokens", "pages"
	// IdempotencyKey is the Exchange-supplied dedup anchor (= tx_request.id).
	// Empty disables Authorize dedup. See the package idempotency contract.
	IdempotencyKey string
	// ResourceOwnerID is the owner-attested payee the settlement revenue is
	// keyed to, and FeeRateBps is the platform commission in basis points
	// resolved at Authorize. Both are frozen on the hold here so a settling
	// adapter posts the revenue/fee split from one transaction's truth without
	// any database read. Non-splitting adapters (free, in-memory) ignore them.
	// Server-side commercial terms, never on the wire.
	ResourceOwnerID string
	FeeRateBps      int
}

// AuthorizeResult carries the post-authorize state back to the service.
type AuthorizeResult struct {
	BillingID string
	Approved  bool
	Reason    string // populated when Approved is false
}

// Seat is the seat a ledger call acts for: its tenant id and its ledger
// namespace (ADR-026 S2). The namespace is the text a persisted ledger puts in
// front of every id it derives for the seat, so two seats never share an
// account or a transfer. Build it with SeatOf from the seat row.
//
// The seat also owns the holds taken on it. A persisted ledger stamps each hold
// with the token of its whole derivation scope (tigerbeetle.SeatToken): the
// process prefix and the seat namespace. It refuses to record, release or
// refund a hold whose token is another scope's. A hold created before holds
// carried a token has token 0, the token of the empty scope, so it belongs only
// to the empty process prefix with the namespace "": the production current
// seat of an upgraded deployment, the only seat that can hold such a hold.
type Seat struct {
	TenantID string
	// LedgerNamespace is '' for the current seat of an upgraded deployment
	// and the tenant id and a colon for every other seat.
	LedgerNamespace string
}

// ErrSeatLedgerUnassigned is returned by SeatOf for a seat that has no ledger
// namespace yet, or no tenant id. Such a seat cannot create an account or
// move money; the service answers it as unavailable.
var ErrSeatLedgerUnassigned = errors.New("billing: seat has no ledger namespace")

// SeatOf builds the Seat of a seat row: its tenant id and its ledger
// namespace, where nil is an unassigned namespace. An empty tenant id or a nil
// namespace is refused with ErrSeatLedgerUnassigned. The empty string is a
// valid namespace.
func SeatOf(tenantID string, ns *string) (Seat, error) {
	if tenantID == "" {
		return Seat{}, fmt.Errorf("%w: empty tenant id", ErrSeatLedgerUnassigned)
	}
	if ns == nil {
		return Seat{}, fmt.Errorf("%w: seat %q", ErrSeatLedgerUnassigned, tenantID)
	}
	return Seat{TenantID: tenantID, LedgerNamespace: *ns}, nil
}

// validate refuses a Seat with no tenant, the zero Seat included. The
// Exchange builds every Seat with SeatOf, so an empty tenant is a caller bug,
// not a business denial.
func (s Seat) validate() error {
	if s.TenantID == "" {
		return errEmptyTenant
	}
	return nil
}

// AgentAccount names an agent's account on one seat: the seat and the
// billing_ref of the agent's registration there (ADR-026 S2). Both are
// required.
type AgentAccount struct {
	Seat
	BillingRef string
}

// validate refuses an AgentAccount with an empty member. The Exchange builds it
// from the selected seat and the registration, so an empty member is a caller
// bug, not a business denial.
func (a AgentAccount) validate() error {
	if err := a.Seat.validate(); err != nil {
		return err
	}
	if a.BillingRef == "" {
		return errEmptyBillingRef
	}
	return nil
}

// Adapter is the narrow interface exchange.ExchangeService depends on.
//
// Seats. Every method that moves money, names a hold or reads a balance takes
// the Seat it acts for, as an argument or inside its request. The seat
// selects the ledger namespace the account and transfer ids are derived in,
// and it owns the holds taken on it: Record, Release and Refund of
// a hold another seat took answer ErrUnknownBillingID and move nothing. The
// persisted ledger refuses a zero Seat before it is touched. The adapters that
// keep no persisted ledger (free, in-memory) ignore the namespace, because a
// billing_ref is already unique per seat, and check the Seat only where an
// AgentAccount is passed. GetQuota is the one method keyed by the billing_ref
// alone and takes no Seat: the billing_ref is unique per seat, and the
// persisted ledger keeps no quota and answers 0 for every account.
//
// Atomicity stance: the service treats every adapter call as a single atomic
// operation. The service does NOT retry adapter calls and does NOT split a
// logical action across multiple calls. Idempotency is the adapter
// implementation's responsibility, keyed as described in the package doc.
type Adapter interface {
	// EnsureAgentAccount creates the agent's ledger account for a freshly
	// registered seat account; called by the Exchange's Register flow
	// (ADR-021 D5). Safe to call again: an account that already exists is
	// success, not an error, and its balance is untouched. An empty tenant or
	// billing_ref is rejected — the Exchange builds both before calling, so an
	// empty value is a caller bug, not a business denial.
	EnsureAgentAccount(ctx context.Context, acct AgentAccount) error
	// Credit grants funds to the agent's account outside any transaction — the
	// Register flow uses it for the tenant-configured one-time default credit.
	// amount must be positive and denominated in one of the currencies the
	// deployment bills in: every adapter rejects a currency it does not keep
	// balances in, with ErrInvalidAmount. The idempotency key is REQUIRED and
	// names the grant's ledger slot — see the package idempotency contract for
	// the first-credit-wins rule and the reserved key namespaces. On a
	// multi-currency deployment that slot is shared across currencies, so a
	// caller granting in more than one currency puts the currency in its key
	// (WelcomeCreditKey does). An empty tenant or billing_ref, an invalid key,
	// or a non-positive amount is a caller bug, rejected with a plain error.
	Credit(ctx context.Context, acct AgentAccount, amount Amount, idempotencyKey string) error
	// Authorize reserves funds against the estimated quantity. Returns a
	// BillingID that identifies the reservation for subsequent Record/Release
	// calls. The reservation MAY hold balance (prepaid model) or simply
	// validate eligibility (metered model). Balance is not settled until
	// Record runs. Idempotent on (billing_ref, IdempotencyKey) while the hold is
	// live (see package doc).
	Authorize(ctx context.Context, req AuthorizeRequest) (AuthorizeResult, error)
	// Record confirms the transaction in the billing system. Called
	// synchronously at the end of ExecuteTransaction, post-WAL, post-sign.
	// Best-effort: the caller logs but does not fail the request on Record
	// errors. The settled charge is the amount Authorize reserved; the
	// advisoryQuantity argument is advisory (a metered adapter MAY use it to
	// submit a delta meter event, but MUST NOT recompute the settled charge
	// from it). Idempotent on (billingID, idempotencyKey).
	Record(ctx context.Context, seat Seat, billingID string, advisoryQuantity int64, idempotencyKey string) error
	// Release cancels a previously authorized hold without recording any
	// consumption. Called when ExecuteTransaction fails AFTER Authorize but
	// BEFORE completion (URL signing failed, persist failed). Never called on
	// the success path, never called by ReportUsage. A second call for an
	// already-released or already-recorded billingID MUST return
	// ErrUnknownBillingID, which callers treat as a successful no-op. A replay
	// with the same idempotencyKey is a no-op success.
	Release(ctx context.Context, seat Seat, billingID string, idempotencyKey string) error
	// Refund reverses a previously recorded settlement, in part or full.
	// Called from the dispute path (deferred in v1); never called on the
	// success path, by ReportUsage, or by ExecuteTransaction. Idempotent on
	// (billingID, idempotencyKey). amount MUST be positive and MUST NOT exceed
	// the recorded charge net of prior refunds (ErrRefundExceedsRecord).
	// Refunding a held-but-not-recorded billingID returns ErrRefundBeforeRecord;
	// an unknown billingID returns ErrUnknownBillingID. Adapters with no
	// post-capture reversal primitive return ErrRefundUnsupported.
	//
	// Authorization: callers MUST verify the requesting party is authorised to
	// dispute this transaction (typically the original paying agent, or an
	// operator with admin scope) BEFORE invoking Refund. The adapter performs
	// no authorisation check. The reason string is a free-text dispute memo
	// (ADR-011 D7 inverse-posting memo); adapters that keep a ledger persist it
	// for the audit trail.
	Refund(ctx context.Context, seat Seat, billingID string, amount Amount, reason, idempotencyKey string) error
	// GetBalance returns the settled balance an account holds in ONE currency.
	// Balances are never summed across currencies: each currency is separate
	// money, so the caller names the one it wants. A currency the deployment
	// does not bill in is an error, as is an account with no balance record in
	// that currency.
	GetBalance(ctx context.Context, seat Seat, billingRef, currency string) (Amount, error)
	// AvailableBalance returns what an account can spend now in ONE currency:
	// posted credits minus posted debits minus pending holds. It is never
	// negative. A configured currency in which this billing_ref has no ledger
	// account returns ErrNoLedgerAccount; a currency the deployment does not
	// bill in is a plain configuration error, as in GetBalance. An adapter
	// that keeps no balance at all returns ErrBalanceNotReported.
	AvailableBalance(ctx context.Context, seat Seat, billingRef, currency string) (Amount, error)
	// GetQuota returns the remaining unit-count quota for an account, or 0 when no
	// cap is configured. A persisted adapter that does not model a unit-count
	// quota MAY always return 0 (no cap); quota parity is therefore not asserted
	// by the shared conformance suite.
	GetQuota(ctx context.Context, billingRef string) (int64, error)
}

// Sentinel errors returned by adapter implementations. Service callers MUST
// use errors.Is to check; adapter implementations MUST return (or wrap) these
// exact values. The service maps each to a connect.Code via
// service.billingErrorKind.
var (
	// ErrUnknownBillingID is returned by Record, Release, or Refund when the
	// billingID was not issued by this adapter, was already recorded, was
	// already released, or is a hold another seat took. Callers treat it as a
	// successful no-op for Release.
	ErrUnknownBillingID = errors.New("billing: unknown billing id")

	// ErrInsufficientBalance is returned by Authorize when available balance
	// is insufficient (distinct from a soft denial in AuthorizeResult).
	ErrInsufficientBalance = errors.New("billing: insufficient balance")

	// ErrInvalidAmount is returned when an amount is non-positive or carries the
	// wrong currency: by Refund when it does not match the recorded charge, and
	// by Credit when it does not match the deployment ledger currency. The
	// message names no method because both paths return it.
	ErrInvalidAmount = errors.New("billing: invalid amount")

	// ErrAmountNotRepresentable is returned by Authorize when the offer's price
	// cannot be expressed as an exact integer at the ledger's asset scale (finer
	// precision than the scale supports). It is an input-shaped fault — the price
	// is malformed for this ledger — so the service maps it to KindInvalidRequest
	// (a 4xx), not KindInternal. The adapter boundary translates the underlying
	// money.ErrAmountNotRepresentable into this billing sentinel, mirroring
	// how ErrBackendUnavailable mirrors tigerbeetle.ErrUnavailable.
	ErrAmountNotRepresentable = errors.New("billing: amount not representable at asset scale")

	// ErrRefundBeforeRecord is returned by Refund for a billingID that is held
	// but not yet recorded — that hold is voided with Release, not Refund.
	ErrRefundBeforeRecord = errors.New("billing: cannot refund a hold that was not recorded")

	// ErrRefundExceedsRecord is returned by Refund when the cumulative refund
	// would exceed the recorded charge.
	ErrRefundExceedsRecord = errors.New("billing: refund exceeds recorded amount")

	// ErrRefundUnsupported is returned by Refund when the adapter has no native
	// reverse-transfer primitive (e.g. the demo free tier). Callers escalate to
	// manual or settlement-level reconciliation.
	ErrRefundUnsupported = errors.New("billing: refund unsupported by this adapter")

	// ErrBackendUnavailable is returned when the persisted billing backend (the
	// TigerBeetle cluster) did not answer within the per-call deadline. It is
	// retryable — the service maps it to a 503-class KindUnavailable, not a server
	// fault — so an infrastructure outage is distinguishable from a code bug.
	ErrBackendUnavailable = errors.New("billing: backend unavailable")

	// ErrUnknownPayee is returned by Authorize when the settlement has no attested
	// resource-owner payee (empty ResourceOwnerID). ADR-010 amendment A requires
	// every catalog entry to attest its owner and forbids a tenant-id fallback, so
	// a splitting adapter refuses to settle into a shared empty-owner bucket rather
	// than mis-attribute revenue. Non-splitting adapters (free, in-memory) ignore
	// the payee and never return it.
	ErrUnknownPayee = errors.New("billing: resource owner not attested")

	// ErrBalanceNotReported is returned by AvailableBalance on an adapter that
	// keeps no balance (the free tier). Its GetBalance maximum is a stand-in, not
	// money, so it must never be reported to an agent as a balance.
	ErrBalanceNotReported = errors.New("billing: balance not reported by this adapter")

	// ErrNoLedgerAccount is returned by AvailableBalance when the deployment
	// bills in the currency but this billing_ref has no ledger account in it,
	// for example a currency added to the deployment after the agent registered.
	ErrNoLedgerAccount = errors.New("billing: no ledger account in this currency")
)

// DemoCurrency is the currency the demo tiers denominate everything in: the
// in-memory adapter's balances and the free tier's reported (unbounded) one.
// One constant so the wiring, the two adapters and the deployment currency
// cannot drift apart.
const DemoCurrency = "USD"

// demoCurrencies is DemoCurrency as the one-element accepted set the demo tiers
// hand the shared credit gate and the one-element set their GetBalance answers
// for. The demo tiers are deliberately single-currency: only the persisted
// TigerBeetle adapter keeps a balance per currency.
var demoCurrencies = []string{DemoCurrency}

// BaseCurrency is the deployment's own currency: the first of the currencies
// its billing backend keeps a ledger in, in configuration order. The
// well-known document advertises it as base_currency, and a publisher's
// revenue totals are read in it when the request names no currency, so both
// answer the same way. An empty list has no base currency and yields "".
func BaseCurrency(ledgerCurrencies []string) string {
	if len(ledgerCurrencies) == 0 {
		return ""
	}
	return ledgerCurrencies[0]
}

// errEmptyBillingRef rejects an empty billingRef on every adapter's
// EnsureAgentAccount and Credit. Unexported (unlike the sentinels above)
// because no caller branches on it: the Exchange generates the billing_ref
// before calling, so an empty value is a caller bug surfacing as a plain
// internal error, not a mappable business outcome.
var errEmptyBillingRef = errors.New("billing: empty billing_ref")

// errEmptyTenant rejects a Seat, or an AgentAccount, that names no seat, for
// the same reason: the Exchange always knows the seat it acts for.
var errEmptyTenant = errors.New("billing: empty tenant")

// Credit argument guards, unexported for the same reason as errEmptyBillingRef:
// the Register flow builds every argument itself, so a violation is a caller
// bug, not a mappable business outcome.
var (
	errEmptyCreditKey    = errors.New("billing: credit requires an idempotency key")
	errReservedCreditKey = errors.New("billing: credit key uses a reserved id-namespace prefix")
	errBadCreditAmount   = errors.New("billing: credit amount must be a positive value with a currency")
)

// reservedCreditKeyPrefixes are the id-derivation namespaces the persisted
// ledger adapter reserves for the transaction lifecycle's own transfer ids
// (holds, posts, voids, fee legs, refund legs). A credit key starting with one
// of these could derive the same ledger transfer id as a lifecycle transfer
// and misfile the grant, so the shared gate rejects them on every adapter —
// the contract stays uniform even where no derivation collision is possible.
// It reads the same constants the derivation sites use, so a namespace added or
// renamed there cannot leave this list behind.
var reservedCreditKeyPrefixes = []string{
	tigerbeetle.TransferPendingPrefix,
	tigerbeetle.TransferPostPrefix,
	tigerbeetle.TransferVoidPrefix,
	tigerbeetle.TransferFeePrefix,
	tigerbeetle.TransferRefundPrefix,
}

// validateCreditArgs is the shared argument gate every adapter's Credit opens
// with, so the contract cannot drift per implementation. accepted lists the
// currencies the calling adapter keeps balances in; a credit in any other
// currency returns ErrInvalidAmount, so the service maps it to a 4xx the same
// way a bad refund amount maps. Every adapter has at least one currency — the
// demo tiers keep DemoCurrency — so no adapter is exempt from this check.
func validateCreditArgs(acct AgentAccount, amount Amount, idempotencyKey string, accepted []string) error {
	if err := acct.validate(); err != nil {
		return err
	}
	if idempotencyKey == "" {
		return errEmptyCreditKey
	}
	for _, prefix := range reservedCreditKeyPrefixes {
		if strings.HasPrefix(idempotencyKey, prefix) {
			return fmt.Errorf("%w: %q", errReservedCreditKey, idempotencyKey)
		}
	}
	if amount.Value == nil || amount.Value.Sign() <= 0 || amount.Currency == "" {
		return errBadCreditAmount
	}
	if !slices.Contains(accepted, amount.Currency) {
		return fmt.Errorf("%w: credit currency %q is not one of the ledger currencies %q",
			ErrInvalidAmount, amount.Currency, accepted)
	}
	return nil
}

// nonNegative returns v, or zero when v is negative. AvailableBalance never
// reports a negative amount: a ledger that somehow shows more held than
// credited has nothing to spend, not a debt to report.
func nonNegative(v *big.Rat) *big.Rat {
	if v.Sign() < 0 {
		return new(big.Rat)
	}
	return v
}
