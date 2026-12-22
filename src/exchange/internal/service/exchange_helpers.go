package service

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/signing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
)

// maxIdempotencyKeyLen bounds the idempotency_key, which is threaded to the billing
// adapter as the idempotency key. 256 bytes is generous for any UUID/ULID/hash
// id while keeping the adapter dedup maps from growing by caller-supplied length.
const maxIdempotencyKeyLen = 256

// maxRequesterDomainLen is the RFC 1035 maximum length of a DNS name, and bounds
// requester.domain — the one caller-influenced value on the execute path that
// nothing else constrains. The proto validates only requester.type, and the
// domain is an AgentAcceptancePayload input, so it lands verbatim in an
// append-once evidence row that has no deletion path. The acceptance signature is
// no mitigation: the agent signs the requester it chose, with its own key, so an
// attacker signs whatever domain it likes. Mirrored by a CHECK on the column, so
// the bound holds even for a future writer that skips this validation.
//
// The unit is BYTES on both sides, and that is load-bearing rather than
// incidental: RFC 1035's limit counts octets, len() counts bytes, and the
// column's CHECK uses octet_length for the same reason. A character-counting
// CHECK would admit a 253-character internationalized domain of roughly 600
// bytes — making the layer designated as the backstop the looser of the two.
const maxRequesterDomainLen = 253

// verifyPresentedOffer verifies the PRESENTED, reflected Offer statelessly
// against the selected seat's keys over the exact presented bytes
// (expires_at INCLUDED), then enforces the signed expiry against the service
// clock. There is NO reconstruct-from-catalog: the offer the agent presents is
// the offer the Exchange signed at discovery, and any post-discovery tamper of a
// covered field (price, terms, expiry, offer_id, …) breaks the signature.
//
// Every key in the seat's key folder is accepted, so an offer signed before a
// rotation still verifies while the previous key's file remains. The key that
// verified it is returned with the canonical bytes, for the evidence row.
//
// It returns the canonical bytes the signature was verified over, so the value
// persisted as evidence is the one this check actually consumed. The SDK verifies
// and discards them, so they are recomputed here — but from THIS offer, at THIS
// site, one statement after the verify. Deriving them again further down the call
// stack, from a separately assembled argument list, is what would let the stored
// bytes drift from the verified ones without anything failing until a dispute.
//
// Error mapping (ADR-019 denial vocabulary):
//   - helpers.ErrOfferSignatureInvalid → KindSignatureInvalid
//     (Unauthenticated / DENIAL_REASON_SIGNATURE_INVALID). Checked first, so a
//     tampered offer never leaks freshness state.
//   - helpers.ErrOfferExpired → KindOfferExpired
//     (Unauthenticated / DENIAL_REASON_OFFER_EXPIRED) — a stale-but-authentic
//     offer is NOT mislabeled as a signature failure.
func (s *ExchangeService) verifyPresentedOffer(
	keys *tenantkeys.Set, offer *forav1.Offer,
) ([]byte, ed25519.PublicKey, error) {
	if offer == nil {
		return nil, nil, exchange.Newf(exchange.KindInvalidRequest, "verify presented offer: offer is nil")
	}
	pub, ok := keys.OfferKey(offer)
	if !ok {
		return nil, nil, exchange.Wrap(exchange.KindSignatureInvalid, helpers.ErrOfferSignatureInvalid,
			"presented offer signature verification")
	}
	err := helpers.VerifyPresentedOffer(offer, pub, s.clk.Now())
	switch {
	case err == nil:
		canonical, cErr := helpers.CanonicalOfferBytes(offer)
		if cErr != nil {
			return nil, nil, exchange.Wrap(exchange.KindInternal, cErr, "compute canonical offer bytes")
		}
		return canonical, pub, nil
	case errors.Is(err, helpers.ErrOfferExpired):
		return nil, nil, exchange.Wrap(exchange.KindOfferExpired, err, "presented offer expired")
	case errors.Is(err, helpers.ErrOfferSignatureInvalid):
		return nil, nil, exchange.Wrap(exchange.KindSignatureInvalid, err, "presented offer signature verification")
	default:
		// A malformed key length surfaces here; treat as a bad request rather
		// than a signature/expiry denial.
		return nil, nil, exchange.Wrap(exchange.KindInvalidRequest, err, "verify presented offer")
	}
}

// billingResolution names the inputs resolveBilling consumes so the call
// site stays under the per-function arg cap.
type billingResolution struct {
	// seat is the seat the charge is taken on, built by ledgerSeat.
	seat billing.Seat
	// billingRef is the paying account handle from the agent's fora.agents row
	// (ADR-021 D5). It selects the ledger account the charge lands on; it is
	// never the caller's wire label. Empty means the agent is not registered.
	billingRef     string
	pricing        PricingDoc
	idempotencyKey string // = tx_request.id; anchors the billing lifecycle
	// resourceOwnerID is the catalog entry's owner-attested payee; feeRateBps is
	// the effective commission resolved at Authorize. Both ride onto the
	// AuthorizeRequest so a settling adapter freezes the split on the hold.
	resourceOwnerID string
	feeRateBps      int
}

// resolveBilling returns an AuthorizeResult for the transaction. It is the PAID
// path only — runBatchItemBilling calls it after the pricing.IsFree() bypass, so
// the free path never reaches here. An agent with no billing_ref never registered
// (ADR-021 D5), so it has no account to charge: deny before Authorize with a plain
// message, no side effects. A registered agent whose account the operator switched
// off in the SoR is denied next (checkAccountActive), still before any money is
// reserved. The ref comes only from the agent's row (resolveAgent), never from
// the caller's wire label, so a caller cannot spend another account.
func (s *ExchangeService) resolveBilling(
	ctx context.Context, in billingResolution,
) (billing.AuthorizeResult, error) {
	if in.billingRef == "" {
		return billing.AuthorizeResult{}, exchange.Newf(exchange.KindAccountNotRegistered,
			"agent is not registered for paid content: call Register first")
	}
	if err := s.checkAccountActive(ctx, in.billingRef); err != nil {
		return billing.AuthorizeResult{}, err
	}
	return s.authorizeBilling(ctx, in)
}

// checkAccountActive denies a paid transaction from an account the operator has
// switched off in the system of record. It runs on the paid path only, after
// the registration check and before any money is reserved. The read goes
// through the SoR adapter the service was wired with — in production that is
// the 30-second read-through cache (sor.CachingAdapter), so the SoR itself is
// asked at most once per cache lifetime per account and an operator's change
// takes effect within one lifetime.
//
// Error policy (ADR-021, account-check read-error amendment): the purchase goes
// ahead only on a read that succeeds and says active. A definitive "no" — a
// known-but-switched-off account, or an account the SoR does not know — is
// denied in-body with DENIAL_REASON_ACCOUNT_INACTIVE. A read that fails refuses
// the whole request with unavailable, so a failed read never lets a purchase
// through. Unavailable and not internal: a request's items run one after
// another, so an earlier item may already be bought, and the protocol reads
// unavailable as "the outcome is unknown, retry with the same key". Only when
// nothing was bought before the check failed does a same-key retry run the
// purchase again; a request that had already bought an item is a purchase cut
// off midway, which a same-key retry does not resume. The reply names nothing
// of the SoR's error, which can carry internal addresses; the cause goes to the
// operator's log instead. The cache never stores errors, so the first read after
// the SoR recovers lets purchases through again.
func (s *ExchangeService) checkAccountActive(ctx context.Context, billingRef string) error {
	active, err := s.sor.IsActive(ctx, billingRef)
	switch {
	case err == nil && active:
		return nil
	case err == nil:
		return exchange.Newf(exchange.KindAccountInactive,
			"account is switched off: contact the operator to turn it back on")
	case errors.Is(err, sor.ErrAccountNotFound):
		return exchange.Wrap(exchange.KindAccountInactive, err,
			"no billing account found for this agent: contact the operator")
	default:
		// The SoR could not answer (unreachable, timing out). A definitive
		// negative answer must be classified above, next to ErrAccountNotFound,
		// so it keeps its ACCOUNT_INACTIVE denial instead of becoming this
		// retryable refusal. The log message is the op name and the condition
		// lives in the "event" attr, sharing logOutcome's greppable style: an
		// operator following a transaction's log stream by message sees these
		// refusals too.
		reqctx.FromContext(ctx).WarnContext(ctx, "exchange.execute_transaction",
			"event", "sor_active_check_failed",
			"err", err.Error())
		return exchange.Newf(exchange.KindUnavailable, "the account check is temporarily unavailable")
	}
}

// authorizeBilling reserves funds for the transaction.
func (s *ExchangeService) authorizeBilling(
	ctx context.Context, in billingResolution,
) (billing.AuthorizeResult, error) {
	pricing := in.pricing
	quantity := int64(pricing.EstQty)
	if quantity <= 0 {
		quantity = 1
	}
	// pricing.UnitCost is already an exact decimal; pass its canonical string form
	// to billing.NewAmount directly. The prior fmt.Sprintf("%.8f", ...) round-trip
	// through float64 is gone — it was a precision-loss step the money-as-string
	// migration removes.
	amount, err := billing.NewAmount(pricing.UnitCost.String(), pricing.Currency)
	if err != nil {
		return billing.AuthorizeResult{}, exchange.Wrap(exchange.KindInternal, err, "parse unit cost")
	}
	res, err := s.billing.Authorize(ctx, billing.AuthorizeRequest{
		Seat:            in.seat,
		BillingRef:      in.billingRef,
		UnitCost:        amount,
		Quantity:        quantity,
		Unit:            pricing.Unit,
		IdempotencyKey:  in.idempotencyKey,
		ResourceOwnerID: in.resourceOwnerID,
		FeeRateBps:      in.feeRateBps,
	})
	if err != nil {
		// Map the adapter sentinel to its domain Kind (e.g. a hard
		// ErrInsufficientBalance → KindBillingDenied, not KindInternal).
		return billing.AuthorizeResult{}, exchange.Wrap(billingErrorKind(err), err, "billing authorize")
	}
	if !res.Approved {
		return res, exchange.Newf(exchange.KindBillingDenied, "billing denied: %s", res.Reason)
	}
	return res, nil
}

// hasNoReservation reports whether no billing reservation handle was taken: an
// empty billingID means no Authorize ran (or the adapter minted no handle). Per
// ADR-009 D5 the free path has two shapes — the price-zero bypass persists an
// empty handle (hasNoReservation true), while a FreeAdapter-served resource
// mints a ULID (hasNoReservation false) — so this is NOT "is the resource
// free"; it is "is there a reservation to release". releaseHold keys off it:
// with no handle there is nothing to release. The paid path always carries a
// non-empty ULID handle from Authorize, so the empty check is exact.
func hasNoReservation(billingID string) bool { return billingID == "" }

// siteForEntry resolves the registered publisher site a catalog entry belongs
// to, so the URL signer can read the scheme and the CloudFront key-pair id from
// it.
//
// A stored entry whose site is no longer registered is an Internal failure, not
// a caller mistake: the push gate refuses an entry for an unregistered domain,
// so reaching here means the row and the registration have gone out of step and
// nothing the agent can send would fix it.
func (s *ExchangeService) siteForEntry(
	ctx context.Context, entry repo.CatalogEntry,
) (repo.PublisherDomain, error) {
	domain, err := siteDomainFromURI(entry.URI)
	if err != nil {
		return repo.PublisherDomain{}, exchange.Wrap(exchange.KindInternal, err,
			"resolve publisher site for delivery URL")
	}
	site, err := s.sites.ByDomain(ctx, domain)
	if err != nil {
		return repo.PublisherDomain{}, exchange.Wrap(exchange.KindInternal, err,
			"resolve publisher site for delivery URL")
	}
	return site, nil
}

// mintSignedURL dispatches to the correct URL signer and returns a
// ready-to-embed SignedURL. agentThumbprint, when non-empty, is embedded as the
// `agent_id` query parameter and covered by the signature, binding the URL to
// the requesting agent's key (ADR-013).
//
// The signing inputs come from two rows, per ADR-026 D5. The SITE the entry
// belongs to decides which scheme its edge verifies and carries the CloudFront
// key-pair id its publisher's AWS account assigned. The SEAT holds the private
// keys, one reference per scheme, which never leave this deployment.
func (s *ExchangeService) mintSignedURL(
	ctx context.Context,
	tenant repo.Tenant,
	entry repo.CatalogEntry,
	agentThumbprint string,
) (helpers.SignedURL, error) {
	site, err := s.siteForEntry(ctx, entry)
	if err != nil {
		return helpers.SignedURL{}, err
	}
	keys, kerr := s.keys.For(tenant.ID)
	if kerr != nil {
		return helpers.SignedURL{}, exchange.Wrap(exchange.KindUnavailable, kerr,
			"the seat's signing keys are not loaded")
	}
	// The Ed25519 ref is the one the key set was loaded with, so the URL is
	// signed by the key that signs the seat's offers as of the last read.
	urlSigner, err := signing.URLSignerFor(signing.URLSigningKeys{
		Scheme:              signing.Scheme(site.SigningScheme),
		Ed25519Ref:          keys.SigningRef(),
		RSARef:              tenant.RSAKeyRef,
		CloudFrontKeyPairID: site.CloudFrontKeyPairID,
	}, tenantKeyStore{Set: keys, rsa: s.keyStore})
	if err != nil {
		// A deliberately unprovisioned RSA key is a configuration precondition,
		// not a server fault: the operator chose to run without one and a
		// CloudFront-scheme site arrived anyway. FailedPrecondition mirrors
		// the unseeded-default-tenant mapping in Register — same class of
		// deterministic, operator-fixable state. Everything else on this path
		// (unknown scheme, missing key ref, corrupt key) stays Internal.
		//
		// The caller gets a sanitized message: which env vars supply the key is
		// operator knowledge, and the operator reads server logs, not agent
		// responses — so the full refusal (env-var guidance included) goes
		// through the request-scoped logger and only the plain condition
		// crosses the wire.
		if errors.Is(err, signing.ErrRSAKeyUnavailable) {
			reqctx.FromContext(ctx).WarnContext(ctx, "exchange.execute_transaction",
				"event", "url_signer_unprovisioned",
				"tenant_id", tenant.ID,
				"publisher_domain", site.Domain,
				"err", err.Error())
			return helpers.SignedURL{}, exchange.Newf(exchange.KindFailedPrecondition,
				"delivery URL signing is not provisioned for this publisher")
		}
		return helpers.SignedURL{}, exchange.Wrap(exchange.KindInternal, err, "resolve url signer")
	}
	signed, err := urlSigner.SignURL(ctx, entry.URI, agentThumbprint, s.clk.Now().Add(s.urlTTL(tenant.ID)))
	if err != nil {
		return helpers.SignedURL{}, exchange.Wrap(exchange.KindInternal, err, "sign url")
	}
	return signed, nil
}

func maxInt32(v, fallback int32) int32 {
	if v <= 0 {
		return fallback
	}
	return v
}

// Outcomes of an ExecuteTransaction or ReportUsage attempt that are not a
// refusal. logOutcome logs these two at INFO and every other outcome at WARN.
const (
	outcomeValidated = "VALIDATED"
	outcomeReplay    = "REPLAY"
)

// logOutcome emits one structured log line per ExecuteTransaction or
// ReportUsage attempt, correlated by request_id. tenant may be nil (e.g. for
// failures that happen before tenant resolution). err is the
// outcome-classifying error; nil on success.
//
// The level follows the outcome, never the presence of err: an accepted
// attempt is the per-call audit trail at INFO, and every refusal is WARN,
// whether or not an error came with it. Every outcome logged here is decided from the request; a read that
// fails returns KindInternal without reaching this line. So the level does not
// depend on whether the caller is still connected when the line is written,
// and a caller cannot move the record of its own attempt out of view by
// hanging up.
func (s *ExchangeService) logOutcome(
	ctx context.Context, op, outcome string,
	caller Caller, tenant *repo.Tenant,
	agentID, transactionID string,
	err *exchange.Error,
) {
	attrs := []any{
		"op", op,
		"outcome", outcome,
		"caller_keyid", caller.KeyID,
		"caller_kind", callerKindLabel(caller.Kind),
		"agent_id", agentID,
		"transaction_id", transactionID,
	}
	if tenant != nil {
		attrs = append(attrs, "tenant_id", tenant.ID)
	}
	// Emit through the request-scoped logger (reqctx.FromContext) so the
	// outcome line carries the request_id that RequestIDMiddleware bound onto
	// the context logger. The construction-time s.logger has no request_id
	// attribute, so logging through it would silently drop the correlation
	// this doc comment promises. Falls back to
	// slog.Default() when no middleware ran (e.g. a direct service call).
	if err != nil {
		attrs = append(attrs, "kind", err.Kind.String(), "err", err.Message)
	}
	level := slog.LevelWarn
	if outcome == outcomeValidated || outcome == outcomeReplay {
		level = slog.LevelInfo
	}
	reqctx.FromContext(ctx).Log(ctx, level, "exchange."+op, attrs...)
}

func callerKindLabel(k CallerKind) string {
	switch k {
	case CallerAgent:
		return "agent"
	case CallerBroker:
		return "broker"
	default:
		return "unknown"
	}
}
