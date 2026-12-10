//go:build integration

package transport_test

import (
	"net/http"
	"net/url"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/transport"
)

// The certificate ask: a TLS front that issues certificates on demand asks
// GET /tls/ask?domain=<name> before it orders one, and orders only on a 2xx.
// The route admits the names registered agents hold and nothing else.

// ask sends the front's question for domain, query-encoded, and returns the status.
func (f *fixture) ask(t *testing.T, domain string) int {
	t.Helper()
	return f.askQuery(t, domainQuery(domain))
}

// askQuery sends the ask listener the raw query string query and returns the status.
func (f *fixture) askQuery(t *testing.T, query string) int {
	t.Helper()
	path := transport.AskPath
	if query != "" {
		path += "?" + query
	}
	status, _, _ := get(t, f.askSrv, "", path)
	return status
}

func domainQuery(domain string) string {
	return url.Values{"domain": {domain}}.Encode()
}

// TestAsk_AdmitsARegisteredAgentFromItsAccountRow: an agent whose account row
// is reserved is admitted before its key or card exists.
func TestAsk_AdmitsARegisteredAgentFromItsAccountRow(t *testing.T) {
	f := newFixture(t)
	sub := "agent-123." + baseZone
	f.reserveAccount(t, sub)

	if status := f.ask(t, sub); status != http.StatusOK {
		t.Fatalf("ask for a registered agent = %d, want 200", status)
	}
}

// TestAsk_AdmitsANameRegisteredAfterARefusal: the route reads the account row
// on every ask, never the document cache. A name refused once is admitted as
// soon as its row exists, with no invalidation in between: the row is reserved
// through the repository here, which reaches no cache. Deciding from the cached
// documents would keep answering 404 for the negative cache's lifetime.
func TestAsk_AdmitsANameRegisteredAfterARefusal(t *testing.T) {
	f := newFixture(t)
	sub := "agent-late." + baseZone
	if status := f.ask(t, sub); status != http.StatusNotFound {
		t.Fatalf("ask before the account exists = %d, want 404", status)
	}

	f.reserveAccount(t, sub)

	if status := f.ask(t, sub); status != http.StatusOK {
		t.Fatalf("ask after the account was reserved = %d, want 200", status)
	}
}

// TestAsk_RefusesEveryNameNoRegisteredAgentHolds: a fresh name in the zone, a
// name whose key exists with no account behind it, and every name outside the
// shape of an agent's subdomain are refused. Each misshapen name reserved below
// holds an account row, a state sign-up never writes, so it is the shape check
// that refuses it and not the missing row. A registered name is refused in
// any form but the exact one a front sends: another case, a port in plain or
// percent-encoded form, a Unicode letter that folds to its ASCII one, or the
// value given twice.
func TestAsk_RefusesEveryNameNoRegisteredAgentHolds(t *testing.T) {
	f := newFixture(t)
	f.reserveAccount(t, "agent-123."+baseZone)
	f.reserveAccount(t, "kelvin-1."+baseZone)
	for _, misshapen := range []string{
		baseZone, "a.agent-123." + baseZone, "agent-123.publisher.example", "agent_123." + baseZone,
	} {
		f.reserveAccount(t, misshapen)
	}
	// Key material with no account row: published documents are not registration.
	orphan := "orphan-1." + baseZone
	mustCreate(t, f.store, orphan)

	for _, tc := range []struct{ name, query string }{
		{"unregistered name in the zone", domainQuery("fresh-7f3a9c." + baseZone)},
		{"key without an account", domainQuery(orphan)},
		{"the zone apex", domainQuery(baseZone)},
		{"two labels under the zone", domainQuery("a.agent-123." + baseZone)},
		{"a registered label under another zone", domainQuery("agent-123.publisher.example")},
		{"no domain", ""},
		{"a NUL byte in the label", "domain=%00agent-123." + baseZone},
		{"a label outside the subdomain grammar", domainQuery("agent_123." + baseZone)},
		{"an empty domain", "domain="},
		{"a registered name in upper case", domainQuery("AGENT-123." + baseZone)},
		{"a registered name with a port", domainQuery("agent-123." + baseZone + ":443")},
		{"a registered name with an encoded port", "domain=agent-123." + baseZone + "%3A443"},
		{"a registered name with the Kelvin sign for k", domainQuery("Kelvin-1." + baseZone)},
		{"a registered name given twice", domainQuery("agent-123."+baseZone) + "&" + domainQuery("agent-123."+baseZone)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status := f.askQuery(t, tc.query); status != http.StatusNotFound {
				t.Fatalf("ask ?%s = %d, want 404", tc.query, status)
			}
		})
	}
}

// TestAsk_IsNotServedOnThePublicListener: the public server answers the ask
// path with 404, for a registered agent, at its own name and at the zone apex.
func TestAsk_IsNotServedOnThePublicListener(t *testing.T) {
	f := newFixture(t)
	sub := "agent-123." + baseZone
	f.reserveAccount(t, sub)
	if status := f.ask(t, sub); status != http.StatusOK {
		t.Fatalf("ask listener for a registered agent = %d, want 200", status)
	}

	for _, host := range []string{sub, baseZone} {
		status, _, _ := f.getForHost(t, host, transport.AskPath+"?"+domainQuery(sub))
		if status != http.StatusNotFound {
			t.Errorf("public server at %s answered the ask with %d, want 404", host, status)
		}
	}
}
