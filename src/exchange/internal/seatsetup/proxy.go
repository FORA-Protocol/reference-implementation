package seatsetup

import (
	"fmt"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// proxyPath is the seat's site file, which the proxy imports.
func (r *runner) proxyPath(tenantID string) string { return r.seatPath("proxy", tenantID+".caddy") }

// proxySite is the seat's site file: its Exchange block and its console block,
// in the shape of the deployment template's own blocks. A seat that uses the
// deployment's shared terms, because the deployment serves them and the seat
// names no terms of its own, gets the template's legal route.
func proxySite(t repo.Tenant, legalPath string) []byte {
	var b strings.Builder
	if legalPath != "" && t.TermsURI == nil {
		fmt.Fprintf(&b, "%s {\n"+
			"\thandle_path %s/* {\n"+
			"\t\troot * /srv/exchange-terms\n"+
			"\t\tfile_server\n"+
			"\t}\n"+
			"\n"+
			"\thandle {\n"+
			"\t\treverse_proxy exchange:8081\n"+
			"\t}\n"+
			"}\n", t.Domain, legalPath)
	} else {
		fmt.Fprintf(&b, "%s {\n\treverse_proxy exchange:8081\n}\n", t.Domain)
	}
	fmt.Fprintf(&b, "\n%s {\n\treverse_proxy console:8085\n}\n", t.ConsoleHostname)
	return []byte(b.String())
}

// proxyFile is step 4a: it writes the seat's site file. The current seat has
// none: its site blocks are in the deployment's template, and a second block
// for one hostname would make the proxy configuration invalid.
func (r *runner) proxyFile(t repo.Tenant) (outcome, error) {
	if r.isCurrent(t.Domain) {
		return skipped("the current seat's site blocks are in the deployment's template"), nil
	}
	path := r.proxyPath(t.ID)
	wrote, err := replaceFile(path, proxySite(t, r.env.LegalPath), publicFileMode)
	if err != nil {
		return outcome{}, failure("write the site file: %w", err)
	}
	if wrote {
		return done("wrote %s", path), nil
	}
	return kept("%s is up to date", path), nil
}
