package evidencechain

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/transactionkey"
)

// unchecked builds the verdict for a claim whose source was not available.
func unchecked(name, reason string) Assertion {
	return Assertion{Name: name, Unchecked: true, Reason: reason}
}

// BuildAssertions runs every check the three views support between them.
// Nothing here aborts: a failed assertion is a finding to render, and the
// remaining checks still carry information.
//
// The offline re-verifications come first because they are the strongest claim
// the chain makes — they need no live service, no key registry and no network.
func BuildAssertions(s Sources) []Assertion {
	e := s.Evidence
	return []Assertion{
		verifyOfferSignature(e),
		verifyAcceptanceSignature(e),
		acceptanceBindsThisAgreement(e),
		derivedKeyMatches(e, s.Transaction),
		brokerOfferedThisOffer(s),
		brokerSawThisAgent(s),
		deliveryHashMatches(s),
	}
}

// verifyOfferSignature re-runs the Exchange's own signature over the bytes the
// row stored, using the key the row stored. It re-derives nothing: the evidence
// row keeps the verbatim signed bytes precisely so this check survives a change
// to how offers are canonicalized.
func verifyOfferSignature(e *evidenceview.Evidence) Assertion {
	a := ed25519Assertion(e.ExchangeSigningPublicKey, e.OfferCanonicalBytes, e.OfferSig)
	a.Name, a.kind = "Exchange offer signature re-verifies offline", kindOfferSignature
	return a
}

// verifyAcceptanceSignature does the same for the agent's acceptance, against
// the registry-pinned key the Exchange verified with at execute time.
func verifyAcceptanceSignature(e *evidenceview.Evidence) Assertion {
	a := ed25519Assertion(e.AgentPublicKey, e.AgentAcceptanceCanonicalBytes, e.AgentAcceptanceSignature)
	a.Name, a.kind = "Agent acceptance signature re-verifies offline", kindAcceptanceSignature
	return a
}

// ed25519Assertion verifies one signature. The caller names the check and its
// kind. A malformed input is a Reason, a fixed sentence; the decoder's own
// message, which quotes the offending input, goes in Cause. The key length is
// two numbers and needs no Cause.
func ed25519Assertion(pub, message []byte, sigHex string) Assertion {
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return Assertion{Reason: "signature is not valid hex", Cause: err.Error()}
	}
	if len(pub) != ed25519.PublicKeySize {
		return Assertion{Reason: fmt.Sprintf("public key is %d bytes, want %d", len(pub), ed25519.PublicKeySize)}
	}
	return Assertion{OK: ed25519.Verify(pub, message, sig), ByteCount: len(message)}
}

// acceptanceBindsThisAgreement is the check that turns two valid signatures
// into one agreement. Without it the chain proves only that the Exchange signed
// some offer and the agent signed some acceptance — not that the acceptance was
// for THIS offer, by THIS requester, under THIS request.
//
// Two distinct forgeries it refuses. An outsider splicing a genuine offer from
// one transaction onto a genuine acceptance from another is caught by offer_sig
// alone. Whoever writes the row is not: holding one genuine acceptance, they
// can write two rows for two executes against the same offer, and both pass an
// offer_sig-only check. Only comparing the idempotency key separates those, so
// all four members of the signed payload are compared and none is left
// unchecked.
func acceptanceBindsThisAgreement(e *evidenceview.Evidence) Assertion {
	const name = "Acceptance binds this exact agreement (all 4 signed members)"
	var payload forav1.AgentAcceptancePayload
	// Unmarshalled through protojson rather than a hand-written struct so the
	// member set comes from the protocol's own message. A member added upstream
	// then shows up here as a compile-time gap, not as a silently unchecked
	// field.
	if err := protojson.Unmarshal(e.AgentAcceptanceCanonicalBytes, &payload); err != nil {
		return Assertion{Name: name, Reason: "signed bytes are not a readable acceptance payload", Cause: err.Error()}
	}
	mismatches := acceptanceMismatches(e, &payload)
	return Assertion{Name: name, kind: kindBinding, OK: len(mismatches) == 0, Mismatches: mismatches}
}

func acceptanceMismatches(e *evidenceview.Evidence, p *forav1.AgentAcceptancePayload) []Mismatch {
	var out []Mismatch
	// Hex is compared case-insensitively: the protocol accepts either case on
	// the wire, and a dispute should read the same characters a request log
	// holds rather than a case this tool normalized.
	if !strings.EqualFold(p.GetOfferSig(), e.OfferSig) {
		out = append(out, Mismatch{Member: "offer_sig", Signed: p.GetOfferSig(), Row: e.OfferSig})
	}
	if p.GetRequesterId() != e.RequesterID {
		out = append(out, Mismatch{Member: "requester_id", Signed: p.GetRequesterId(), Row: e.RequesterID})
	}
	if p.GetRequesterDomain() != e.RequesterDomain {
		out = append(out, Mismatch{Member: "requester_domain", Signed: p.GetRequesterDomain(), Row: e.RequesterDomain})
	}
	if p.GetIdempotencyKey() != e.RequestIdempotencyKey {
		out = append(out, Mismatch{Member: "idempotency_key", Signed: p.GetIdempotencyKey(), Row: e.RequestIdempotencyKey})
	}
	return out
}

// derivedKeyMatches ties the request the agent signed to the transaction-log
// row the Exchange wrote. The Exchange derives the per-item key by appending
// the offer id to the request-level key, so the two describe the same item of
// the same request — and a row whose derived key does not rebuild from the
// signed key is describing a different request than the one that was accepted.
//
// The derivation is taken from the package the Exchange writes rows with, so a
// disagreement inside one revision is impossible. A deployed Exchange older than
// this binary can still disagree; that surfaces here as FAILED, which is why the
// derivation is documented as a compatibility contract rather than a helper.
func derivedKeyMatches(e *evidenceview.Evidence, t *evidenceview.TransactionState) Assertion {
	const name = "Transaction-log key derives from the signed request key"
	want := transactionkey.DerivedItemKey(e.RequestIdempotencyKey, e.OfferID)
	return Assertion{Name: name, kind: kindDerivedKey, OK: t.IdempotencyKey == want, Want: want, Got: t.IdempotencyKey}
}

// brokerOfferedThisOffer is the cross-party claim the Broker leg exists to
// make: an independent party recorded having put this exact offer in front of
// this agent, before the transaction happened.
//
// The join is offer-id membership in the recorded candidate set, NOT transaction
// id equality. The Broker only serves discovery — no transaction exists at the
// time it records a decision — so there is no transaction id on its side to
// match.
func brokerOfferedThisOffer(s Sources) Assertion {
	const name = "Broker independently recorded offering this offer"
	if s.Selection == nil {
		return unchecked(name, s.SelectionAbsence)
	}
	offerID := s.Evidence.OfferID
	return Assertion{
		Name: name, kind: kindBrokerOffered, OK: selectionOffers(s.Selection, offerID),
		OfferID: offerID, SelectionLogID: s.Selection.LogID, RecordedAt: s.Selection.CreatedAt,
	}
}

// selectionOffers reports whether the Broker's recorded candidate set names
// this offer. The database already filtered on containment, so a false here
// means the row the query returned does not decode to a candidate set holding
// the offer — worth stating rather than assuming.
func selectionOffers(sel *Selection, offerID string) bool {
	return slices.Contains(sel.CandidateOfferIDs, offerID)
}

// NoTransactionAgent explains an evidence response without the transaction's
// agent_id, which an Exchange that predates the field sends. There is no
// fallback to a requester field: neither names the agent on every path.
const NoTransactionAgent = "not checked: the Exchange evidence carries no transaction agent_id " +
	"(an older Exchange), so the Broker identity cannot be correlated"

// brokerSawThisAgent checks the two sides name the same agent. Both are
// canonical hosts each service derived from a verified signature: the agent the
// Exchange attributed the transaction to, and the agent the Broker recorded for
// the selection. Requester.id and Requester.domain play no part.
func brokerSawThisAgent(s Sources) Assertion {
	const name = "Broker's agent and the signing agent are the same identity"
	exchangeAgent := s.Transaction.AgentID
	if exchangeAgent == "" {
		return unchecked(name, NoTransactionAgent)
	}
	if s.Selection == nil {
		return unchecked(name, s.SelectionAbsence)
	}
	return Assertion{
		Name: name, kind: kindSameAgent, OK: exchangeAgent == s.Selection.AgentID,
		Want: exchangeAgent, Got: s.Selection.AgentID,
	}
}

// deliveryHashMatches is the delivery join: the digest the Exchange stored when
// it issued the URL against the digest the edge worker computed over the URL it
// was actually presented.
//
// It is hash equality and nothing more. The evidence contract deliberately
// withholds the signed URL itself — it stays a live bearer capability until it
// expires — so a signed-URL SIGNATURE match is not something this chain can
// ever show. Both sides hold the same SHA-256 over the URL's verbatim bytes,
// which is what makes the two comparable at all.
func deliveryHashMatches(s Sources) Assertion {
	const name = "Delivered URL is the URL the Exchange issued"
	if s.Delivery == nil {
		return unchecked(name, s.DeliveryAbsence)
	}
	stored := hexOf(s.Transaction.SignedURLHash)
	if stored == "" {
		return unchecked(name, "the Exchange stored no URL digest for this transaction")
	}
	return Assertion{
		Name: name, kind: kindSameDigest, OK: strings.EqualFold(stored, s.Delivery.URLHash),
		Want: stored, Got: s.Delivery.URLHash,
	}
}

func hexOf(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return hex.EncodeToString(b)
}
