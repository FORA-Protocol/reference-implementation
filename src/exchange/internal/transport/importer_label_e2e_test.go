//go:build integration

package transport_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/catalogfeed"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/catalogid"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
)

// What a manual push carries on the wire: fora-ingest's own pipeline never
// labels its pushes as the automatic import's, and every push of one run
// carries that run's one request id. It runs against the real Exchange through
// the rig's verdictProxy, which forwards every push with its headers cloned and
// its trailers dropped, and records the headers each push carried. The
// automatic import's label and request id are checked on the e2e stack
// (tests/e2e/harness/obligations/test_importer_seats.py).
// Whose row a pushed page is (catalog.auto_imported) has no public read, so it
// is read through the importer's own repository port (storedPage).

// pushRecorder records the request headers of every push a verdictProxy
// forwards.
type pushRecorder struct {
	mu      sync.Mutex
	headers []http.Header
}

// hook is the verdictProxy hook: it records and lets every push through.
func (p *pushRecorder) hook(_ int, _ http.ResponseWriter, req *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.headers = append(p.headers, req.Header.Clone())
	return false
}

// seen returns the headers recorded so far, one set per forwarded push.
func (p *pushRecorder) seen() []http.Header {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]http.Header(nil), p.headers...)
}

// wantOneRequestID checks that every push carried exactly one X-Request-ID and
// that all of them carried the same one, and returns it.
func wantOneRequestID(t *testing.T, pushes []http.Header) string {
	t.Helper()
	if len(pushes) == 0 {
		t.Fatal("no push reached the proxy")
	}
	var id string
	for i, h := range pushes {
		got := h.Values(reqctx.HeaderRequestID)
		if len(got) != 1 || got[0] == "" {
			t.Fatalf("push %d carried %s %q; want exactly one", i+1, reqctx.HeaderRequestID, got)
		}
		if i == 0 {
			id = got[0]
		} else if got[0] != id {
			t.Fatalf("push %d carried %s %q and push 1 %q; want one id for the whole run",
				i+1, reqctx.HeaderRequestID, got[0], id)
		}
	}
	return id
}

// TestIngest_NeverLabelsItsPushes: fora-ingest's own pipeline pushes pages by
// hand with the same contributor key the import signs with, and none of its
// pushes carries the label, so the Exchange records its pages as someone
// else's than the import's. The key is not what tells the two apart; the label
// is.
func TestIngest_NeverLabelsItsPushes(t *testing.T) {
	r := newImportRig(t, nil)
	var pushes pushRecorder
	dial := r.frontURL(pushes.hook)
	paths := []string{"/news/by-hand-a", "/news/by-hand-b"}

	r.pushManual(dial, handRecord(paths[0]), handRecord(paths[1]))
	seen := pushes.seen()
	if len(seen) == 0 {
		t.Fatal("the manual push never reached the proxy")
	}
	for i, h := range seen {
		if label := h.Values(catalogid.SourceHeader); len(label) != 0 {
			t.Errorf("manual push %d carried %s %q; it must carry none", i+1, catalogid.SourceHeader, label)
		}
	}
	for _, path := range paths {
		if storedPage(t, r.h, "https://"+importDomain+path).AutoImported {
			t.Errorf("%s, pushed by hand, is recorded as the import's", path)
		}
	}
}

// TestIngest_OneRequestIDPerRun: every submission of one fora-ingest run
// carries the same request id, so the Exchange's log lines for the run share
// it; and a run whose context already carries an id sends that one.
func TestIngest_OneRequestIDPerRun(t *testing.T) {
	r := newImportRig(t, nil)
	bound, err := ingest.EntriesPerSubmission()
	if err != nil {
		t.Fatal(err)
	}
	records := make([]catalogfeed.Record, 0, 300)
	for i := range 300 {
		records = append(records, handRecord(fmt.Sprintf("/news/by-hand-%03d", i)))
	}
	wantPushes := (len(records) + bound - 1) / bound

	var fresh pushRecorder
	r.pushManual(r.frontURL(fresh.hook), records...)
	if got := fresh.seen(); len(got) != wantPushes {
		t.Fatalf("the run made %d pushes, want %d", len(got), wantPushes)
	}
	wantOneRequestID(t, fresh.seen())

	const given = "ingest-run-under-test"
	var kept pushRecorder
	r.pushManualWith(reqctx.WithID(r.h.ctx, given), r.frontURL(kept.hook), records...)
	if id := wantOneRequestID(t, kept.seen()); id != given {
		t.Fatalf("a run whose context carries %q sent %q", given, id)
	}
}
