// Package sitemaptest holds the sitemap fixtures more than one suite
// arranges: the two document builders, an origin that serves documents by
// path and counts what was fetched, and the client that reads it. The
// walker's own tests, the importer's end-to-end scenarios and the import job's
// run tests all read sitemaps from it, so a change to what a sitemap looks
// like reaches every suite at once.
package sitemaptest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk"
)

// LoopbackClient is the production sitemap client under timeout with only its
// transport swapped, so it reaches an Origin on loopback over plain http or
// https. The guarded transport it replaces refuses both. The client keeps its
// timeout and its refusal to follow a redirect, so a suite reading through it
// drives the production client's own policy.
func LoopbackClient(tb testing.TB, timeout time.Duration) *http.Client {
	tb.Helper()
	return testutil.LoopbackClient(tb, sitemapwalk.NewClient(timeout))
}

// Urlset renders a sitemap URL set listing the pages.
func Urlset(locs ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, l := range locs {
		fmt.Fprintf(&b, "<url><loc>%s</loc></url>", l)
	}
	b.WriteString("</urlset>")
	return b.String()
}

// Index renders a sitemap index naming the child sitemaps.
func Index(locs ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, l := range locs {
		fmt.Fprintf(&b, "<sitemap><loc>%s</loc></sitemap>", l)
	}
	b.WriteString("</sitemapindex>")
	return b.String()
}

// Origin is a sitemap server: a handler per path, and a hit count per path so
// a test can prove what was and was not fetched. A path with no handler is a
// 404.
type Origin struct {
	*httptest.Server
	mu   sync.Mutex
	docs map[string]http.HandlerFunc
	hits map[string]int
}

// NewOrigin starts an origin over plain http, closed when the test ends.
func NewOrigin(tb testing.TB) *Origin {
	tb.Helper()
	return startOrigin(tb, httptest.NewServer)
}

// NewTLSOrigin starts an origin over https, closed when the test ends. A test of
// the address guard reads from one: the scheme guard lets https through, so the
// address guard is the only thing left that can refuse the loopback dial.
func NewTLSOrigin(tb testing.TB) *Origin {
	tb.Helper()
	return startOrigin(tb, httptest.NewTLSServer)
}

// startOrigin serves the origin's paths through the server start builds.
func startOrigin(tb testing.TB, start func(http.Handler) *httptest.Server) *Origin {
	tb.Helper()
	o := &Origin{docs: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	o.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.hits[r.URL.Path]++
		h, ok := o.docs[r.URL.Path]
		o.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	tb.Cleanup(o.Close)
	return o
}

// Handle serves path through h and returns the absolute URL. Handling a path
// again replaces the handler, so a scenario changes what an origin answers
// between two runs.
func (o *Origin) Handle(path string, h http.HandlerFunc) string {
	o.mu.Lock()
	o.docs[path] = h
	o.mu.Unlock()
	return o.URL + path
}

// Doc serves body at path as XML and returns the absolute URL.
func (o *Origin) Doc(path, body string) string {
	return o.Handle(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(body))
	})
}

// Fail answers path with status and an empty body.
func (o *Origin) Fail(path string, status int) string {
	return o.Handle(path, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	})
}

// Hits is how many times path was requested.
func (o *Origin) Hits(path string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hits[path]
}
