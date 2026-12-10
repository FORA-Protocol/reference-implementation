package evidencechain

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

var updateLedgerGoldens = flag.Bool("update-ledger-goldens", false,
	"rewrite the recorded text and HTML reports in testdata/ from the current output")

// goldenCase is one recorded chain: a named change to the intact fixture.
type goldenCase struct {
	name   string
	mutate func(f *fixture)
}

// The six chains together show every sentence the ledger can print: each row
// form, both origin-status phrases, every obligation clause, every assertion
// verdict, the three marks, the three callouts and the three summaries. The
// existing tests check substrings and verdicts, so a reworded sentence passes
// them; these recordings fail on any changed byte.
var goldenCases = []goldenCase{
	{name: "full", mutate: func(*fixture) {}},
	{name: "sparse", mutate: func(f *fixture) {
		s := &f.Sources
		s.Selection = nil
		s.SelectionAbsence = "not read: no Broker database URL configured"
		s.Delivery = nil
		s.DeliveryAbsence = "no delivery recorded: nothing in CloudWatch yet"
		s.Transaction.SignedURLHash = nil
		s.Transaction.SignedURLExpiry = nil
		s.Transaction.AgentID = ""
		s.Obligation = nil
	}},
	{name: "tampered", mutate: func(f *fixture) {
		s := &f.Sources
		s.Evidence.OfferSig = strings.Repeat("0", 128)
		s.Evidence.RequesterID = "https://other-agents.example"
		s.Evidence.RequesterDomain = "other-agents.example"
		s.Transaction.IdempotencyKey = "idem-other:" + fixtureOfferID
		s.Selection.CandidateOfferIDs = []string{"urn:fora:res:other:1"}
		s.Selection.AgentID = "other-agents.example"
		s.Delivery.URLHash = strings.Repeat("b", 64)
	}},
	{name: "answered-no-status", mutate: func(f *fixture) {
		s := &f.Sources
		s.Delivery.Outcome = "origin-forwarded"
		s.Delivery.OriginStatus = ""
		s.Delivery.Region = ""
		s.Transaction.SignedURLExpiry = nil
		fulfilled := f.Now.Add(2 * time.Hour)
		consumed := "3.50000000"
		s.Obligation = &evidenceview.ObligationState{
			State:            "RECEIVED",
			WindowEnd:        f.Now.Add(24 * time.Hour),
			CreatedAt:        f.Now,
			FulfilledAt:      &fulfilled,
			ConsumedQuantity: &consumed,
		}
	}},
	{name: "answered-404", mutate: func(f *fixture) {
		s := &f.Sources
		s.Delivery.Outcome = "same-zone"
		s.Delivery.OriginStatus = "404"
		outcome := "REJECTED_TOLERANCE"
		validated := f.Now.Add(3 * time.Hour)
		s.Obligation.ValidationOutcome = &outcome
		s.Obligation.ValidatedAt = &validated
	}},
	{name: "served-200", mutate: func(f *fixture) {
		f.Sources.Delivery.Outcome = "origin-forwarded"
		f.Sources.Delivery.OriginStatus = "200"
	}},
}

// TestLedger_outputMatchesTheRecordedReports renders each chain as text and as
// HTML and compares the bytes with the files in testdata/. With
// -update-ledger-goldens it first writes the current output as those files.
func TestLedger_outputMatchesTheRecordedReports(t *testing.T) {
	for _, c := range goldenCases {
		f := newFixture(t)
		c.mutate(f)
		l := BuildLedger(f.Sources)

		var text strings.Builder
		if err := Render(&text, l); err != nil {
			t.Fatalf("%s: Render: %v", c.name, err)
		}
		var page strings.Builder
		if err := RenderHTML(&page, l, fixedNow); err != nil {
			t.Fatalf("%s: RenderHTML: %v", c.name, err)
		}
		checkGolden(t, c.name+".txt", text.String())
		checkGolden(t, c.name+".html", page.String())
	}
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateLedgerGoldens {
		testfile.WriteAt(t, path, []byte(got), testfile.Perm{Dir: 0o750, File: 0o600})
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the current output; rerun with -update-ledger-goldens and review the diff", path)
	}
}
