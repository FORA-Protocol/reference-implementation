package evidencechain

import (
	"strings"
	"testing"
)

// renderBoth renders a ledger as text and as HTML.
func renderBoth(t *testing.T, l Ledger) (text, page string) {
	t.Helper()
	var tb, hb strings.Builder
	if err := Render(&tb, l); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if err := RenderHTML(&hb, l, fixedNow); err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	return tb.String(), hb.String()
}

// The sentences are built from the fields at render time, so a caller that
// replaces a value (to hide it on a public page) replaces it in every place it
// is printed. The two values changed here each appear in exactly one place of
// the intact ledger, which is what lets the test check the original is gone
// from the whole report.
func TestLedger_changedFieldsAreWhatEveryRendererPrints(t *testing.T) {
	t.Parallel()
	l := BuildLedger(newFixture(t).Sources)
	const newRequester, newLogID = "requester-replaced", "selection-replaced"
	l.Rows[2].RequesterID = newRequester
	broker := assertionIndex(t, l.Assertions, "Broker independently recorded")
	l.Assertions[broker].SelectionLogID = newLogID

	text, page := renderBoth(t, l)
	for format, out := range map[string]string{"text": text, "html": page} {
		for _, v := range []string{newRequester, newLogID} {
			if !strings.Contains(out, v) {
				t.Errorf("%s report does not show the new value %q", format, v)
			}
		}
		for _, v := range []string{fixtureReqID, "sel-01JZ8Q"} {
			if strings.Contains(out, textEscaper.Replace(v)) || strings.Contains(out, v) {
				t.Errorf("%s report still shows the replaced value %q", format, v)
			}
		}
	}
}

// The agent row names the attributed agent from its AgentID field, so the agent
// id is not stored a second time inside a sentence.
func TestRow_agentRowFollowsTheAgentID(t *testing.T) {
	t.Parallel()
	l := BuildLedger(newFixture(t).Sources)
	row := l.Rows[2]

	row.AgentID = "agent-replaced.example"
	if got := row.Event(); !strings.Contains(got, "the Exchange attributed it to agent-replaced.example") {
		t.Errorf("Event() = %q with a new AgentID", got)
	}
	text, page := renderBoth(t, Ledger{TransactionID: fixtureTx, TenantID: fixtureTenant, Rows: []Row{row}})
	for format, out := range map[string]string{"text": text, "html": page} {
		if !strings.Contains(out, "attributed it to agent-replaced.example") {
			t.Errorf("%s one-row report does not show the new agent:\n%s", format, out)
		}
	}

	row.AgentID = ""
	if got := row.Party(); got != "Agent (identity not reported by the Exchange)" {
		t.Errorf("Party() = %q with no AgentID", got)
	}
}

// A row with an Absence still names its party and states nothing else.
func TestRow_absenceRowsNameTheirPartyAndNothingElse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	goldenCase := goldenCases[1]
	if goldenCase.name != "sparse" {
		t.Fatalf("goldenCases[1] is %q, want sparse", goldenCase.name)
	}
	goldenCase.mutate(f)
	absent := 0
	for _, row := range BuildLedger(f.Sources).Rows {
		if row.Absence == "" {
			continue
		}
		absent++
		if row.Party() == "" {
			t.Errorf("%s: an absence row names no party", row.Step)
		}
		if row.Event() != "" || row.ReferenceID() != (Cell{}) || row.BackedBy() != (Cell{}) {
			t.Errorf("%s: an absence row states content", row.Step)
		}
	}
	if absent != 5 {
		t.Errorf("the sparse chain has %d absence rows, want 5", absent)
	}
}

func assertionIndex(t *testing.T, assertions []Assertion, prefix string) int {
	t.Helper()
	for i, a := range assertions {
		if strings.HasPrefix(a.Name, prefix) {
			return i
		}
	}
	t.Fatalf("no assertion named %q", prefix)
	return -1
}
