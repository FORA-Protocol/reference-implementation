package main

import (
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview/evidenceviewtest"
)

// These tests stand an httptest server in for the Exchange admin plane and
// drive the real evidence client against it. The client against the real
// admin handler is proven in the Exchange transport's integration tests; the
// Broker leg against a real database is in serve_integration_test.go.

// pageTx is the transaction id the page tests use: the page accepts only a
// UUID, and the shared fixture's id is not one.
const pageTx = "4f0c2a1e-7b3d-4c5e-9a6f-0123456789ab"

// pageFixture is the shared fixture with the two unsigned values the page
// needs changed: a UUID transaction id, and an evidence date a minute from now,
// because the Broker lookup is bounded by that date and a seeded selection is
// stamped with the database's clock. Both signatures still verify.
func pageFixture(t *testing.T) *evidenceviewtest.Fixture {
	t.Helper()
	f := evidenceviewtest.New(t)
	f.Evidence.TransactionID = pageTx
	f.Evidence.CreatedAt = time.Now().Add(time.Minute)
	return f
}

// adminStub answers the evidence route the way the admin plane does.
func adminStub(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

func serveEvidence(t *testing.T, f *evidenceviewtest.Fixture) http.HandlerFunc {
	t.Helper()
	body, err := json.Marshal(f.Response())
	if err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

func pageServer(t *testing.T, adminURL string, broker brokerLeg) *httptest.Server {
	t.Helper()
	cfg := Config{AdminURL: adminURL, Timeout: 10 * time.Second}
	ts := httptest.NewServer(newServer(cfg, broker, slog.New(slog.DiscardHandler)).routes())
	t.Cleanup(ts.Close)
	return ts
}

func noBroker() brokerLeg { return brokerLeg{absence: noBrokerDSN} }

func fetchPage(t *testing.T, method, target string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read page: %v", err)
	}
	return resp.StatusCode, string(body)
}

func pageFor(base, tx string) string { return base + "/?tx=" + url.QueryEscape(tx) }

// leaks names what an error page must never show a visitor.
func checkNoLeak(t *testing.T, page string, internal ...string) {
	t.Helper()
	for _, s := range append(internal, "goroutine", "dial tcp", "127.0.0.1", "postgres") {
		if strings.Contains(page, s) {
			t.Errorf("the page shows %q", s)
		}
	}
}

func TestServe_bareVisitShowsTheForm(t *testing.T) {
	t.Parallel()
	ts := pageServer(t, "http://127.0.0.1:1", noBroker())
	status, page := fetchPage(t, http.MethodGet, ts.URL+"/")
	if status != http.StatusOK || !strings.Contains(page, `<form class="lookup"`) || !strings.Contains(page, `name="tx"`) {
		t.Errorf("GET / = %d without the form:\n%s", status, page)
	}
	if strings.Contains(page, "<table>") {
		t.Error("the bare visit renders a chain table")
	}
}

func TestServe_anIDThatIsNotAUUIDIsABadRequest(t *testing.T) {
	t.Parallel()
	admin := adminStub(t, func(http.ResponseWriter, *http.Request) {
		t.Error("the admin plane was called for an id that is not a UUID")
	})
	ts := pageServer(t, admin.URL, noBroker())
	for _, tx := range []string{"", "   ", "not-a-uuid", "../ops?tx=1"} {
		status, page := fetchPage(t, http.MethodGet, pageFor(ts.URL, tx))
		if status != http.StatusBadRequest || !strings.Contains(page, errNotUUID) ||
			!strings.Contains(page, "aside-danger") {
			t.Errorf("tx %q: status %d, page lacks the error aside", tx, status)
		}
		checkNoLeak(t, page, admin.URL)
	}
}

func TestServe_unknownTransactionSaysThereIsNoEvidence(t *testing.T) {
	t.Parallel()
	admin := adminStub(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no evidence for that transaction", http.StatusNotFound)
	})
	status, page := fetchPage(t, http.MethodGet, pageFor(pageServer(t, admin.URL, noBroker()).URL, pageTx))
	want := "The Exchange has no evidence for that transaction id."
	if status != http.StatusNotFound || !strings.Contains(page, want) {
		t.Errorf("status %d, page lacks %q", status, want)
	}
	if strings.Contains(page, "404 Not Found") {
		t.Error("the page repeats the Exchange's status line")
	}
	if !strings.Contains(page, `value="`+pageTx+`"`) {
		t.Error("the error page does not prefill the form")
	}
	checkNoLeak(t, page, admin.URL)
}

func TestServe_anotherExchangeStatusIsABadGateway(t *testing.T) {
	t.Parallel()
	admin := adminStub(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "transaction evidence unavailable", http.StatusInternalServerError)
	})
	status, page := fetchPage(t, http.MethodGet, pageFor(pageServer(t, admin.URL, noBroker()).URL, pageTx))
	if status != http.StatusBadGateway ||
		!strings.Contains(page, "500 Internal Server Error: transaction evidence unavailable") {
		t.Errorf("status %d, page lacks the Exchange's status and reason", status)
	}
	checkNoLeak(t, page, admin.URL)
}

func TestServe_unreachableExchangeIsABadGateway(t *testing.T) {
	t.Parallel()
	admin := httptest.NewServer(http.NotFoundHandler())
	adminURL := admin.URL
	admin.Close()
	status, page := fetchPage(t, http.MethodGet, pageFor(pageServer(t, adminURL, noBroker()).URL, pageTx))
	if status != http.StatusBadGateway || !strings.Contains(page, errUnreachable) {
		t.Errorf("status %d, page lacks %q", status, errUnreachable)
	}
	checkNoLeak(t, page, adminURL, strings.TrimPrefix(adminURL, "http://"))
}

// The page renders the same chain as the CLI, every chain identifier in full.
// The signed URL is not in the evidence, so neither renders it. The page does
// not show the tenant, and the transaction id is in the form.
func TestServe_aKnownTransactionRendersTheFullChain(t *testing.T) {
	t.Parallel()
	f := pageFixture(t)
	admin := adminStub(t, serveEvidence(t, f))
	status, page := fetchPage(t, http.MethodGet, pageFor(pageServer(t, admin.URL, noBroker()).URL, pageTx))
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, page)
	}
	for _, want := range []string{
		`value="` + pageTx + `"`,
		html.EscapeString(evidenceviewtest.OfferID), html.EscapeString(evidenceviewtest.RequesterID),
		evidenceviewtest.AgentHost, html.EscapeString(evidenceviewtest.Idempotency + ":" + evidenceviewtest.OfferID),
		html.EscapeString(deliveryNotice), html.EscapeString(pageDeliveryAbsence),
		`badge-unchecked">Unchecked</span>` + "\n" + `<span class="assertion-name">Delivered URL`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// The fixture's offer id contains the tenant's name, so the check is for the
	// tenant as a value of its own.
	checkNoLeak(t, page, evidenceviewtest.SignedURL, admin.URL,
		`<dl class="ids">`, "<dt>Tenant</dt>", "<code>"+evidenceviewtest.Tenant+"</code>")
}

// Four renders may run at once; a fifth is turned away rather than queued.
func TestServe_aFifthConcurrentRenderIsTurnedAway(t *testing.T) {
	t.Parallel()
	arrived, release := make(chan struct{}, maxInFlight), make(chan struct{})
	answer := serveEvidence(t, pageFixture(t))
	admin := adminStub(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		answer(w, r)
	})
	ts := pageServer(t, admin.URL, noBroker())

	var wg sync.WaitGroup
	statuses := make([]int, maxInFlight)
	for i := range maxInFlight {
		wg.Go(func() { statuses[i], _ = fetchPage(t, http.MethodGet, pageFor(ts.URL, pageTx)) })
	}
	for range maxInFlight {
		<-arrived
	}
	status, page := fetchPage(t, http.MethodGet, pageFor(ts.URL, pageTx))
	if status != http.StatusServiceUnavailable || !strings.Contains(page, errBusy) {
		t.Errorf("the fifth render answered %d", status)
	}
	close(release)
	wg.Wait()
	for i, s := range statuses {
		if s != http.StatusOK {
			t.Errorf("render %d answered %d", i, s)
		}
	}
}

func TestServe_routes(t *testing.T) {
	t.Parallel()
	ts := pageServer(t, "http://127.0.0.1:1", noBroker())
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/ops/transaction-evidence", http.StatusNotFound},
		{http.MethodPost, "/", http.StatusMethodNotAllowed},
	} {
		if got, _ := fetchPage(t, c.method, ts.URL+c.path); got != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, got, c.want)
		}
	}
}

// The page refuses every setting it would silently ignore.
func TestValidate_serveModeRefusesTheCLIsSettings(t *testing.T) {
	t.Parallel()
	ok := Config{Listen: ":8086", AdminURL: "http://exchange:8082", Output: Output{Format: formatText, Open: true}}
	if err := validate(ok); err != nil {
		t.Fatalf("a listen address and an admin URL should be enough: %v", err)
	}
	cases := map[string]func(*Config){
		"no admin URL": func(c *Config) { c.AdminURL = "" },
		"-tx":          func(c *Config) { c.TransactionID = pageTx },
		"-format html": func(c *Config) { c.Output.Format = formatHTML },
		"-output":      func(c *Config) { c.Output.Path = "r.html" },
		"-open=false":  func(c *Config) { c.Output.Open = false },
	}
	for name, change := range cases {
		cfg := ok
		change(&cfg)
		if err := validate(cfg); err == nil {
			t.Errorf("%s was accepted in serve mode", name)
		}
	}
}
