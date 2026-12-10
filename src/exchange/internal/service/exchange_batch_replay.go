// Request-level idempotent replay for the items[] batch path.
//
// A resent idempotency_key returns the ORIGINAL TransactionResponse rather than
// re-executing (fora.proto conformance). The check is done DURABLY off the
// persisted transaction_log rows, so the same original result comes back whether
// the replay hits this process or another after a restart/failover. It lives
// beside the batch pipeline rather than inside it because the two answer
// different questions: executeBatch asks "what does this request produce", this
// file asks "has this request already produced it".

package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	protobuf "google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/transactionkey"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// replayBatchResponse detects a request-level idempotency replay durably and, on
// a hit, reconstructs the ORIGINAL TransactionResponse from the persisted
// transaction_log rows (fora.proto: "a replay returns the original result rather
// than re-executing"). For each item in the resent request it loads the selected
// seat's row under the DERIVED per-item key (idempotency_key:offer_id) and
// deserializes the persisted result_payload back into the original
// TransactionResultItem. A row of another seat is never found here.
//
// Returns (resp, true, nil) when EVERY item resolves to a row carrying a
// result_payload AND the caller proves possession of the agent key those rows are
// bound to — the reconstructed original response, returned with NO billing
// Authorize/Record. Returns (nil, false, nil) when NO item has a persisted row —
// this is a fresh request, not a replay. Returns a KindIdempotent error (the safe
// AlreadyExists refusal) ONLY for a legacy pre-migration row whose result_payload
// is NULL and therefore cannot be reconstructed, or for a partially-persisted
// replay where some-but-not-all items resolved — neither can be returned verbatim.
//
// Ownership gate: the probe keys purely on the client-chosen idempotency_key:
// offer_id, so a bare hit proves nothing about WHO is calling. Because the stored
// result carries a signed retrieval URL bound to the original agent's identity,
// serving it to any caller that merely presents the pair would leak that URL. The
// caller's possession of the bound agent key was already proven ONCE at admission
// (from the complete request proof, or the legacy item proof), and its binding is passed in here: the
// thumbprint/digest that binding carries must equal every persisted row's
// agent_identity_hash. requester.id alone is insufficient — it is caller-supplied.
// A mismatch is KindPermissionDenied, and the stored result is never returned.
// Reusing the admission binding (rather than re-deriving it from items[0]) is what
// keeps a valid-anywhere batch from failing its own exact retry.
func (s *ExchangeService) replayBatchResponse(
	ctx context.Context, req *forav1.TransactionRequest, claim requestClaim, binding agentBinding,
) (*forav1.TransactionResponse, bool, error) {
	items := make([]*forav1.TransactionResultItem, 0, len(req.GetItems()))
	rowHashes := make([][]byte, 0, len(req.GetItems()))
	persisted := 0
	for _, item := range req.GetItems() {
		derivedKey := transactionkey.DerivedItemKey(req.GetIdempotencyKey(), item.GetOffer().GetOfferId())
		rec, err := s.transactions.ByTenantAndIdempotencyKey(ctx, claim.tenantID, derivedKey)
		if errors.Is(err, repo.ErrTransactionNotFound) {
			continue
		}
		if err != nil {
			return nil, false, exchange.Wrap(exchange.KindInternal, err, "idempotent replay probe")
		}
		persisted++
		if len(rec.ResultPayload) == 0 {
			// Legacy pre-migration row: no stored result to return verbatim. Fall
			// back to the safe AlreadyExists refusal (never a re-execution).
			return nil, false, exchange.Newf(exchange.KindIdempotent,
				"idempotency_key already processed: %s", rec.TransactionID)
		}
		result := &forav1.TransactionResultItem{}
		if err := protobuf.Unmarshal(rec.ResultPayload, result); err != nil {
			return nil, false, exchange.Wrap(exchange.KindInternal, err, "decode persisted transaction result")
		}
		items = append(items, result)
		rowHashes = append(rowHashes, rec.AgentIdentityHash)
	}
	if persisted == 0 {
		return nil, false, nil // not a replay
	}
	if persisted != len(req.GetItems()) {
		// A partial replay (some items persisted, some not) cannot be returned as a
		// verbatim original response; refuse safely rather than re-execute the rest.
		return nil, false, exchange.Newf(exchange.KindIdempotent,
			"idempotency_key already processed (partial)")
	}
	// Ownership gate — a replay is served only to the row's proven owner. The
	// admission binding (proof of possession of the bound agent key) must match
	// every persisted row's binding.
	for _, h := range rowHashes {
		if !bytes.Equal(binding.digest, h) {
			return nil, false, exchange.Newf(exchange.KindPermissionDenied,
				"idempotency_key belongs to a different agent")
		}
	}
	resp, err := buildBatchTxResponse(items, binding.thumbprint)
	if err != nil {
		return nil, false, err
	}
	return resp, true, nil
}

// admission is admitBatchRequest's verdict: resp+done carry a served replay
// (or a refusal via the error return); claimed reports whether this request
// holds the (seat, agent, key) claim — executeBatch finalizes the response onto
// the claim ONLY when it does, so a request that never proved possession, or a
// relay the seat refuses, leaves no durable state behind. binding is the ONE
// request-level possession binding proven at admission (zero when possession was
// not proven): the ownership gate on the finalized-replay and legacy-replay paths
// reuses it, the per-item loop reuses it for the concurrent-duplicate recovery,
// and the denial journal records a request's denials only under it, so
// possession is never recomputed from a single item at a later stage. claim is
// the (seat, agent) pair the request's claim and replay reads are keyed by, set
// on every admission that lets the request execute.
type admission struct {
	resp    *forav1.TransactionResponse
	done    bool
	claimed bool
	binding agentBinding
	claim   requestClaim
}

// requestClaim is who a request claim belongs to: the seat the request was
// made at and the agent that made it. The same agent may use the same
// idempotency key on two seats, and each seat answers only from its own claim
// and its own transaction rows.
type requestClaim struct {
	tenantID string
	agentID  string
}

// admitBatchRequest is the request-level admission gate, run before any item
// bills or persists, in a fixed order: prove requester possession → apply the
// broker-relay policy → claim or replay. The derived per-item keys alone
// cannot guard replay: offer_id is a random per-offer UUID, so a caller
// reusing one request key with a newly discovered offer produces derived keys
// that miss every persisted row.
//
// Possession first: the claim is keyed by the agentID resolved from the
// caller-supplied requester.id, so writing it without proof would let any
// transport caller durably reserve — and poison with a denial response — a
// victim's (key, item set). No possession ⇒ no claim, no replay serve, no
// finalization; the request still proceeds and every item is denied in-body
// by the per-item acceptance verification, exactly as before.
//
// Relay policy second: a relay the seat refuses must not mutate claim state or
// be served a stored response, so admission answers it before both — see
// admitRefusedRelay. Its items are then denied RELAY_NOT_ACCEPTED in the body.
//
// Claim outcomes:
//   - WON: first use of this key by this agent. Rows from the pre-claim era
//     may still exist under the global derived keys, so the legacy per-item
//     probe still runs (it serves or refuses them, ownership-gated).
//     done=false with no response means: execute.
//   - LOST, different digest: refused before side effects — the key is bound
//     to the item set it was first used with.
//   - LOST, same digest: an exact retry, or the loser of a concurrent
//     duplicate. serveLostClaim answers it — the finalized response verbatim
//     (denials included), or a complete per-item reconstruction, or, when
//     neither is available yet, the same answer after the bounded wait. If the
//     wait also expires, fall back to the legacy per-item probe: full rows
//     reconstruct, partial rows refuse safely, zero rows execute fresh (the
//     derived-key UNIQUE constraint and hold dedup make re-execution safe).
//
// The claim is keyed per seat and authenticated agent, so a different caller,
// or the same agent at another seat, may use the same key value independently,
// with its own offers. Presenting another
// agent's exact (key, offer) pair at the same seat still lands on that agent's
// rows of this seat in the legacy probe and is refused there (an intentional v1 limitation;
// see the ownership gate in replayBatchResponse).
func (s *ExchangeService) admitBatchRequest(
	ctx context.Context, req *forav1.TransactionRequest, agent resolvedAgent,
) (admission, error) {
	selected, serr := selectedTenant(ctx)
	if serr != nil {
		return admission{}, serr
	}
	claim := requestClaim{tenantID: selected.ID, agentID: agent.id}
	if req.GetAgentRequestAcceptance() == nil {
		return s.admitUnprovenRequest(ctx, req, agent, claim)
	}
	binding, canonical, err := s.verifyRequestAcceptance(req, agent.key, selected.Domain)
	if err != nil {
		return admission{}, err
	}
	if adm, decided, rerr := s.admitRefusedRelay(ctx, req, agent, binding, claim); decided {
		return adm, rerr
	}
	// A retry of a completed purchase is old business and is served whatever
	// the seat's state; anything else under this key is a new purchase. When
	// new business is refused, the claim below is not taken, so the refusal
	// writes nothing; the stored answer is read instead, without a write.
	digest := sha256.Sum256(canonical)
	if aerr := tenantmap.AdmitNewBusiness(ctx); aerr != nil {
		return s.serveStoredOrRefuse(ctx, req, claim, binding, digest[:], aerr)
	}
	won, stored, err := s.transactions.ClaimRequest(
		ctx, claim.tenantID, claim.agentID, req.GetIdempotencyKey(), digest[:])
	if err != nil {
		return admission{}, exchange.Wrap(exchange.KindInternal, err, "claim request idempotency key")
	}
	if !won && !bytes.Equal(stored, digest[:]) {
		return admission{}, exchange.Newf(exchange.KindIdempotent,
			"idempotency_key already used by this agent with a different item set")
	}
	if !won {
		if resp, ok, aerr := s.serveLostClaim(ctx, req, claim, binding); aerr != nil {
			return admission{}, aerr
		} else if ok {
			return admission{resp: resp, done: true, claimed: true, binding: binding}, nil
		}
	}
	resp, replayed, err := s.replayBatchResponse(ctx, req, claim, binding)
	if err != nil {
		return admission{}, err
	}
	return admission{resp: resp, done: replayed, claimed: true, binding: binding, claim: claim}, nil
}

// proveRequesterPossession supplies only the legacy, no-request-proof execution
// path with an ownership binding for duplicate-row recovery. It never authorizes
// ClaimRequest or finalized-response state; only verifyRequestAcceptance can do
// that. Items with unverifiable acceptances still get their in-body denial.
func proveRequesterPossession(
	req *forav1.TransactionRequest, key agentKey,
) (agentBinding, bool) {
	for _, item := range req.GetItems() {
		if binding, err := verifyAgentAcceptance(itemRequest(req, item), key); err == nil {
			return binding, true
		}
	}
	return agentBinding{}, false
}

// admitRefusedRelay answers admission for a relayed request before any claim is
// written or any stored response is read. decided=false means the request goes
// on to the claim. Otherwise the caller returns adm and err as they are:
//
//   - a relayed request relayPolicyGate refuses whole returns its error;
//   - a relay the seat refuses is admitted with NO claim. No stored state ever
//     answers it, so it is always new business, and a seat that takes none
//     refuses it as it refuses every new purchase. Otherwise the item pipeline
//     denies each item RELAY_NOT_ACCEPTED in the body, nothing is claimed,
//     finalized or read from storage, and binding, the possession the caller
//     proved, lets the denial journal record the items.
func (s *ExchangeService) admitRefusedRelay(
	ctx context.Context, req *forav1.TransactionRequest, agent resolvedAgent, binding agentBinding, claim requestClaim,
) (admission, bool, error) {
	refused, err := s.relayPolicyGate(ctx, req, agent)
	if err != nil {
		return admission{}, true, err
	}
	if !refused {
		return admission{}, false, nil
	}
	if aerr := tenantmap.AdmitNewBusiness(ctx); aerr != nil {
		return admission{}, true, aerr
	}
	return admission{binding: binding, claim: claim}, true, nil
}

// relayPolicyGate checks a relayed request at admission, BEFORE any claim
// mutation or stored-response read, and reports whether the seat refuses the
// relay. Agent-direct chains return immediately: the gate only exists for
// relayed transport.
//
// Two checks refuse the WHOLE request, both before the seat's verdict is
// consulted, so the answer does not depend on the order of the items: every
// item's acceptance must verify (one exception, below), and every item must
// trace to the seat. The trace does NOT gate on expiry: an expired offer's
// signature is still valid and its signed canonical_url still names its entry.
// An item that cannot be traced at all — invalid signature, or a canonical_url
// that matches no catalog entry — fails the WHOLE request closed
// (PermissionDenied).
//
// That fail-closed rule is older than the per-seat verdict. It was written when
// the opt-out was read from each item's own tenant, where an item that resolved
// to no tenant could not be cleared and skipping it would have let a broker past
// the opt-out on the replay path. The verdict now comes from the seat
// (withSeatRelayVerdict) and no longer depends on any item; the whole-request
// refusal is kept as it was.
//
// The seat's verdict is returned, not raised: a refused relay is answered per
// item in the body (see admitRefusedRelay), as the protocol requires.
func (s *ExchangeService) relayPolicyGate(
	ctx context.Context, req *forav1.TransactionRequest, agent resolvedAgent,
) (bool, error) {
	chain := agent.relay
	if !chain.hasBroker {
		return false, nil
	}
	// A broker may preserve the valid complete-set proof while replacing an
	// item-local acceptance. Refuse that whole relayed request before it can
	// claim/finalize a denial response; agent-direct requests keep per-item
	// signature failures as in-body denials. Every item here is checked against
	// the SAME key snapshot the complete-set proof was checked against.
	//
	// A subscription-gated item that carries NO acceptance is the one exception:
	// the protocol answers it with a per-item DELEGATION_INVALID denial, so it is
	// let through to that denial and its tenant is attributed from the offer's
	// own Exchange signature and canonical_url below, like every other item. The
	// complete-set proof does not cover per-item acceptances, so the Exchange
	// cannot tell a Broker that stripped one from an agent that omitted it; the
	// worst a Broker can force this way is a stored per-item denial that
	// produces no transaction, no signed URL and no charge, the same effect as
	// not forwarding the item. That residual risk is accepted here.
	for _, item := range req.GetItems() {
		if item.GetAgentAcceptance().GetSignature() == "" && gatedItem(item) {
			continue
		}
		if _, err := verifyAgentAcceptance(itemRequest(req, item), agent.key); err != nil {
			return false, err
		}
	}
	for _, item := range req.GetItems() {
		if _, ok := s.entryForAuthenticOffer(ctx, item.GetOffer()); !ok {
			relayErr := exchange.Newf(exchange.KindPermissionDenied,
				"broker %q rejected: item offer does not resolve to a tenant for relay authorization",
				chain.brokerKey)
			s.logOutcome(ctx, "execute_transaction", "REJECTED_AUTHZ",
				Caller{KeyID: chain.brokerKey, Kind: CallerBroker}, nil, agent.id, "", relayErr)
			return false, relayErr
		}
	}
	return chain.refused, nil
}

// entryForAuthenticOffer names the catalog entry an authentic offer was issued
// for, WITHOUT gating on expiry. The offer signature is checked against every
// key of the selected seat, signature only, because an expired but authentic
// offer still carries a trustworthy signed canonical_url; then that
// canonical_url is looked up in the selected seat's catalog. ok=false means
// the offer cannot be traced to an entry: the signature is invalid, the offer
// carries no canonical_url, or the canonical_url matches no entry of the
// selected seat. The relay gate uses it to check that an item traces to the
// seat, and the denial journal to attribute an expired offer.
func (s *ExchangeService) entryForAuthenticOffer(ctx context.Context, offer *forav1.Offer) (repo.CatalogEntry, bool) {
	keys, kerr := s.selectedKeys(ctx)
	if kerr != nil {
		return repo.CatalogEntry{}, false
	}
	if _, ok := keys.OfferKey(offer); !ok {
		return repo.CatalogEntry{}, false
	}
	canonicalURL := offer.GetIdentity().GetCanonicalUrl()
	if canonicalURL == "" {
		return repo.CatalogEntry{}, false
	}
	tenant, serr := selectedTenant(ctx)
	if serr != nil {
		return repo.CatalogEntry{}, false
	}
	return s.catalog.Snapshot().ByURI(tenant.ID, canonicalURL)
}

// releaseDuplicateLossHold decides the hold's fate after losing the per-item
// UNIQUE insert to a concurrent identical request. Billing Authorize is
// idempotent on the hold key WHILE a hold is live, so if the winner had not
// yet settled when we authorized, our BillingID IS the winner's live hold —
// releasing it would strip the charge off a committed, delivered transaction
// before its Record lands. But if the winner had already settled, our
// authorize opened a FRESH hold the winner knows nothing about, and keeping it
// would strand the agent's funds until natural expiry. The winner's committed
// row records which hold it settled, so compare against it: equal ⇒ shared,
// keep; different ⇒ ours alone, release. On a read failure keep the hold —
// under-releasing is money-safe (a stranded hold expires on its own), while
// over-releasing un-charges a delivered transaction.
func (s *ExchangeService) releaseDuplicateLossHold(
	ctx context.Context, seat billing.Seat, billingID, derivedKey string,
) {
	if hasNoReservation(billingID) {
		return
	}
	rec, err := s.transactions.ByTenantAndIdempotencyKey(ctx, seat.TenantID, derivedKey)
	if err != nil || rec.BillingID == billingID {
		return
	}
	s.releaseHold(ctx, seat, billingID, derivedKey, "duplicate persist loss, distinct hold")
}

// isIdempotentReplay reports whether err is the KindIdempotent domain error —
// past request admission, the only source is the transaction_log UNIQUE loss
// to a concurrent identical request (classifyTxWriteError).
func isIdempotentReplay(err error) bool {
	var de *exchange.Error
	return errors.As(err, &de) && de.Kind == exchange.KindIdempotent
}

// serveStoredOrRefuse answers a request that arrived while new business is
// refused. A retry of a purchase that completed earlier gets its stored answer:
// the finalized response on the claim, or the per-item reconstruction. Anything
// else is a new purchase and gets refusal. Both reads are read-only.
func (s *ExchangeService) serveStoredOrRefuse(
	ctx context.Context, req *forav1.TransactionRequest, claim requestClaim, binding agentBinding,
	digest []byte, refusal error,
) (admission, error) {
	// A retry repeats the claimed request exactly. The same key with another
	// item set is refused as it is when new business is accepted, and is never
	// handed the first request's stored result.
	stored, err := s.transactions.RequestDigest(ctx, claim.tenantID, claim.agentID, req.GetIdempotencyKey())
	if err != nil {
		return admission{}, exchange.Wrap(exchange.KindInternal, err, "read request claim")
	}
	if stored != nil && !bytes.Equal(stored, digest) {
		return admission{}, exchange.Newf(exchange.KindIdempotent,
			"idempotency_key already used by this agent with a different item set")
	}
	if resp, ok, err := s.finalizedResponse(ctx, req, claim, binding); err != nil || ok {
		return admission{resp: resp, done: ok, binding: binding}, err
	}
	resp, replayed, err := s.replayBatchResponse(ctx, req, claim, binding)
	if err != nil {
		return admission{}, err
	}
	if !replayed {
		return admission{}, refusal
	}
	return admission{resp: resp, done: true, binding: binding}, nil
}

// admitUnprovenRequest admits a request without the complete-set proof, which
// wire-compatible clients may omit. It takes no claim: possession is proven per
// item, and the legacy per-item probe answers a retry.
func (s *ExchangeService) admitUnprovenRequest(
	ctx context.Context, req *forav1.TransactionRequest, agent resolvedAgent, claim requestClaim,
) (admission, error) {
	// Wire-compatible clients may omit the new complete-set proof. Keep their
	// per-item execution/recovery path, but never promote item-local authority
	// into request-level claim or finalized-response state.
	binding, ok := proveRequesterPossession(req, agent.key)
	if !ok {
		return admission{claim: claim}, nil
	}
	if adm, decided, rerr := s.admitRefusedRelay(ctx, req, agent, binding, claim); decided {
		return adm, rerr
	}
	// The legacy per-item probe still runs. Rows the selected seat persisted
	// under the derived keys are served or refused HERE, ownership-gated: a caller that
	// presents another agent's (idempotency_key, offer) pair is refused
	// PermissionDenied and never handed the stored signed URL. Returning
	// before this probe would drop that gate for every client that omits the
	// proof — which is every client until the SDKs emit it — and let a
	// foreign caller execute against a key it does not own.
	//
	// claimed stays false: no claim was taken, so nothing finalizes onto one.
	resp, replayed, err := s.replayBatchResponse(ctx, req, claim, binding)
	if err != nil {
		return admission{}, err
	}
	if !replayed {
		if aerr := tenantmap.AdmitNewBusiness(ctx); aerr != nil {
			return admission{}, aerr
		}
	}
	return admission{resp: resp, done: replayed, binding: binding, claim: claim}, nil
}
