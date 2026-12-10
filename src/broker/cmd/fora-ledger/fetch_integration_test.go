//go:build integration

package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the database/sql "pgx" driver used by testcontainers Snapshot/Restore

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	brokerdb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// sharedPG is the package's single migrated Broker Postgres, reset per test.
var sharedPG *sharedb.SharedPostgres

func TestMain(m *testing.M) {
	os.Exit(testutil.RunIntegrationMain(
		m, brokerdb.Migrations, brokerdb.MigrationsDir, brokerdb.MigrationsTable,
		func(pg *sharedb.SharedPostgres) { sharedPG = pg },
	))
}

// The selection lookup is exercised against a real Broker database, through
// fetchSelection and then the identity assertion, so a lookup keyed on the
// wrong value fails here and not only in the assertion.
//
// The selection row is arranged through the production SelectionLogRepo. The
// Broker has no public write surface for its selection audit other than a full
// Resolve, and fetchSelection itself reads through the same repository, so the
// write and the read cross the same layer.
func TestFetchSelection_directExecuteWithUnrelatedDomainFindsTheBrokerRow(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	seedSelection(t, ctx, dsn)

	// A direct execute: Requester.domain is not checked against the caller, so
	// it names some other host. The transaction's agent_id is the agent. The
	// acceptance is not signed here: the lookup and the identity check read
	// neither the signature nor the canonical bytes.
	e, tx := lookupEvidence(seededAgent)
	e.RequesterDomain = "unrelated.example"

	sel, absence, err := fetchSelection(ctx, testBrokerLeg(t, ctx, dsn), e, tx)
	if err != nil {
		t.Fatalf("fetchSelection: %v", err)
	}
	if sel == nil {
		t.Fatalf("selection not found: %s", absence)
	}
	if sel.AgentID != seededAgent || !slices.Contains(sel.CandidateOfferIDs, seededOfferID) {
		t.Errorf("found the wrong selection: %+v", sel)
	}
	sources := evidencechain.Sources{Evidence: e, Transaction: tx, Selection: sel, SelectionAbsence: absence}
	a, ok := assertionNamed(evidencechain.BuildAssertions(sources), "Broker's agent")
	if !ok {
		t.Fatal("no identity assertion in the chain")
	}
	if !a.OK {
		t.Errorf("identity check on the fetched row: %s", a.Detail())
	}
}

// Without the transaction's agent_id there is nothing trustworthy to look up by,
// so the lookup is reported as not read, even though a requester field would
// have matched the row.
func TestFetchSelection_absentAgentIDIsNotRead(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	seedSelection(t, ctx, dsn)

	e, tx := lookupEvidence("")
	e.RequesterDomain = seededAgent

	sel, absence, err := fetchSelection(ctx, testBrokerLeg(t, ctx, dsn), e, tx)
	if err != nil {
		t.Fatalf("fetchSelection: %v", err)
	}
	if sel != nil {
		t.Fatalf("selection was looked up without a transaction agent_id: %+v", sel)
	}
	if absence != evidencechain.NoTransactionAgent {
		t.Errorf("absence = %q, want %q", absence, evidencechain.NoTransactionAgent)
	}
}

// The no-row sentence names the offer and the agent without their values: the
// sentence is fixed text, and the values appear in the rows above it.
func TestFetchSelection_noRowSentenceCarriesNoIdentifier(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	seedSelection(t, ctx, dsn)

	e, tx := lookupEvidence(seededAgent)
	e.OfferID = "urn:fora:res:stoa-press:never-offered"
	sel, absence, err := fetchSelection(ctx, testBrokerLeg(t, ctx, dsn), e, tx)
	if err != nil || sel != nil {
		t.Fatalf("fetchSelection = %+v, %v; want no row and no error", sel, err)
	}
	if !strings.Contains(absence, "this offer to this agent") ||
		strings.Contains(absence, e.OfferID) || strings.Contains(absence, seededAgent) {
		t.Errorf("absence = %q", absence)
	}
}

const (
	seededAgent   = "agents.example"
	seededOfferID = "urn:fora:res:stoa-press:article-4711"
)

// lookupEvidence holds only what fetchSelection reads: the offer id, the write
// time that bounds the search (a minute ahead, so the seeded row is before it),
// and the agent the Exchange attributed the transaction to.
func lookupEvidence(agent string) (*evidenceview.Evidence, *evidenceview.TransactionState) {
	return &evidenceview.Evidence{OfferID: seededOfferID, CreatedAt: time.Now().Add(time.Minute)},
		&evidenceview.TransactionState{AgentID: agent}
}

// testBrokerLeg opens the routing leg the way both modes do, over one pool
// that lives as long as the test.
func testBrokerLeg(t *testing.T, ctx context.Context, dsn string) brokerLeg {
	t.Helper()
	leg, pool := openBrokerLeg(ctx, Config{BrokerDBURL: dsn, BrokerWindow: time.Hour}, nil)
	if pool == nil {
		t.Fatalf("broker leg not opened: %s", leg.absence)
	}
	t.Cleanup(pool.Close)
	return leg
}

func assertionNamed(assertions []evidencechain.Assertion, prefix string) (evidencechain.Assertion, bool) {
	for _, a := range assertions {
		if strings.HasPrefix(a.Name, prefix) {
			return a, true
		}
	}
	return evidencechain.Assertion{}, false
}

func seedSelection(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	pool := sharedb.OpenForTest(t, ctx, dsn)
	err := repo.NewSelectionLogRepo(pool).RecordSelection(ctx, repo.SelectionLogEntry{
		LogID:           "sel-direct-execute",
		RequestID:       "req-direct-execute",
		AgentID:         seededAgent,
		Query:           "ancient greek philosophy",
		CandidateOffers: []repo.CandidateInfo{{OfferID: seededOfferID, ExchangeID: "exchange.example"}},
		Rationale:       map[string]any{"outcome": "discovered"},
	})
	if err != nil {
		t.Fatalf("seed selection: %v", err)
	}
}
