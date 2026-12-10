// Package evidencechain builds the cryptographic evidence chain for one
// executed transaction by joining what three independent parties recorded
// about it, re-verifies both Ed25519 proofs offline, and renders the result as
// text or as one self-contained HTML page.
//
// The three sources never talk to each other, which is the whole point. The
// Exchange holds the signed offer and the agent's acceptance; the Broker holds
// what it offered that agent; the edge worker holds what it actually served.
// A chain that lines up across all three is evidence, because no single party
// could have produced it alone.
//
// The package does no fetching. It takes the three recorded views as data and
// returns the rendered chain, so the join semantics and the crypto are testable
// without an Exchange, a database, or AWS, and any caller that has read the
// three views (the fora-ledger command, a web page) renders the same chain. It
// imports nothing from the service trees: the Broker's selection arrives as the
// Selection struct below, which the caller fills from its own read.
package evidencechain

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
)

// Sources is everything the three legs recorded, as fetched. Each leg beyond
// the Exchange may be absent: a missing Broker row or a missing delivery record
// weakens the chain but does not invalidate the part that is present, so the
// renderer states the gap and carries on. Only the Exchange leg is required —
// without the evidence row there is no transaction to render.
type Sources struct {
	Evidence         *evidenceview.Evidence
	Transaction      *evidenceview.TransactionState
	Obligation       *evidenceview.ObligationState
	Selection        *Selection
	SelectionAbsence string
	Delivery         *DeliveryRecord
	DeliveryAbsence  string
}

// Selection is the Broker's record of one routing decision: which agent asked,
// for what, and which offers it was shown. The caller converts it from the
// Broker's own selection log entry.
type Selection struct {
	LogID     string
	RequestID string
	AgentID   string
	Query     string
	// CandidateOfferIDs are the offer ids of the candidates, in recorded order.
	CandidateOfferIDs []string
	CreatedAt         time.Time
}

// DeliveryRecord is the edge worker's structured record of one authorized
// delivery, as recovered from the log stream.
type DeliveryRecord struct {
	URLHash   string `json:"url_hash"`
	Outcome   string `json:"outcome"`
	Kid       string `json:"kid"`
	AgentID   string `json:"agent_id"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	RequestID string `json:"request_id"`
	// OriginStatus is the origin's HTTP status, present only when the worker
	// waited for the response. It is a STRING because the worker serializes
	// every field of the record as one, so a number here would fail to decode
	// the whole record and cost the delivery leg entirely. Empty means the
	// worker never observed a response — which is the CloudFront case, not an
	// error — and the renderer must read empty as "unknown", never as zero.
	OriginStatus string `json:"origin_status"`
	// Region is where the record was found, filled in by the sweep rather than
	// read from the record. Lambda@Edge logs land in whichever point of
	// presence served the request, so which region held it is a fact about the
	// delivery worth rendering.
	Region string `json:"-"`
}

// Ledger is the rendered chain plus the assertions computed across it.
type Ledger struct {
	TransactionID string
	TenantID      string
	Rows          []Row
	Assertions    []Assertion
}

// BuildLedger joins the three views into the chain and computes every
// assertion. Rows are in the order the events happened, not the order the
// sources were read: the Exchange signs an offer before a Broker can offer it,
// and an agent accepts after being offered one.
func BuildLedger(s Sources) Ledger {
	return Ledger{
		TransactionID: s.Evidence.TransactionID,
		TenantID:      s.Evidence.TenantID,
		Rows: []Row{
			rowExchangeOffer(s),
			rowBrokerOffered(s),
			rowAgentAccepted(s),
			rowSignedURL(s),
			rowEdgeVerified(s),
			rowOriginServed(s),
			rowObligation(s),
		},
		Assertions: BuildAssertions(s),
	}
}

func rowExchangeOffer(s Sources) Row {
	e := s.Evidence
	return Row{
		kind: kindOfferSigned, Step: "1. offer signed",
		OfferID: e.OfferID, SignatureAlgorithm: e.OfferSigAlgorithm, Signature: e.OfferSig,
	}
}

// rowBrokerOffered renders the Broker's own record of having put this offer in
// front of this agent. The Broker keeps no signature over its selection; what
// backs the row is the offer id appearing in the candidate set the Broker
// recorded at the time.
func rowBrokerOffered(s Sources) Row {
	row := Row{kind: kindOfferRouted, Step: "2. offer presented"}
	if s.Selection == nil {
		row.Absence = s.SelectionAbsence
		return row
	}
	sel := s.Selection
	row.OfferID = s.Evidence.OfferID
	row.CandidateCount = candidateCount(sel)
	row.Query = sel.Query
	row.RequestID = sel.RequestID
	return row
}

// rowAgentAccepted names the agent by the identity the Exchange attributed the
// transaction to. The requester id and domain are what the agent signed, and are
// shown as such: neither names the agent on every path (a direct execute may
// carry any domain).
func rowAgentAccepted(s Sources) Row {
	e := s.Evidence
	return Row{
		kind: kindOfferAccepted, Step: "3. offer accepted",
		AgentID:     s.Transaction.AgentID,
		RequesterID: e.RequesterID, RequesterDomain: e.RequesterDomain,
		IdempotencyKey:     e.RequestIdempotencyKey,
		SignatureAlgorithm: e.AgentAcceptanceSignatureAlgorithm, Signature: e.AgentAcceptanceSignature,
	}
}

// rowSignedURL renders the retrieval URL the Exchange issued. The URL itself is
// deliberately absent from the evidence contract — it stays a live bearer
// capability until it expires — so the row states its digest, which is also the
// value the delivery leg joins on.
func rowSignedURL(s Sources) Row {
	t := s.Transaction
	row := Row{kind: kindURLIssued, Step: "4. URL issued"}
	if len(t.SignedURLHash) == 0 {
		row.Absence = "no signed URL: this transaction delivered directly, so there is none to issue or expire"
		return row
	}
	row.Expiry = t.SignedURLExpiry
	row.IdempotencyKey = t.IdempotencyKey
	row.Digest = hexOf(t.SignedURLHash)
	row.BoundToAgent = s.Delivery != nil && s.Delivery.AgentID != ""
	return row
}

func rowEdgeVerified(s Sources) Row {
	row := Row{kind: kindURLVerified, Step: "5. URL verified"}
	if s.Delivery == nil {
		row.Absence = s.DeliveryAbsence
		return row
	}
	d := s.Delivery
	row.Method, row.Path, row.Region = d.Method, d.Path, d.Region
	row.RequestID = d.RequestID
	row.Digest = d.URLHash
	return row
}

// originAnswered reports whether a delivery outcome means the origin returned a
// response before the edge record was written.
//
// It does not on every runtime, and the difference decides what this chain may
// claim. The Cloudflare and Fastly workers call fetch() and await the origin's
// response, then write the record. The AWS deployment attaches the worker at
// CloudFront's viewer-request event: the worker verifies the signature, writes
// its record, and hands the request back to CloudFront, which fetches the
// origin afterwards. On that path nothing this chain can read ever observed an
// origin response, and the outcome value says so itself.
//
// Unknown outcomes answer false deliberately. A rename on the worker side
// therefore weakens the claim rather than inventing one, which is the only
// direction a drift here is allowed to fail.
func originAnswered(outcome string) bool {
	// These strings are the worker's, in src/edge/src/app.ts. They are compared
	// rather than shared because the two sides are different languages.
	return outcome == "origin-forwarded" || outcome == "same-zone"
}

// rowOriginServed is derived from the SAME delivery record as row 5, not from
// an independent origin log, so a reader must not take it for a second witness.
// What it may assert depends on the outcome — see originAnswered. Where the
// origin was never observed the row stays with the Edge, because naming the
// Origin as the party of a row that reports no origin response would be the
// same overstatement one level down.
//
// Three claims, weakest first, and the row only makes the strongest one when the
// record earns it. The worker never saw a response (CloudFront hands the request
// back to the CDN): the row says the fetch was released. The worker waited but
// the record carries no usable status: the row says the origin answered and
// stops there, because fetch() resolves normally for 404 and 500. The worker
// waited and recorded a success status: only then does the row say content was
// served.
func rowOriginServed(s Sources) Row {
	if s.Delivery == nil {
		// The party of a step nobody recorded is the one that would have
		// answered it.
		return Row{kind: kindOriginAnswered, Step: "6. origin response", Absence: s.DeliveryAbsence}
	}
	d := s.Delivery
	row := Row{RequestID: d.RequestID, Outcome: d.Outcome, OriginStatus: d.OriginStatus}
	switch {
	case !originAnswered(d.Outcome):
		row.kind, row.Step = kindOriginReleased, "6. origin fetch released"
	case !originServedContent(d.OriginStatus):
		row.kind, row.Step = kindOriginAnswered, "6. origin response observed"
	default:
		row.kind, row.Step = kindContentServed, "6. content served"
	}
	return row
}

// originServedContent answers whether the recorded status is a success the row
// may call "content served".
//
// Every other answer is false, and the list of them is the point: a missing
// status (the worker never observed a response), a status that is not a number,
// a status outside 2xx, and a 2xx this code cannot parse all take the weaker
// branch. A drift on the worker side may only ever weaken this row, never
// promote it — the same fail-safe direction originAnswered uses. Promoting on a
// value nobody verified would put a claim in an evidence chain that no party
// made.
//
// 204 and 205 are deliberately excluded despite being 2xx: both mean the origin
// answered with NO body, so calling that "content served" would be false in the
// one way this row exists to avoid.
func originServedContent(status string) bool {
	code, err := strconv.Atoi(status)
	if err != nil {
		return false
	}
	return code >= 200 && code < 300 && code != http.StatusNoContent && code != http.StatusResetContent
}

// statusPhrase says why the row could not claim more, in the reader's terms.
// "No status" and "a 404" are different facts about the delivery and an operator
// reading a chain during a dispute needs to tell them apart.
func statusPhrase(status string) string {
	if status == "" {
		return "the record carries no origin status"
	}
	return fmt.Sprintf("the origin answered %s", status)
}

func rowObligation(s Sources) Row {
	row := Row{kind: kindReporting, Step: "7. reporting"}
	if s.Obligation == nil {
		row.Absence = "the buyer does not have to report how the content was used for this purchase"
		return row
	}
	row.Obligation = s.Obligation
	row.TransactionID = s.Evidence.TransactionID
	return row
}

// obligationEvent prints the stored state verbatim. The persisted vocabulary is
// what a dispute reads off the row, so translating it here would let the word on
// screen differ from the word in the database.
//
// The consumed quantity is a decimal string because the column is
// NUMERIC(20,8); it is printed as given, since reparsing it as a number would
// truncate a fractional value the operator is entitled to see in full.
func obligationEvent(o *evidenceview.ObligationState) string {
	event := fmt.Sprintf("%s, due %s", o.State, stamp(&o.WindowEnd))
	if o.FulfilledAt != nil {
		event += ", fulfilled " + stamp(o.FulfilledAt)
	}
	if o.ConsumedQuantity != nil {
		event += ", " + *o.ConsumedQuantity + " consumed"
	}
	// The validation outcome is why an obligation still sitting at PENDING is
	// there: a report was filed and refused. Without it the operator reads the
	// same line for a refused report and for a transaction nobody ever
	// reported against, which is the question a dispute opens with. Lateness is
	// never the reason — a report is accepted however late — so the word here
	// is always a defect in the report itself.
	if o.ValidationOutcome != nil {
		event += ", " + *o.ValidationOutcome
		if o.ValidatedAt != nil {
			event += " " + stamp(o.ValidatedAt)
		}
	}
	return event
}

// candidateCount reports how many offers the Broker recorded having considered.
func candidateCount(sel *Selection) int {
	return len(sel.CandidateOfferIDs)
}

// stamp renders a timestamp, or a dash when the source recorded none.
//
// The pointer is the parameter, and the nil check is inside on purpose. An
// earlier shape took the value plus a separate "present" flag, which every
// caller had to write as stamp(*p, p != nil) — and Go evaluates both arguments
// before the function body runs, so the dereference happened before the flag
// was ever read. That call panics on exactly the case the flag was there to
// handle. Taking the pointer makes the absent case unreachable by construction.
func stamp(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return t.UTC().Format(stampLayout)
}

// stampLayout is how every time in the report reads: UTC, to the second.
const stampLayout = "2006-01-02 15:04:05 UTC"

// cryptoColumnWidth is how much of a signature or digest the table shows.
// Enough to recognize a value at a glance; the assertions below the table carry
// every digest in full, so nothing a reader might copy is ever truncated.
const cryptoColumnWidth = 24

// abbrev shortens a long hex value for the table. Only the table truncates;
// the assertion details print the full value.
func abbrev(value string) string {
	if len(value) <= cryptoColumnWidth {
		return value
	}
	return value[:cryptoColumnWidth] + "…"
}
