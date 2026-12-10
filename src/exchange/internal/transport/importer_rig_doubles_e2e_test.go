//go:build integration

package transport_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/catalogfeed"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk/sitemaptest"
)

// The importer rig's test doubles and record builders: the pages and hand-pushed
// records a scenario lists, the sitemap origin, the fetch recorder the rig reads
// the walk's requests from, and the proxy that answers for the Exchange.

// sitePages renders n page URLs under the site's /news/ section.
func sitePages(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("https://%s/news/story-%03d", importDomain, i))
	}
	return out
}

// handRate is what a page pushed by hand charges: another price, currency and
// unit than the listing's licensing produces, so an offer shows at a glance
// which of the two a page carries.
const handRate = "0.3"

// handTitle is the title of a page pushed by hand.
const handTitle = "Pushed by hand"

// handRecord is a page on the listed site as someone pushes it by hand: its
// own terms, a title, and metadata an offer shows.
func handRecord(path string) catalogfeed.Record {
	return catalogfeed.Record{
		Domain: importDomain, Path: path, Title: handTitle,
		Terms: []catalogfeed.Term{{
			Semantics: "enumerated", Functions: []string{"search"},
			Pricing: &catalogfeed.Pricing{Model: "per_unit", Unit: "accesses", Rate: handRate, Currency: "USD"},
		}},
		ContentHash: "sha256:abc", HashMethod: "sha256",
		Ext: json.RawMessage(`{"desk":"science"}`),
	}
}

// sitemapOrigin is a sitemaptest.Origin serving one sitemap document, or a
// failure, at /sitemap.xml.
type sitemapOrigin struct{ *sitemaptest.Origin }

const sitemapPath = "/sitemap.xml"

func newSitemapOrigin(t *testing.T) *sitemapOrigin {
	t.Helper()
	return &sitemapOrigin{sitemaptest.NewOrigin(t)}
}

func (o *sitemapOrigin) url() string { return o.URL + sitemapPath }

func (o *sitemapOrigin) serve(body string) { o.Doc(sitemapPath, body) }

func (o *sitemapOrigin) fail(status int) { o.Fail(sitemapPath, status) }

// recordingDoer wraps the guarded walker client and keeps every address it was
// asked for, so a test can prove the importer never requested an article.
type recordingDoer struct {
	next sitemapwalk.HTTPDoer
	mu   sync.Mutex
	urls []string
}

func (d *recordingDoer) Do(req *http.Request) (*http.Response, error) {
	d.mu.Lock()
	d.urls = append(d.urls, req.URL.String())
	d.mu.Unlock()
	return d.next.Do(req)
}

func (d *recordingDoer) requested() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.urls...)
}

// verdictProxy sits between the importer's catalog client and the Exchange,
// forwarding every push and letting a test act on the n-th one: revoke the
// contributor before it is forwarded, or hold it past the listing deadline.
// hook returns true when it answered the request itself.
type verdictProxy struct {
	*httptest.Server
	calls atomic.Int32
}

func newVerdictProxy(
	t *testing.T,
	upstream string,
	hook func(n int, w http.ResponseWriter, r *http.Request) bool,
) *verdictProxy {
	t.Helper()
	p := &verdictProxy{}
	forward := forwardWithoutTrailers(upstream)
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(p.calls.Add(1))
		if hook != nil && hook(n, w, r) {
			return
		}
		forward(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}
