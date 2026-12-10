package main

import (
	"slices"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview/evidenceviewtest"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// The repository decodes candidates into a typed slice; the conversion keeps
// their offer ids in order. Any other value means the stored shape changed,
// and the chain must then see no candidates rather than guess at them.
func TestSelectionFromRepo_takesTheOfferIDsOnlyFromTypedCandidates(t *testing.T) {
	t.Parallel()
	entry := &repo.SelectionLogEntry{
		LogID: "sel-1", RequestID: "req-1", AgentID: "agents.example", Query: "q",
		CandidateOffers: []repo.CandidateInfo{{OfferID: "urn:a"}, {OfferID: "urn:b"}},
	}
	got := selectionFromRepo(entry)
	if !slices.Equal(got.CandidateOfferIDs, []string{"urn:a", "urn:b"}) {
		t.Errorf("typed candidates: ids = %v", got.CandidateOfferIDs)
	}
	if got.LogID != "sel-1" || got.RequestID != "req-1" || got.AgentID != "agents.example" || got.Query != "q" {
		t.Errorf("fields not carried over: %+v", got)
	}

	entry.CandidateOffers = []any{map[string]any{"offer_id": "urn:a"}}
	if got := selectionFromRepo(entry); len(got.CandidateOfferIDs) != 0 {
		t.Errorf("untyped candidates: ids = %v, want none", got.CandidateOfferIDs)
	}
}

// The not-found sentence names the digest it searched for without its value:
// rows 4 and 5 print the digest, and the public page shows it abbreviated.
func TestFetchDelivery_notFoundSentenceCarriesNoDigest(t *testing.T) {
	t.Parallel()
	f := evidenceviewtest.New(t)
	s := evidencechain.Sources{Evidence: f.Evidence, Transaction: f.Transaction}
	cfg := Config{
		EdgeLogGroups: []string{"/aws/lambda/us-east-1.edge"},
		EdgeRegions:   []string{"us-east-1"},
		AWS:           &fakeAWS{},
	}
	record, absence := newEdgeLeg(cfg, nil).fetch(t.Context(), s)
	if record != nil {
		t.Fatalf("an empty sweep found a record: %+v", record)
	}
	if strings.Contains(absence, f.URLDigest[:8]) || !strings.Contains(absence, "this transaction's URL digest") {
		t.Errorf("absence = %q", absence)
	}
}
