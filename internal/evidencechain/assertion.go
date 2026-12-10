package evidencechain

import (
	"fmt"
	"strings"
	"time"
)

// assertionKind names the check an assertion reports, which decides the
// sentence its Detail prints.
type assertionKind int

const (
	kindOfferSignature assertionKind = iota + 1
	kindAcceptanceSignature
	kindBinding
	kindDerivedKey
	kindBrokerOffered
	kindSameAgent
	kindSameDigest
)

// Assertion is one checkable claim about the chain. Detail always says what was
// compared, whether the check passed or failed, so a reader can repeat it by
// hand rather than take the mark on trust.
//
// There are three outcomes, not two, and the difference between the last two is
// the point of the whole tool. OK means the check ran and held. Not OK with
// Unchecked false means the check ran and the chain failed it — evidence of
// tampering. Unchecked means the source was never read, so nothing is known
// either way; an operator with no tunnel open to the Broker must not be shown
// the same mark as an operator looking at a forged row.
//
// Like Row, an assertion stores the values its Detail quotes as fields, so a
// caller that hides an identifier changes one field.
type Assertion struct {
	Name      string
	OK        bool
	Unchecked bool

	// ByteCount is how many canonical bytes a signature check verified.
	ByteCount int
	// Want and Got are the two compared values: the derived key and the log
	// key, the Exchange's agent and the Broker's, the stored digest and the
	// logged one.
	Want string
	Got  string
	// OfferID, SelectionLogID and RecordedAt are the Broker check's values.
	OfferID        string
	SelectionLogID string
	RecordedAt     time.Time
	// Mismatches are the signed members that disagree with the row.
	Mismatches []Mismatch
	// Reason is the whole detail when it quotes no identifier: why a source was
	// not read, or why a check could not run on malformed input. It is safe to
	// show to anyone by contract: it holds a fixed sentence written here or by
	// the caller, never text taken from the evidence.
	Reason string
	// Cause is the library's diagnostic behind a Reason, such as a protojson
	// parse error. It can quote member names and values from the signed bytes
	// verbatim.
	Cause string

	kind assertionKind
}

// Mismatch is one member of the signed acceptance that disagrees with the row.
type Mismatch struct {
	Member string
	Signed string
	Row    string
}

// Detail says what was compared and how it came out.
func (a Assertion) Detail() string {
	if a.Reason != "" {
		if a.Cause != "" {
			return a.Reason + ": " + a.Cause
		}
		return a.Reason
	}
	switch a.kind {
	case kindOfferSignature:
		return a.signatureDetail("Exchange")
	case kindAcceptanceSignature:
		return a.signatureDetail("agent")
	case kindBinding:
		return a.bindingDetail()
	case kindDerivedKey:
		if a.OK {
			return fmt.Sprintf("%q = signed key + \":\" + offer id", a.Want)
		}
		return fmt.Sprintf("log key %q, expected %q", a.Got, a.Want)
	case kindBrokerOffered:
		if a.OK {
			return fmt.Sprintf("selection %s recorded at %s lists offer %s among its candidates",
				a.SelectionLogID, a.RecordedAt.UTC().Format(stampLayout), a.OfferID)
		}
		return fmt.Sprintf("selection %s does not list offer %s", a.SelectionLogID, a.OfferID)
	case kindSameAgent:
		if a.OK {
			return fmt.Sprintf("Exchange and Broker both name %q", a.Want)
		}
		return fmt.Sprintf("Exchange attributed the transaction to %q, Broker recorded %q", a.Want, a.Got)
	case kindSameDigest:
		if a.OK {
			return "sha256 " + a.Want + " on both sides"
		}
		return fmt.Sprintf("Exchange stored %s, edge logged %s", a.Want, a.Got)
	}
	return ""
}

func (a Assertion) signatureDetail(keyOwner string) string {
	verdict := "rejected"
	if a.OK {
		verdict = "accepted"
	}
	return fmt.Sprintf("ed25519.Verify %s %d canonical bytes against the stored %s key", verdict, a.ByteCount, keyOwner)
}

func (a Assertion) bindingDetail() string {
	if a.OK {
		return "offer_sig, requester_id, requester_domain and idempotency_key inside the signed bytes all match the row"
	}
	parts := make([]string, 0, len(a.Mismatches))
	for _, m := range a.Mismatches {
		parts = append(parts, fmt.Sprintf("%s %q vs row %q", m.Member, m.Signed, m.Row))
	}
	return "the signed payload disagrees with the row: " + strings.Join(parts, "; ")
}
