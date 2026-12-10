//go:build integration

package mcp_test

import (
	"net/url"
	"strings"
	"testing"

	"connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestDiscover_EmptyGroupCarriesItsReason pins that a URL with nothing licensable
// comes back present-but-empty with the typed reason, rather than vanishing. An
// agent that asked about three URLs must be able to tell "no offers" from "never
// asked", and a dropped group makes those indistinguishable.
func TestDiscover_EmptyGroupCarriesItsReason(t *testing.T) {
	f := newFixture(t)
	absence := forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG
	f.broker.resolveResp = &forav1.DiscoveryResponse{
		Ver: helpers.ProtocolVersion,
		OfferGroups: []*forav1.OfferGroup{{
			Uri:           "https://pub.example/missing",
			AbsenceReason: &absence,
		}},
	}
	a := f.provision(t, "dev-one")

	out := callTool[discoverResult](t, f.connect(t, a.Token), "fora_discover", map[string]any{
		"uris": []string{"https://pub.example/missing"},
	})

	if len(out.OfferGroups) != 1 {
		t.Fatalf("got %d groups, want the requested URL present but empty", len(out.OfferGroups))
	}
	if got := out.OfferGroups[0].AbsenceReason; got != absence.String() {
		t.Errorf("absence_reason = %q, want %q", got, absence)
	}
	// This fixture omits the discovery method — our Broker always sets one — so
	// the case covers the projection's rule for an upstream that sends none: it
	// reports nothing rather than the UNSPECIFIED placeholder, the same rule the
	// absence reason follows. Rendering the zero enum as a string would hand the
	// agent a value that looks like an answer.
	if got := out.OfferGroups[0].DiscoveryMethod; got != "" {
		t.Errorf("discovery_method = %q, want empty for an unset method", got)
	}
}

// A report naming an Exchange whose manifest cannot be read must fail, and must
// not fall back to the configured Exchange. The fallback is the dangerous
// outcome: it would send an agent-signed report about someone else's transaction
// to an Exchange that has no business seeing it.
func TestReport_UnresolvableExchangeIsRefusedWithNoFallback(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	msg := callToolErr(t, f.connect(t, a.Token), "fora_report", map[string]any{
		// A host that serves no /.well-known/fora.json at all.
		"exchange":        "127.0.0.1:1",
		"transaction_id":  "tx-1",
		"idempotency_key": "idem-1",
	})
	if msg == "" {
		t.Fatal("an unresolvable exchange was accepted")
	}
	if len(f.exchange.Calls()) != 0 || len(f.issuer.Calls()) != 0 {
		t.Error("an unresolvable exchange still produced an outbound report")
	}
}

// TestReport_BoundsAnExchangeThatEchoesThePayloadBack is the report leg's half of
// the peer-text bound.
//
// The bound used to sit on the account tools alone, attached to which tool asked
// rather than to where the text came from, so this leg wrote an Exchange's words
// to the operator line unbounded. The usage report reaches an Exchange the caller
// named, exactly as a registration does, so the same Exchange that would echo a
// payload into a refusal here reaches the same log line.
//
// Pinning it on this leg is what stops the bound sliding back to being one tool's
// rule: move it out of failed() and this test goes red while the account tools
// stay green.
func TestReport_BoundsAnExchangeThatEchoesThePayloadBack(t *testing.T) {
	const head = "rejected, you sent: "
	const tail = "Zolvath-Kreznik-Partnership-8817"
	echo := head + strings.Repeat("x", 4096) + tail

	f := newFixture(t)
	f.issuer.failWith(connect.NewError(connect.CodeFailedPrecondition, errStub(echo)))
	a := f.provision(t, "dev-one")

	callToolErr(t, f.connect(t, a.Token), "fora_report", map[string]any{
		"exchange":        f.issuer.Domain(t),
		"transaction_id":  "tx-1",
		"idempotency_key": "idem-1",
	})

	lines := f.logs.Find("identity.mcp.call_failed")
	if len(lines) != 1 {
		t.Fatalf("got %d call_failed lines, want 1: %v", len(lines), lines)
	}
	line := lines[0]
	if strings.Contains(line, tail) {
		t.Errorf("the operator line carries text from past the cut: %s", line)
	}
	if !strings.Contains(line, "truncated") {
		t.Errorf("the operator line is not marked as cut, so this leg is unbounded: %s", line)
	}
	if !strings.Contains(line, head) {
		t.Errorf("the operator line dropped the start of the Exchange's message: %s", line)
	}
}

// A FORA-side refusal on the report leg must surface to the agent, and must not
// look like success.
func TestReport_FORARefusalSurfaces(t *testing.T) {
	f := newFixture(t)
	f.issuer.failWith(connect.NewError(connect.CodeFailedPrecondition,
		errStub("usage report rejected")))
	a := f.provision(t, "dev-one")

	msg := callToolErr(t, f.connect(t, a.Token), "fora_report", map[string]any{
		"exchange":        f.issuer.Domain(t),
		"transaction_id":  "tx-1",
		"idempotency_key": "idem-1",
	})
	if !strings.Contains(msg, "fora_report") {
		t.Errorf("tool error %q, want it to name the tool that failed", msg)
	}
	if !strings.Contains(msg, "usage report rejected") {
		t.Errorf("tool error %q, want it to carry the Exchange's message", msg)
	}
}

// A FORA-side refusal on discovery must surface rather than read as "no offers".
// The difference matters: "nothing licensable" is an answer an agent acts on,
// "the Broker refused" is one it retries.
func TestDiscover_FORARefusalSurfaces(t *testing.T) {
	f := newFixture(t)
	f.broker.failWith(connect.NewError(connect.CodeUnavailable, errStub("broker is down")))
	a := f.provision(t, "dev-one")

	msg := callToolErr(t, f.connect(t, a.Token), "fora_discover", map[string]any{
		"uris": []string{"https://pub.example/a"},
	})
	if !strings.Contains(msg, "fora_discover") {
		t.Errorf("tool error %q, want it to name the tool that failed", msg)
	}
	if !strings.Contains(msg, "broker is down") {
		t.Errorf("tool error %q, want it to carry the Broker's message", msg)
	}
}

// --- result shapes and helpers ---

type registerResult struct {
	Exchange   string `json:"exchange"`
	BillingRef string `json:"billing_ref"`
	Active     bool   `json:"active"`
	RequestID  string `json:"request_id"`
}

// statusResult mirrors the tool's ONE output shape. Both modes decode into this
// same type, which is how a test can assert they really do share a schema — two
// types here would let them drift and every test would still pass.
type statusResult struct {
	Accounts  []statusEntry `json:"accounts"`
	RequestID string        `json:"request_id"`
}

type statusEntry struct {
	Exchange   string `json:"exchange"`
	Source     string `json:"source"`
	Registered bool   `json:"registered"`
	Active     *bool  `json:"active"`
	BillingRef string `json:"billing_ref"`
	AsOf       string `json:"as_of"`
	// Balances is nil when the member is missing or null, so a test can tell
	// both apart from the literal [] the tool must send.
	Balances []struct {
		Amount   string `json:"amount"`
		Currency string `json:"currency"`
	} `json:"balances"`
}

type discoverResult struct {
	OfferGroups []struct {
		URI string `json:"uri"`
		// Licensed is part of the wire contract deliberately (see offerGroup),
		// so the mirror carries it rather than re-deriving it from len(offers).
		Licensed bool             `json:"licensed"`
		Offers   []map[string]any `json:"offers"`
		// Rejected carries the offers verification refused. The mirror models it
		// as its own shape rather than as a map, because the point of the field is
		// that an agent can branch on the reason — a test reading it as loose JSON
		// would not notice the reason going missing.
		Rejected []struct {
			OfferID string `json:"offer_id"`
			Reason  string `json:"reason"`
		} `json:"rejected"`
		AbsenceReason   string `json:"absence_reason"`
		DiscoveryMethod string `json:"discovery_method"`
	} `json:"offer_groups"`
	AbsenceReason string `json:"absence_reason"`
	RequestID     string `json:"request_id"`
}

type reportResult struct {
	ReportID  string `json:"report_id"`
	RequestID string `json:"request_id"`
}

// onlyCall asserts the peer saw exactly one verified call and returns it.
func onlyCall(t *testing.T, p *foraPeer) peerCall {
	t.Helper()
	calls := p.Calls()
	if len(calls) != 1 {
		t.Fatalf("peer saw %d verified calls, want exactly 1: %+v", len(calls), calls)
	}
	return calls[0]
}

// hostOf reduces a peer's origin URL to the bare host:port an Offer.exchange
// carries — a domain, never a URL, because the endpoint is the manifest's to give.
func hostOf(t *testing.T, origin string) string {
	t.Helper()
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		t.Fatalf("origin %q is not an http(s) origin", origin)
	}
	return u.Host
}

// callTool runs one tools/call over the live MCP session and decodes the
// structured result into T. A tool that reported an error fails the test — the
// negative paths assert failure explicitly through callToolErr.
func callTool[T any](
	t *testing.T, session *mcpsdk.ClientSession, name string, args map[string]any,
) T {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("call %s reported an error: %s", name, textOf(res))
	}
	var out T
	decodeStructured(t, res, &out)
	return out
}
