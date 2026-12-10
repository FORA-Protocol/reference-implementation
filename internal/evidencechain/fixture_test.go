package evidencechain

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview/evidenceviewtest"
)

// The fixture is the shared deterministic transaction from evidenceviewtest,
// whose two signatures are real, plus the Broker's and the edge's records of
// it. The local names keep the tests in this package short.

const (
	fixtureOfferID     = evidenceviewtest.OfferID
	fixtureTx          = evidenceviewtest.TransactionID
	fixtureTenant      = evidenceviewtest.Tenant
	fixtureReqID       = evidenceviewtest.RequesterID
	fixtureReqHost     = evidenceviewtest.AgentHost
	fixtureDomain      = evidenceviewtest.Domain
	fixtureIdempotency = evidenceviewtest.Idempotency
	fixtureSignedURL   = evidenceviewtest.SignedURL
)

type fixture struct {
	Sources     Sources
	ExchangeKey ed25519.PrivateKey
	AgentKey    ed25519.PrivateKey
	URLDigest   string
	Now         time.Time
}

// newFixture builds a complete, internally consistent chain: the Exchange
// signed the offer, the agent signed an acceptance naming that offer, the
// Broker recorded offering it, and the edge recorded delivering the URL whose
// digest the Exchange stored.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	v := evidenceviewtest.New(t)
	return &fixture{
		ExchangeKey: v.ExchangeKey,
		AgentKey:    v.AgentKey,
		URLDigest:   v.URLDigest,
		Now:         v.Now,
		Sources: Sources{
			Evidence:    v.Evidence,
			Transaction: v.Transaction,
			Obligation:  v.Obligation,
			Selection: &Selection{
				LogID:             "sel-01JZ8Q",
				RequestID:         "req-8f2a",
				AgentID:           fixtureReqHost,
				Query:             "ancient greek philosophy",
				CandidateOfferIDs: []string{"urn:fora:res:other:1", fixtureOfferID},
				CreatedAt:         v.Now.Add(-30 * time.Second),
			},
			Delivery: &DeliveryRecord{
				URLHash:   v.URLDigest,
				Outcome:   "cdn-origin-fetch",
				Kid:       "abc",
				AgentID:   "agent-key-thumbprint",
				Method:    "GET",
				Path:      "/a/4711",
				RequestID: "edge-req-01",
				Region:    "eu-central-1",
			},
		},
	}
}

// assertionByName finds one assertion so a test can name the check it is about
// rather than depending on the order BuildAssertions happens to use.
func assertionByName(t *testing.T, assertions []Assertion, substring string) Assertion {
	t.Helper()
	for _, a := range assertions {
		if strings.Contains(a.Name, substring) {
			return a
		}
	}
	t.Fatalf("no assertion whose name contains %q; have %v", substring, names(assertions))
	return Assertion{}
}

func names(assertions []Assertion) []string {
	out := make([]string, 0, len(assertions))
	for _, a := range assertions {
		out = append(out, a.Name)
	}
	return out
}
