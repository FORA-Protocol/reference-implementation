package evidencechain

import (
	"strings"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 9, 17, 8, 30, 15, 0, time.UTC)

// textEscaper is what html/template does to a value in text context, so a
// test can look for a detail string containing quotes or a plus sign.
var textEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "+", "&#43;")

func renderFixtureHTML(t *testing.T, s Sources) string {
	t.Helper()
	var b strings.Builder
	if err := RenderHTML(&b, BuildLedger(s), fixedNow); err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	return b.String()
}

// The HTML report carries everything the terminal shows: both identifiers,
// every recorded step with its reference id and what backs it, every assertion
// by name, and the same one-line summary. Anything dropped here would make the
// saved report a weaker record than the terminal output it stands in for.
func TestRenderHTML_carriesTheWholeConsoleReport(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	l := BuildLedger(f.Sources)
	page := renderFixtureHTML(t, f.Sources)

	mustShow := func(values ...string) {
		for _, w := range values {
			if !strings.Contains(page, textEscaper.Replace(w)) {
				t.Errorf("report is missing %q", w)
			}
		}
	}
	mustShow(fixtureTx, fixtureTenant, Summarize(l.Assertions), "Verified: every checked assertion holds")
	for _, r := range l.Rows {
		mustShow(
			r.Party(),
			r.Step,
			r.Event(),
			r.ReferenceID().Label,
			r.ReferenceID().Value,
			r.BackedBy().Label,
			r.BackedBy().Value,
		)
	}
	for _, a := range l.Assertions {
		mustShow(a.Name, a.Detail())
	}
	if strings.Contains(page, ">Unchecked<") || strings.Contains(page, ">Failed<") {
		t.Error("an intact chain rendered a non-passing badge")
	}
}

// The signed URL is a live bearer capability until it expires, and the report
// is a file that gets attached to tickets and mailed around. Only its digest
// may appear.
func TestRenderHTML_neverCarriesTheSignedURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	html := renderFixtureHTML(t, f.Sources)
	if strings.Contains(html, fixtureSignedURL) || strings.Contains(html, "sig=deadbeef") {
		t.Error("the bearer signed URL leaked into the report")
	}
	if !strings.Contains(html, f.URLDigest[:16]) {
		t.Error("the URL digest, which is the join key, is missing")
	}
}

// The page must open from a file:// URL on a machine with no network: no
// script, stylesheet, font or image may be fetched from anywhere.
func TestRenderHTML_isSelfContained(t *testing.T) {
	t.Parallel()
	html := renderFixtureHTML(t, newFixture(t).Sources)
	for _, external := range []string{"<script", "<link", "@import", "url(", "src="} {
		if strings.Contains(html, external) {
			t.Errorf("report references an external asset via %q", external)
		}
	}
	if !strings.Contains(html, "<style>") {
		t.Error("styling is not embedded")
	}
}

// Every dynamic value comes from a database or a log line another party wrote,
// so it is untrusted markup. html/template must neutralise it.
func TestRenderHTML_escapesDynamicContent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	l := BuildLedger(f.Sources)
	payload := `<script>alert("x")</script>`
	l.TransactionID = payload
	l.Rows[0].OfferID = payload
	l.Assertions[0].Reason = payload

	var b strings.Builder
	if err := RenderHTML(&b, l, fixedNow); err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	html := b.String()
	if strings.Contains(html, payload) {
		t.Fatal("raw markup from a dynamic value reached the page")
	}
	if n := strings.Count(html, "&lt;script&gt;"); n < 3 {
		t.Errorf("expected the payload escaped at 3 sites, found %d", n)
	}
}

// A leg that was not read is rendered as a gap with its reason, and the
// assertions that needed it are marked unchecked, never failed. No callout is
// shown for it: the summary line says how many could not be checked, and only a
// failure or a fully verified chain takes a callout.
func TestRenderHTML_incompleteEvidenceIsIncompleteNotFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.Sources
	s.Selection = nil
	s.SelectionAbsence = "not read: no Broker database URL configured"
	html := renderFixtureHTML(t, s)

	if !strings.Contains(html, `<td class="absence" colspan="3">— not read: no Broker database URL configured</td>`) {
		t.Error("the missing Broker leg is not rendered as a gap with its reason")
	}
	if !strings.Contains(html, `class="badge badge-unchecked">Unchecked<`) {
		t.Error("an assertion that needed the missing leg is not marked unchecked")
	}
	if strings.Contains(html, `class="badge badge-failed"`) {
		t.Error("a missing source was rendered as a failed check")
	}
	if strings.Contains(html, `class="aside`) {
		t.Error("an incomplete chain is shown with a callout")
	}
	if !strings.Contains(html, `<p class="summary">`) || !strings.Contains(html, "could not be checked") {
		t.Error("the summary line does not say what could not be checked")
	}
}

// A forged row produces a failed badge and a danger callout that names the
// count; the failed assertion keeps its detail so the operator sees what did
// not line up.
func TestRenderHTML_failedAssertionIsMarkedAndCounted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.Sources.Evidence.OfferSig = strings.Repeat("00", 64)
	html := renderFixtureHTML(t, f.Sources)

	if !strings.Contains(html, `class="badge badge-failed">Failed<`) {
		t.Error("the forged signature is not marked failed")
	}
	if !strings.Contains(html, `class="aside aside-danger"`) || !strings.Contains(html, " FAILED") {
		t.Error("the summary callout does not report the failure")
	}
}

func renderPage(t *testing.T, l Ledger, p Page) string {
	t.Helper()
	var b strings.Builder
	if err := RenderPage(&b, l, fixedNow, p); err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return b.String()
}

// Markers of the report's parts, so a test can say which parts a page holds.
var reportParts = map[string]string{
	"ids":        `<dl class="ids">`,
	"callout":    `role="status"`,
	"table":      "<table>",
	"assertions": `<ol class="assertions">`,
	"footer":     "<footer>",
}

func mustLack(t *testing.T, page string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(page, reportParts[p]) {
			t.Errorf("the page renders the %s", p)
		}
	}
}

// The form is the page's, never the CLI file's, and it comes back with the id
// the visitor asked for.
func TestRenderPage_formIsPrefilledAndOnlyOnRequest(t *testing.T) {
	t.Parallel()
	l := BuildLedger(newFixture(t).Sources)
	const form = `<form class="lookup" method="get">`
	page := renderPage(t, l, Page{})
	if strings.Contains(page, form) || strings.Contains(page, "<input") {
		t.Error("a report without Form renders the form")
	}
	if !strings.Contains(page, reportParts["ids"]) || !strings.Contains(page, "<code>"+fixtureTenant+"</code>") {
		t.Error("a report without Form lacks the transaction and tenant ids")
	}
	page = renderPage(t, l, Page{Form: true})
	// The form holds the transaction id, and the page does not name the tenant.
	mustLack(t, page, "ids")
	if strings.Contains(page, "<dt>Tenant</dt>") || strings.Contains(page, "<code>"+fixtureTenant+"</code>") {
		t.Error("a report with Form shows the tenant")
	}
	if !strings.Contains(page, form) || !strings.Contains(page, `name="tx" type="text" value="`+fixtureTx+`"`) {
		t.Error("the form is missing or not prefilled with the transaction id")
	}
	if !strings.Contains(page, "Show evidence</button>") {
		t.Error("the form has no submit button")
	}
	if !strings.Contains(page, reportParts["table"]) {
		t.Error("the form replaced the report")
	}
}

func TestRenderPage_noticeIsAboveTheChainTable(t *testing.T) {
	t.Parallel()
	const notice = "The delivery leg is not read on this page."
	page := renderPage(t, BuildLedger(newFixture(t).Sources), Page{Notice: notice})
	at, table := strings.Index(page, notice), strings.Index(page, reportParts["table"])
	if at < 0 || table < 0 || at > table || at < strings.Index(page, "<h2>Chain</h2>") {
		t.Errorf("the notice is not directly above the chain table (notice at %d, table at %d)", at, table)
	}
}

// An error page says what went wrong and nothing else: the footer's sentence
// about re-verified signatures would be false on it.
func TestRenderPage_errorPageHasNoReport(t *testing.T) {
	t.Parallel()
	l := Ledger{TransactionID: "not-a-uuid"}
	page := renderPage(t, l, Page{Form: true, Error: `The id <b>"x"</b> is not a UUID`})
	if !strings.Contains(page, `class="aside aside-danger" role="alert"`) {
		t.Error("the error is not in a danger aside")
	}
	if !strings.Contains(page, "&lt;b&gt;&#34;x&#34;&lt;/b&gt;") || strings.Contains(page, "<b>") {
		t.Error("the error text was not escaped")
	}
	if !strings.Contains(page, `value="not-a-uuid"`) {
		t.Error("the form on the error page is not prefilled")
	}
	mustLack(t, page, "ids", "callout", "table", "assertions", "footer")
	// The error page of a full ledger is still an error page.
	page = renderPage(t, BuildLedger(newFixture(t).Sources), Page{Error: "unavailable"})
	mustLack(t, page, "ids", "callout", "table", "assertions", "footer")
}

// A bare visit has no ledger. It must not render an empty report, which would
// read "Verified" over "0 of 0 checked assertions hold".
func TestRenderPage_formOnlyPageInvitesAnID(t *testing.T) {
	t.Parallel()
	page := renderPage(t, Ledger{}, Page{Form: true})
	if !strings.Contains(page, `<form class="lookup"`) || !strings.Contains(page, "Paste the transaction id") {
		t.Error("the form-only page lacks the form or the invitation")
	}
	mustLack(t, page, "ids", "callout", "table", "assertions", "footer")
	for _, s := range []string{"Verified", "0 of 0", "<title>FORA evidence chain — "} {
		if strings.Contains(page, s) {
			t.Errorf("the form-only page shows %q", s)
		}
	}
	if !strings.Contains(page, "<title>FORA evidence chain</title>") {
		t.Error("the form-only page has the wrong title")
	}
}

func TestRenderPage_withTheFormIsStillSelfContained(t *testing.T) {
	t.Parallel()
	page := renderPage(t, BuildLedger(newFixture(t).Sources), Page{Form: true, Notice: "n"})
	for _, external := range []string{"<script", "<link", "@import", "url(", "src="} {
		if strings.Contains(page, external) {
			t.Errorf("page references an external asset via %q", external)
		}
	}
}
