//go:build integration

package transport_test

import (
	"strings"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// The Exchange names a catalog page by joining strings: the scheme, "://", the
// entry's domain, then its path. Nothing is parsed on the way, so the two
// fields decide more than they appear to. A domain that is not a bare host, or
// a path that does not start with "/", changes which host the joined URI
// names: "demo.example" joined with "@evil.attacker.example/pwned.txt" is a
// URI whose host is evil.attacker.example, with "demo.example" left over as
// its userinfo. The Exchange signs offers for the URIs it stores, so such an
// entry must never be stored.
//
// The protocol refuses these shapes on the wire: ResourceEntry.domain carries
// the bare-host pattern, and ResourceEntry.path must be an absolute path. The
// tests below push each shape that would move the joined URI's host through
// the public RPC, and read the outcome back through the public RPC:
//
//	write leg  PushResources RPC → validate interceptor, which refuses the push
//	read leg   DiscoverResources RPC → catalog snapshot → offer count
//
// The interceptor answers before the handler runs, and a refusal at the wire
// writes no audit line, so these tests assert the code, the violation the
// interceptor attaches, and that no URI the push could have produced resolves
// to an offer. The last test is the one shape here that the wire admits and
// the service refuses; its refusal is the service's, and it asserts the audit
// line.
//
// Every pushed entry carries a priced term. An entry stored without terms
// resolves to no offer, so a zero-offer probe on a term-less entry would pass
// whether or not the entry had been stored. Each test first stores a control
// entry the same caller may push, so a zero-offer probe means refused, not
// unreachable; the control's path is a prefix of no probe, because discovery
// matches the longest stored prefix.

// controlPath is the path of the positive control each test stores first.
const controlPath = "/control/stored"

// hostEntry is one catalog entry these tests push: the domain and path under
// test, and a priced term, so the entry would resolve to an offer if stored.
func hostEntry(domain, path string) *forav1.ResourceEntry {
	return &forav1.ResourceEntry{Domain: domain, Path: path, Terms: []*forav1.LicenseTerm{seedPricedTerm()}}
}

// pushVerdict pushes entries in one submission as callerID and returns the
// verdict, for a test that expects a refusal.
func pushVerdict(
	h *pushHarness, client foraconnect.CatalogServiceClient, callerID string, entries ...*forav1.ResourceEntry,
) error {
	_, err := client.PushResources(h.ctx, connect.NewRequest(newPushRequest(h.tenantID, callerID, entries)))
	return err
}

// assertControlStored stores a valid entry for site as callerID and checks it
// resolves to one offer: the harness stores and offers what this caller may
// push, so a zero-offer probe after it is evidence of a refusal.
func assertControlStored(
	t *testing.T, h *pushHarness, client foraconnect.CatalogServiceClient, callerID, site string,
) {
	t.Helper()
	pushEntries(t, h, client, callerID, hostEntry(site, controlPath))
	assertOfferCount(t, h, "https://"+site+controlPath, 1)
}

// crossSite is a seat selling two sites, with a caller who contributes to one
// of them only: the shape of a contributor of one site trying to store a page
// under the other site's name.
type crossSite struct {
	h        *pushHarness
	client   foraconnect.CatalogServiceClient
	callerID string
	// victim is the harness's default site. Its manifest does not list the
	// caller.
	victim string
	// own is the site the caller contributes to.
	own string
}

func newCrossSite(t *testing.T) crossSite {
	t.Helper()
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)
	// From here on the default site's manifest lists someone else, so the
	// caller is a contributor of the second site only.
	h.publisher.setContributors("staff.example")
	const own = "own.example"
	h.addPublisher(t, own, callerID)
	assertControlStored(t, h, client, callerID, own)
	return crossSite{h: h, client: client, callerID: callerID, victim: h.publisherDom, own: own}
}

// TestPushResources_RefusesAUserinfoPathThatNamesAnotherHost replays the
// reported exploit, with its domain replaced by a reserved name: a contributor
// of demo.example pushes the path "@evil.attacker.example/pwned.txt". Joined
// to the domain, the URI's host would be evil.attacker.example. The path rule
// refuses the push, and neither the joined URI nor the same path on the
// smuggled host resolves to an offer.
func TestPushResources_RefusesAUserinfoPathThatNamesAnotherHost(t *testing.T) {
	h := newPushHarnessWith(t, pushHarnessOptions{publisherDomain: "demo.example"})
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)
	assertControlStored(t, h, client, callerID, h.publisherDom)

	entry := hostEntry(h.publisherDom, "@evil.attacker.example/pwned.txt")
	err := pushVerdict(h, client, callerID, entry)
	assertWireRefusal(t, h, catalogURIOf(entry), err, wireRefusal{
		field: "entries[0].path", rule: "string.pattern",
		why: "the path does not start with /, so the domain would become the URI's userinfo",
	})
	assertOfferCount(t, h, "https://evil.attacker.example/pwned.txt", 0)
}

// TestPushResources_RefusesAPathThatMovesTheHost pushes, for a site the caller
// does not contribute to, paths that would each move the joined URI's host: by
// userinfo onto the caller's own site, by an extra label onto a longer host
// name, and by a port onto another service. Each is refused by the path rule,
// and no URI the push could have produced resolves to an offer.
func TestPushResources_RefusesAPathThatMovesTheHost(t *testing.T) {
	cs := newCrossSite(t)
	cases := []struct {
		name, path string
		// moved is the same path on the host the userinfo case moves to, which
		// must not resolve either. Empty where the joined URI is the only
		// address the push could have produced.
		moved string
	}{
		{
			"userinfo moves the host onto the caller's own site",
			"@" + cs.own + "/pwned.txt",
			"https://" + cs.own + "/pwned.txt",
		},
		{"an extra label moves the host onto a longer name", ".evil.example/x", ""},
		{"a port moves the host onto another service", ":8443/x", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := hostEntry(cs.victim, tc.path)
			err := pushVerdict(cs.h, cs.client, cs.callerID, entry)
			assertWireRefusal(t, cs.h, catalogURIOf(entry), err, wireRefusal{
				field: "entries[0].path", rule: "string.pattern", why: tc.name,
			})
			if tc.moved != "" {
				assertOfferCount(t, cs.h, tc.moved, 0)
			}
		})
	}
}

// TestPushResources_RefusesADomainThatIsNotABareHost pushes every value of the
// shared table of non-bare domains, rendered against the site the caller
// contributes to, as ResourceEntry.domain. A scheme, a path, a query, a
// fragment or userinfo in the domain would each choose the joined URI rather
// than name its host; the remaining values are hosts the wire's shape rule
// does not admit. The domain rule refuses every one, and the URI the push
// would have produced resolves to no offer.
func TestPushResources_RefusesADomainThatIsNotABareHost(t *testing.T) {
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)
	assertControlStored(t, h, client, callerID, h.publisherDom)

	for _, tc := range testutil.NonBareDomains {
		t.Run(tc.Name, func(t *testing.T) {
			entry := hostEntry(tc.Of(h.publisherDom), "/nonbare-domain")
			err := pushVerdict(h, client, callerID, entry)
			assertWireRefusal(t, h, catalogURIOf(entry), err, wireRefusal{
				field: "entries[0].domain", rule: "string.pattern", why: tc.Name,
			})
		})
	}
}

// TestPushResources_HostMovingEntryVoidsItsValidSibling pushes one submission
// holding a valid entry for the caller's own site and an entry whose path would
// move the other site's URI onto the caller's site. A push is all or nothing:
// the path rule refuses the submission, and the valid sibling is not stored
// either.
func TestPushResources_HostMovingEntryVoidsItsValidSibling(t *testing.T) {
	cs := newCrossSite(t)
	sibling := hostEntry(cs.own, "/sibling")
	moving := hostEntry(cs.victim, "@"+cs.own+"/pwned.txt")

	err := pushVerdict(cs.h, cs.client, cs.callerID, sibling, moving)
	assertWireRefusal(t, cs.h, catalogURIOf(moving), err, wireRefusal{
		field: "entries[1].path", rule: "string.pattern", why: "the second entry's path moves the host",
	})
	assertOfferCount(t, cs.h, catalogURIOf(sibling), 0)
}

// TestPushResources_RefusesAPathWhoseEscapeDoesNotParse pushes a path the
// wire's path rule admits but no URL parser reads: a "%" not followed by two
// hex digits. The joined URI cannot be parsed for its host, so the service
// refuses the entry as invalid_entry. The refusal is the service's rather than
// the wire's: it carries no Violations detail, and it writes the audit line.
// Unlike the U+0000 refusal it carries no detail either: the message and the
// reject line name the entry and its reason only.
func TestPushResources_RefusesAPathWhoseEscapeDoesNotParse(t *testing.T) {
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)

	entry := hostEntry(h.publisherDom, "/50%-off")
	uri := catalogURIOf(entry)
	err := pushVerdict(h, client, callerID, entry)
	rec := assertRegistrationRefusal(t, h, uri, err, service.RejectionReasonInvalidEntry)
	assertNoWireViolation(t, err, "the path rule admits this path")
	if want := rejectionText(uri, service.RejectionReasonInvalidEntry, ""); !strings.Contains(err.Error(), want) {
		t.Errorf("refusal %q does not carry %q", err.Error(), want)
	}
	assertRejectDetail(t, rec, "")
}
