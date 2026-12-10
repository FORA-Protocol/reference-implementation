package setupsteps_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/setupsteps"
)

// packageNetworks is every network whose edge step hands over a package. Fewer
// than two would make every comparison across them prove nothing.
func packageNetworks(t *testing.T) []cdn.Provider {
	t.Helper()
	var out []cdn.Provider
	for _, provider := range allProviders {
		if setupsteps.EdgeStep(provider, "publisher.example").Integration == setupsteps.IntegrationEdgePackage {
			out = append(out, provider)
		}
	}
	if len(out) < 2 {
		t.Fatalf("%d package network(s), so a comparison across them proves nothing", len(out))
	}
	return out
}

// zoneSecurity is a package network's zone-security part, with host in it. The
// test fails when the network has none.
func zoneSecurity(t *testing.T, provider cdn.Provider, host string) setupsteps.ZoneSecurity {
	t.Helper()
	part := setupsteps.EdgeStep(provider, host).ZoneSecurity
	if part == nil {
		t.Fatalf("%s hands over a package but carries no zone-security part", provider)
	}
	return *part
}

// The zone-security part belongs to the edge step of a network that hands over
// a package, and to nothing else: a conversation has no package behind the
// bot protection, and no other step is about the CDN.
func TestOnlyAPackageNetworksEdgeStepCarriesAZoneSecurityPart(t *testing.T) {
	t.Parallel()
	for _, provider := range slices.Concat(allProviders, []cdn.Provider{"someothercdn"}) {
		for _, step := range setupsteps.For(provider, "publisher.example", nil) {
			owns := step.ID == "edge" && step.Integration == setupsteps.IntegrationEdgePackage
			if has := step.ZoneSecurity != nil; has != owns {
				t.Fatalf("%s: step %q carries a zone-security part = %t, want %t", provider, step.ID, has, owns)
			}
		}
	}
	packageNetworks(t)
}

// Every command in the part is work a person does: a rule they add in their own
// CDN account, or a request they make themselves. So none is marked as a
// question the console asks, each says what to run and what to expect, and each
// has a label of its own, because the wizard draws the commands in a list keyed
// by their labels.
func TestEveryZoneSecurityCommandIsWorkAPersonDoes(t *testing.T) {
	t.Parallel()
	for _, provider := range packageNetworks(t) {
		part := zoneSecurity(t, provider, "publisher.example")
		if part.Title == "" || part.Summary == "" || len(part.Commands) < 2 {
			t.Fatalf("%s: the part needs a title, a summary, a rule and a check: %+v", provider, part)
		}
		labels := make(map[string]bool, len(part.Commands))
		for _, c := range part.Commands {
			switch {
			case c.Label == "" || c.Run == "" || c.Expect == "":
				t.Fatalf("%s: a command is incomplete: %+v", provider, c)
			case c.Checked:
				t.Fatalf("%s: %q is marked as a question the console asks", provider, c.Label)
			case labels[c.Label]:
				t.Fatalf("%s: two commands are labelled %q", provider, c.Label)
			}
			labels[c.Label] = true
		}
	}
}

// Every network calls the part by one name, so a sentence written without
// knowing which network serves a site can still send the publisher to it.
func TestEveryNetworkCallsTheZoneSecurityPartByOneName(t *testing.T) {
	t.Parallel()
	networks := packageNetworks(t)
	want := zoneSecurity(t, networks[0], "publisher.example").Title
	for _, provider := range networks[1:] {
		if got := zoneSecurity(t, provider, "publisher.example").Title; got != want {
			t.Fatalf("%s calls the part %q, want the name %s uses, %q", provider, got, networks[0], want)
		}
	}
}

// The part ends with the one request that shows the rule works: an AI agent's
// read of a licensed page, at the publisher's own host, carrying a sig
// parameter. Without sig the request would test the bot protection rather than
// the rule, and a browser's name would not show what an AI agent gets.
func TestTheZoneSecurityCheckAsksAsASignedAgent(t *testing.T) {
	t.Parallel()
	for _, provider := range packageNetworks(t) {
		commands := zoneSecurity(t, provider, "news.publisher.example").Commands
		var curls []string
		for _, c := range commands {
			if strings.HasPrefix(c.Run, "curl ") {
				curls = append(curls, c.Run)
			}
		}
		last := commands[len(commands)-1].Run
		if len(curls) != 1 || curls[0] != last {
			t.Fatalf("%s: the part's requests are %q; want exactly one, after the rules", provider, curls)
		}
		for _, want := range []string{`-A "GPTBot/`, "https://news.publisher.example/", "your-article-path", "?sig="} {
			if !strings.Contains(last, want) {
				t.Fatalf("%s: the check %q does not carry %q", provider, last, want)
			}
		}
	}
}

// The rule lets a request past the bot protection only where the package checks
// it. A rule that loses one of these properties still reads fine, so each is
// held here:
//
//   - It names the publisher's host. Another hostname in the same Cloudflare
//     zone, or another distribution behind the same web ACL, has no package to
//     check a signature, so a sig there would reach the origin unchecked.
//   - It matches sig exactly, the way the package reads it, which is
//     case-sensitive. A match that ignored case would let ?SIG=x past the
//     protection, and the package reads that address as unsigned, so a scraper
//     with a browser's name would be served the page.
//   - It lets the two discovery documents through too.
//
// The AWS statement is checked for its shape as well: a sig match moved out of
// the statement that also requires the host and the function's path would
// leave every path of every host open to ?sig=x.
func TestTheZoneSecurityRuleSkipsOnlyWhatThePackageVerifies(t *testing.T) {
	t.Parallel()
	const host = "news.publisher.example"
	documents := []string{`"/.well-known/fora.json"`, `"/rsl.txt"`}

	cloudflare := zoneSecurity(t, cdn.ProviderCloudflare, host).Commands[0].Run
	prefix := `http.host eq "` + host + `" and (`
	if !strings.HasPrefix(cloudflare, prefix) || !closesAtTheEnd(cloudflare, len(prefix)-1) {
		t.Fatalf("the Cloudflare rule %q does not require the host for everything it lets through", cloudflare)
	}
	assertContainsAll(t, "the Cloudflare rule", cloudflare, append([]string{`[*] eq "sig")`}, documents...))
	assertContainsNone(t, "the Cloudflare rule", cloudflare, "lower(", "upper(")

	cloudfront := zoneSecurity(t, cdn.ProviderCloudFront, host).Commands[0].Run
	assertContainsAll(t, "the CloudFront statement", cloudfront, documents)
	assertContainsNone(t, "the CloudFront statement", cloudfront,
		"SingleQueryArgument", "LOWERCASE", "UPPERCASE", "URL_DECODE")
	assertSignedRequestsAreScoped(t, cloudfront, host)
}

// CloudFront tidies a request's path before it picks a cache behaviour: it
// removes dot segments and repeated slashes, as RFC 3986 describes. AWS WAF
// compares the path as the client sent it unless a transformation says
// otherwise. A statement that compared the raw path would read
// /your-licensed-path/../account as a licensed path and leave it out of Bot
// Control, while CloudFront sent it to a cache behaviour the function does not
// run on. So every path match normalizes the path first, and nothing in the
// statement decodes percent-escapes: a path the statement decoded and
// CloudFront did not would skip Bot Control and be routed past the function.
// Every other match compares the request as it was sent, which keeps the sig
// match exact and case-sensitive.
func TestTheCloudFrontStatementReadsPathsTheWayCloudFrontRoutesThem(t *testing.T) {
	t.Parallel()
	statement := zoneSecurity(t, cdn.ProviderCloudFront, "news.publisher.example").Commands[0].Run
	paths := 0
	for _, m := range byteMatches(parseWAFStatement(t, statement)) {
		want := "NONE"
		if _, path := m.FieldToMatch["UriPath"]; path {
			want = "NORMALIZE_PATH"
			paths++
		}
		if len(m.TextTransformations) != 1 || m.TextTransformations[0].Type != want {
			t.Fatalf("the match on %q transforms with %+v; want only %s", m.SearchString, m.TextTransformations, want)
		}
	}
	if paths == 0 {
		t.Fatalf("the CloudFront statement matches no path, so nothing here was checked: %s", statement)
	}
}

// AI Crawl Control blocks crawlers with one custom rule for the whole zone,
// and the skip rule does not reach it, so the part has the publisher edit that
// rule too. The edit has to let through exactly what the skip rule lets
// through: a sig only on the publisher's host, where the package checks it,
// and the two discovery documents, which AI agents must be able to read. An
// edit written on its own would drift from the skip rule, so it is held to be
// the skip rule's own expression with "and not" in front.
func TestTheAICrawlControlEditLetsThroughWhatTheSkipRuleDoes(t *testing.T) {
	t.Parallel()
	commands := zoneSecurity(t, cdn.ProviderCloudflare, "news.publisher.example").Commands
	if len(commands) < 3 {
		t.Fatalf("the Cloudflare part has %d commands; want the skip rule, the AI Crawl Control edit and the check",
			len(commands))
	}
	rules := commands[:len(commands)-1]
	want := "and not (" + rules[0].Run + ")"
	for _, rule := range rules[1:] {
		if rule.Run != want {
			t.Fatalf("%q is %q; want the skip rule's expression with \"and not\" in front:\n%s",
				rule.Label, rule.Run, want)
		}
	}
}

// closesAtTheEnd reports whether the parenthesis at open closes at the last
// character of expr, so that everything after it sits inside it.
func closesAtTheEnd(expr string, open int) bool {
	depth := 0
	for i := open; i < len(expr); i++ {
		switch expr[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i == len(expr)-1
			}
		}
	}
	return false
}

func assertContainsAll(t *testing.T, what, text string, wants []string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s does not carry %s: %s", what, want, text)
		}
	}
}

func assertContainsNone(t *testing.T, what, text string, bans ...string) {
	t.Helper()
	for _, ban := range bans {
		if strings.Contains(text, ban) {
			t.Fatalf("%s uses %s: %s", what, ban, text)
		}
	}
}

// wafStatement is the part of an AWS WAF statement the checks here read.
type wafStatement struct {
	NotStatement       *wafNot       `json:"NotStatement"`
	OrStatement        *wafList      `json:"OrStatement"`
	AndStatement       *wafList      `json:"AndStatement"`
	ByteMatchStatement *wafByteMatch `json:"ByteMatchStatement"`
}

type wafNot struct {
	Statement wafStatement `json:"Statement"`
}

type wafList struct {
	Statements []wafStatement `json:"Statements"`
}

type wafByteMatch struct {
	FieldToMatch         map[string]json.RawMessage `json:"FieldToMatch"`
	PositionalConstraint string                     `json:"PositionalConstraint"`
	SearchString         string                     `json:"SearchString"`
	TextTransformations  []wafTransformation        `json:"TextTransformations"`
}

type wafTransformation struct {
	Type string `json:"Type"`
}

// parseWAFStatement reads the CloudFront statement, and fails the test when it
// is not valid JSON.
func parseWAFStatement(t *testing.T, statement string) wafStatement {
	t.Helper()
	var root wafStatement
	if err := json.Unmarshal([]byte(statement), &root); err != nil {
		t.Fatalf("the CloudFront statement is not valid JSON: %v", err)
	}
	return root
}

// assertSignedRequestsAreScoped reads the scope-down statement: NOT of a list
// of exceptions. Each exception that matches sig has to be an AND that also
// requires the host and a path the function is associated with.
func assertSignedRequestsAreScoped(t *testing.T, statement, host string) {
	t.Helper()
	root := parseWAFStatement(t, statement)
	if root.NotStatement == nil || root.NotStatement.Statement.OrStatement == nil {
		t.Fatalf("the CloudFront statement is not NOT of a list of exceptions: %s", statement)
	}
	scoped := 0
	for _, exception := range root.NotStatement.Statement.OrStatement.Statements {
		if !matchesSig(exception) {
			continue
		}
		if exception.AndStatement == nil || !requires(exception, "SingleHeader", "EXACTLY", host) ||
			!requires(exception, "UriPath", "STARTS_WITH", "") {
			t.Fatalf("an exception for sig does not also require the host and the function's path: %s", statement)
		}
		scoped++
	}
	if scoped == 0 {
		t.Fatalf("the CloudFront statement leaves no signed request out: %s", statement)
	}
}

// matchesSig reports whether a statement, or one inside it, matches the sig
// parameter in the query string.
func matchesSig(s wafStatement) bool {
	return slices.ContainsFunc(byteMatches(s), func(m wafByteMatch) bool {
		_, query := m.FieldToMatch["QueryString"]
		return query && strings.Contains(m.SearchString, "sig=")
	})
}

// byteMatches is every byte match in a statement: its own, or those of the
// statements inside it, in the order they are written.
func byteMatches(s wafStatement) []wafByteMatch {
	if m := s.ByteMatchStatement; m != nil {
		return []wafByteMatch{*m}
	}
	var inner []wafStatement
	switch {
	case s.NotStatement != nil:
		inner = []wafStatement{s.NotStatement.Statement}
	case s.OrStatement != nil:
		inner = s.OrStatement.Statements
	case s.AndStatement != nil:
		inner = s.AndStatement.Statements
	}
	out := make([]wafByteMatch, 0, len(inner))
	for _, child := range inner {
		out = append(out, byteMatches(child)...)
	}
	return out
}

// requires reports whether an AND statement has a direct byte match on field
// with that constraint, and, when search is set, that search string.
func requires(and wafStatement, field, constraint, search string) bool {
	return slices.ContainsFunc(and.AndStatement.Statements, func(s wafStatement) bool {
		m := s.ByteMatchStatement
		if m == nil || m.PositionalConstraint != constraint || (search != "" && m.SearchString != search) {
			return false
		}
		_, ok := m.FieldToMatch[field]
		return ok
	})
}

// The data file is read once and shared by every request, so putting one
// publisher's host into the zone-security part must not write it into the
// shared copy. If it did, every later publisher would be told to check the
// first publisher's address. The part's own check is what is read here: the
// step's other commands carry the host whatever happens to the part.
func TestOnePublishersHostStaysOutOfTheNextOnesSteps(t *testing.T) {
	t.Parallel()
	for _, provider := range packageNetworks(t) {
		setupsteps.EdgeStep(provider, "first.publisher.example")
		part := zoneSecurity(t, provider, "second.publisher.example")
		if check := part.Commands[len(part.Commands)-1].Run; !strings.Contains(check, "https://second.publisher.example/") {
			t.Fatalf("%s: the second publisher's check is %q, not addressed to their own host", provider, check)
		}
	}
}
