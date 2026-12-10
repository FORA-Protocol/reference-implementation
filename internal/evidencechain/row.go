package evidencechain

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
)

// rowKind names the sentence a row prints. There is one kind per sentence, so
// the step where the origin was or was not observed has three, and the builder
// picks the kind where it decides what the row may claim.
type rowKind int

const (
	kindOfferSigned rowKind = iota + 1
	kindOfferRouted
	kindOfferAccepted
	kindURLIssued
	kindURLVerified
	kindOriginReleased
	kindOriginAnswered
	kindContentServed
	kindReporting
)

// Row is one step of the chain: who recorded it, what they recorded, the
// identifier that joins it to its neighbours, and the cryptographic material
// backing it.
//
// The row stores the values it shows as fields and builds its sentences from
// them, so a caller that must not show a value (an agent id on a public page)
// changes the field and every sentence that names it follows. A field a row's
// kind does not print stays empty.
type Row struct {
	Step string
	// Absence explains why this step has no record, when it has none. A row
	// with an Absence carries no other content: the renderer prints the reason
	// in place of the step so a gap can never read as a recorded fact.
	Absence string

	TransactionID   string
	OfferID         string
	RequestID       string
	RequesterID     string
	RequesterDomain string
	IdempotencyKey  string
	AgentID         string
	// SignatureAlgorithm and Signature back the two signed steps; Digest is the
	// hex SHA-256 of the signed URL on the two steps that join on it.
	SignatureAlgorithm string
	Signature          string
	Digest             string
	CandidateCount     int
	Query              string
	Expiry             *time.Time
	Method             string
	Path               string
	Region             string
	Outcome            string
	OriginStatus       string
	Obligation         *evidenceview.ObligationState
	// BoundToAgent is true when the URL the edge verified named an agent key.
	// The Exchange's evidence stores only the URL's digest, so this comes from
	// the edge's record of that URL, whose signature the edge checked.
	BoundToAgent bool

	kind rowKind
}

// Party names who recorded the step. It answers on a row with an Absence too,
// because a gap still belongs to the party that has no record.
func (r Row) Party() string {
	switch r.kind {
	case kindOfferRouted:
		return "Broker"
	case kindOfferAccepted:
		if r.AgentID == "" {
			return "Agent (identity not reported by the Exchange)"
		}
		return "Agent"
	case kindURLVerified, kindOriginReleased:
		return "Edge"
	case kindOriginAnswered, kindContentServed:
		return "Origin"
	case kindOfferSigned, kindURLIssued, kindReporting:
		return "Exchange"
	}
	return ""
}

// Event is what the party recorded, or "" on a row with an Absence.
func (r Row) Event() string {
	if r.Absence != "" {
		return ""
	}
	switch r.kind {
	case kindOfferSigned:
		return "signed the offer"
	case kindOfferRouted:
		event := fmt.Sprintf("presented this offer to the agent, as one of %d candidates", r.CandidateCount)
		if r.Query != "" {
			event += fmt.Sprintf(" for the search %q", r.Query)
		}
		return event
	case kindOfferAccepted:
		return r.acceptedEvent()
	case kindURLIssued:
		bound := ""
		if r.BoundToAgent {
			bound = " bound to the agent's key"
		}
		return "issued a signed retrieval URL" + bound + ", expiring " + stamp(r.Expiry)
	case kindURLVerified:
		return r.verifiedEvent()
	case kindOriginReleased:
		return "passed the request to the CDN, which gets the file from the publisher's server; " +
			"the edge does not see the server's answer"
	case kindOriginAnswered:
		return fmt.Sprintf("the origin answered via %s (per the edge record above, not a separate "+
			"origin log); %s, so this does not state that the content itself was served",
			r.Outcome, statusPhrase(r.OriginStatus))
	case kindContentServed:
		return fmt.Sprintf("the origin served the content via %s, answering %s (per the edge "+
			"record above, not a separate origin log)", r.Outcome, r.OriginStatus)
	case kindReporting:
		return obligationEvent(r.Obligation)
	}
	return ""
}

// acceptedEvent names the requester the agent signed, and the signed domain and
// the Exchange's attribution only where they add a name the requester does not
// already show.
func (r Row) acceptedEvent() string {
	event := "accepted the offer and signed it, as requester " + r.RequesterID
	host := r.RequesterID
	if u, err := url.Parse(r.RequesterID); err == nil && u.Host != "" {
		host = u.Host
	}
	if r.RequesterDomain != "" && !strings.EqualFold(r.RequesterDomain, host) {
		event += " (domain " + r.RequesterDomain + ")"
	}
	if r.AgentID != "" && !strings.EqualFold(r.AgentID, host) {
		event += "; the Exchange attributed it to " + r.AgentID
	}
	return event
}

// verifiedEvent names the point of presence when the sweep found one. The
// region is where the record was found, not a field the worker wrote:
// Lambda@Edge logs land in the point of presence that served the request.
func (r Row) verifiedEvent() string {
	event := fmt.Sprintf("verified the signature on %s %s and authorized delivery", r.Method, r.Path)
	if r.Region != "" {
		event += ", served from " + r.Region
	}
	return event
}

// Cell is a table cell that says in words what its value is. Value may be
// empty when the words are the whole cell.
type Cell struct {
	Label string
	Value string
}

// String is the cell as one line, for the text report.
func (c Cell) String() string {
	return strings.TrimSpace(c.Label + " " + c.Value)
}

// ReferenceID is the identifier under which the party recorded the step, or an
// empty cell on a row with an Absence. Where two rows carry the same
// identifier, it is what joins those steps.
func (r Row) ReferenceID() Cell {
	if r.Absence != "" {
		return Cell{}
	}
	switch r.kind {
	case kindOfferSigned:
		return Cell{"offer id", r.OfferID}
	case kindOfferRouted, kindURLVerified, kindOriginReleased, kindOriginAnswered, kindContentServed:
		return Cell{"request id", r.RequestID}
	case kindOfferAccepted:
		return Cell{"idempotency key", r.IdempotencyKey}
	case kindURLIssued:
		return Cell{"idempotency key + offer id", r.IdempotencyKey}
	case kindReporting:
		return Cell{"transaction id", r.TransactionID}
	}
	return Cell{}
}

// BackedBy is what backs the step, with the signature or digest shortened for
// the table, or an empty cell on a row with an Absence. The Broker keeps no
// signature over its selection, so its row says so; the offer it lists is
// still the one the Exchange signed. The edge's log entry and the Exchange's
// reporting record are not signed either, and their rows say that too.
func (r Row) BackedBy() Cell {
	if r.Absence != "" {
		return Cell{}
	}
	switch r.kind {
	case kindOfferSigned:
		return Cell{"the Exchange's signature", r.SignatureAlgorithm + " " + abbrev(r.Signature)}
	case kindOfferAccepted:
		return Cell{"the agent's signature", r.SignatureAlgorithm + " " + abbrev(r.Signature)}
	case kindOfferRouted:
		return Cell{Label: "the Broker's log entry (the Broker does not sign it)"}
	case kindURLIssued, kindURLVerified:
		return Cell{"the URL hash", "sha256 " + abbrev(r.Digest)}
	case kindOriginReleased, kindOriginAnswered, kindContentServed:
		return Cell{Label: "the edge's log entry (the edge does not sign it)"}
	case kindReporting:
		return Cell{Label: "the Exchange's record (the Exchange does not sign it)"}
	}
	return Cell{}
}
