package evidencechain

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"time"
)

//go:embed report.html.tmpl
var reportTemplate string

// report is the template's view of a Ledger: the ledger itself, the counts
// the summary callout keys its colour and wording on, and the page parts.
type report struct {
	Ledger
	Page
	Tally     Tally
	Summary   string
	Generated string
}

// Page holds the optional parts the public page adds around a report. The
// zero Page is the report alone, which is what the CLI writes to a file.
//
// The template renders one of three states. With Error it shows the error in
// place of the report. Without Error, a ledger with rows renders as the
// report, with Notice above the chain table. Without either, as for a bare
// visit to the page, it shows the form and an invitation to use it. Form adds
// the lookup form, prefilled with the ledger's transaction id, to any state.
// A report with the form leaves out the block of ids: the form already shows
// the transaction id, and the public page does not show the tenant.
type Page struct {
	Form   bool
	Notice string
	Error  string
}

// RenderHTML writes the same chain and assertions Render prints, as one
// self-contained page: the styling is inline, nothing is fetched, and every
// dynamic value passes through html/template's contextual escaping.
func RenderHTML(w io.Writer, l Ledger, now time.Time) error {
	return RenderPage(w, l, now, Page{})
}

// RenderPage writes the report with the page parts p asks for.
func RenderPage(w io.Writer, l Ledger, now time.Time, p Page) error {
	tmpl, err := template.New("report").Parse(reportTemplate)
	if err != nil {
		return fmt.Errorf("parse report template: %w", err)
	}
	return tmpl.Execute(w, report{
		Ledger:    l,
		Page:      p,
		Tally:     TallyOf(l.Assertions),
		Summary:   Summarize(l.Assertions),
		Generated: now.UTC().Format(stampLayout),
	})
}
