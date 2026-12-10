//go:build integration

package main

import (
	"context"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// The page's Broker leg against the real database: the selection is seeded
// through the production repository, the page reads it through the one pool
// the server was given, and two sequential requests both find it. The admin
// plane is the httptest stand-in, serving the shared fixture whose agent and
// offer id match the seeded row.
func TestServe_brokerLegReadsTheSeededSelectionThroughOnePool(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	seedSelection(t, ctx, dsn)

	admin := adminStub(t, serveEvidence(t, pageFixture(t)))
	ts := pageServer(t, admin.URL, testBrokerLeg(t, ctx, dsn))
	for i := range 2 {
		status, page := fetchPage(t, http.MethodGet, pageFor(ts.URL, pageTx))
		if status != http.StatusOK {
			t.Fatalf("request %d answered %d", i, status)
		}
		for _, want := range []string{
			"selection sel-direct-execute recorded",
			"ancient greek philosophy",
			`badge-held">Holds</span>` + "\n" + `<span class="assertion-name">Broker independently recorded`,
			`badge-held">Holds</span>` + "\n" + `<span class="assertion-name">Broker&#39;s agent`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("request %d: the page lacks %q", i, want)
			}
		}
	}
}

// A failed Broker query is logged and the page shows a fixed sentence: a pgx
// error can name the database host and user. The CLI leg shows the operator
// the error itself. The pool is closed before the request, so the real
// repository returns a real error.
func TestServe_brokerQueryErrorIsAFixedSentenceOnThePage(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	leg, pool := openBrokerLeg(ctx, Config{BrokerDBURL: dsn, BrokerWindow: time.Hour}, slog.New(slog.DiscardHandler))
	if pool == nil {
		t.Fatalf("broker leg not opened: %s", leg.absence)
	}
	pool.Close()

	admin := adminStub(t, serveEvidence(t, pageFixture(t)))
	status, page := fetchPage(t, http.MethodGet, pageFor(pageServer(t, admin.URL, leg).URL, pageTx))
	if status != http.StatusOK || !strings.Contains(page, html.EscapeString(brokerReadFailed)) {
		t.Errorf("status %d, the page lacks the fixed Broker sentence", status)
	}
	if strings.Contains(page, "closed pool") {
		t.Error("the page shows the driver's error")
	}
	checkNoLeak(t, page, dsn)

	cli := leg
	cli.log = nil
	_, _, err := fetchSelection(ctx, cli, pageFixture(t).Evidence, pageFixture(t).Transaction)
	if err == nil || !strings.HasPrefix(cli.readFailure(err), "not read: ") || cli.readFailure(err) == brokerReadFailed {
		t.Errorf("the CLI leg does not show the operator the error: %v", err)
	}
}
