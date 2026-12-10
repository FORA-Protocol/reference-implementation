package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
)

const testFront = "30.64.9.187"

func TestRoutesSendAZoneNameToItsServiceAndAnyOtherNameToItself(t *testing.T) {
	r, err := parseRoutes("foramcp.org=identity, agents.example=agent-directory")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"abc.foramcp.org":   "identity",
		"FORAMCP.ORG":       "identity",
		"x.agents.example":  "agent-directory",
		"notforamcp.org":    "notforamcp.org",
		"broker":            "broker",
		"demo.fora.example": "demo.fora.example",
	}
	for host, want := range cases {
		if got := r.upstreamHost(host); got != want {
			t.Errorf("upstreamHost(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestRoutesRefuseAMalformedTable(t *testing.T) {
	for _, zones := range []string{"foramcp.org", "=identity", "foramcp.org="} {
		if _, err := parseRoutes(zones); err == nil {
			t.Errorf("parseRoutes(%q) accepted a malformed table", zones)
		}
	}
}

func TestTheFrontIsAnAddress(t *testing.T) {
	if got, err := parseFront(" " + testFront + " "); err != nil || got != testFront {
		t.Errorf("parseFront(%q) = %q, %v", testFront, got, err)
	}
}

// TestTheProxyRefusesToStartWithAFrontNoCallerCouldMatch starts the proxy, as
// main does, with each front the shared vectors refuse at start: the build stops
// on the front, before it listens, instead of refusing every request.
func TestTheProxyRefusesToStartWithAFrontNoCallerCouldMatch(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range trustedPeerVectors(t).Refused {
		cfg := settings{ports: "18081", zones: "second-seat.exchange.example=exchange", front: tc.Trusted}
		neverListen := func(port string) (net.Listener, error) {
			t.Errorf("%s: the proxy listened on %s before refusing front %q", tc.Name, port, tc.Trusted)
			return nil, errors.New("not listening")
		}
		specs, err := build(testClock(), logger, cfg, neverListen)
		if err == nil {
			closeAll(specs)
			t.Errorf("%s: the proxy started with front %q", tc.Name, tc.Trusted)
		} else if !strings.Contains(err.Error(), frontEnv) {
			t.Errorf("%s: the proxy stopped on something other than the front: %v", tc.Name, err)
		}
	}
}

// TestTheProxyStartsWithEachFrontACallerCanMatch starts the proxy, as main does,
// with each front the shared vectors accept at start. Its listener is bound on a
// port the system picks and passed in, so no other process can take the port
// between a probe and the bind.
func TestTheProxyStartsWithEachFrontACallerCanMatch(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	anyPort := func(string) (net.Listener, error) {
		return (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	}
	for _, tc := range trustedPeerVectors(t).Accepted {
		cfg := settings{ports: "18081", zones: "second-seat.exchange.example=exchange", front: tc.Trusted}
		specs, err := build(testClock(), logger, cfg, anyPort)
		if err != nil {
			t.Errorf("%s: the proxy refused front %q: %v", tc.Name, tc.Trusted, err)
			continue
		}
		closeAll(specs)
	}
}

func TestARequestGoesOnToItsPartyOnThePortItArrivedOn(t *testing.T) {
	r, err := parseRoutes("second-seat.exchange.example=exchange")
	if err != nil {
		t.Fatal(err)
	}
	f := newForwarder("8081", shared{routes: r, front: testFront})
	for host, want := range map[string]string{
		"second-seat.exchange.example": "exchange:8081",
		"exchange-b:8081":              "exchange-b:8081",
	} {
		in := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+host+"/", nil)
		pr := &httputil.ProxyRequest{In: in, Out: in.Clone(t.Context())}
		f.rewrite(pr)
		if pr.Out.URL.Host != want || pr.Out.Host != host {
			t.Errorf("%s: forwarded to %q with Host %q, want %q with Host %q",
				host, pr.Out.URL.Host, pr.Out.Host, want, host)
		}
	}
}

func TestTheFrontsForwardingHeadersReachTheParty(t *testing.T) {
	f := newForwarder("8081", shared{front: testFront})
	in := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://exchange:8081/", nil)
	sent := map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "30.64.9.20",
		"X-Forwarded-Host":  "exchange:8081",
	}
	for name, value := range sent {
		in.Header.Set(name, value)
	}
	pr := &httputil.ProxyRequest{In: in, Out: in.Clone(t.Context())}
	for name := range sent {
		pr.Out.Header.Del(name) // as ReverseProxy does before Rewrite
	}
	f.rewrite(pr)
	for name, want := range sent {
		if got := pr.Out.Header.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("forwarded %s %q, want only %q", name, got, want)
		}
	}
}

func TestTheAddressIsTheLastEntryAndTheSchemeIsReadAsThePlatformReadsIt(t *testing.T) {
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{nil, ""},
		{[]string{"30.64.9.20"}, "30.64.9.20"},
		{[]string{"203.0.113.9, 30.64.9.20"}, "30.64.9.20"},
		{[]string{"203.0.113.9", "30.64.9.21 "}, "30.64.9.21"},
	} {
		h := http.Header{}
		for _, v := range tc.values {
			h.Add("X-Forwarded-For", v)
		}
		if got := forwarded(h, "X-Forwarded-For"); got != tc.want {
			t.Errorf("forwarded(%q) = %q, want %q", tc.values, got, tc.want)
		}
	}
	// The scheme is read as the platform reads it (runhttp.ForwardedProto, whose
	// cases are testdata/forwarded-proto-vectors.json): the first line, so a
	// second line saying https does not make an http request https.
	f := newForwarder("8081", shared{front: testFront, callers: newCallerNames(testClock())})
	in := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://exchange:8081/", nil)
	in.Header.Add("X-Forwarded-Proto", "http")
	in.Header.Add("X-Forwarded-Proto", "https")
	// A loopback caller, so the record's reverse lookup stays on this host.
	in.Header.Set("X-Forwarded-For", "127.0.0.1")
	if got := f.record(t.Context(), in, nil); got.Scheme != "http" || got.CallerAddress != "127.0.0.1" {
		t.Errorf("recorded scheme %q and caller %q, want the first line's http and the last address",
			got.Scheme, got.CallerAddress)
	}
}

func TestARequestFromAnyoneButTheFrontIsRefusedUnrecordedAndLogged(t *testing.T) {
	var logged lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	book := newStore(testClock(), maxRecords, maxRecordBytes)
	f := newForwarder("8081", shared{logger: logger, front: testFront, book: book})
	// A real listener, so the refusal takes the path production takes: the
	// connection is hijacked and closed. The caller is this loopback client,
	// which is not the front.
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	answer := sendRaw(t, server.Listener.Addr().String(),
		"GET / HTTP/1.1\r\nHost: exchange:8081\r\nX-Forwarded-Proto: https\r\n\r\n")
	if len(answer) != 0 {
		t.Errorf(
			"a request from a caller that is not the front got %d response bytes, want the connection closed with none: %q",
			len(answer),
			answer,
		)
	}
	if got := book.latest(); got != 0 {
		t.Errorf("a refused request was recorded: latest sequence %d", got)
	}
	var line map[string]any
	if err := json.Unmarshal(logged.bytes(), &line); err != nil {
		t.Fatalf("the refusal left no log line: %q", logged.bytes())
	}
	if line["msg"] != "capture-proxy.refused" || line["caller"] != "127.0.0.1" || line["front"] != testFront {
		t.Errorf("the refusal logged %v, want the caller and the configured front", line)
	}
}

// lockedBuffer is a log sink the server's goroutine writes and the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// sendRaw writes request on a new connection to addr and returns every byte the
// server sent before it closed the connection, by an orderly close or a reset.
func sendRaw(t *testing.T, addr, request string) []byte {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write the request: %v", err)
	}
	answer, err := io.ReadAll(conn)
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the server neither answered nor closed the connection within 5s")
	}
	return answer
}

// TestThePeerAddressIsReadAsTheSharedVectorsSay holds the capture proxy's
// trusted-peer match to the rule the edges and the sites service are tested
// against too.
func TestThePeerAddressIsReadAsTheSharedVectorsSay(t *testing.T) {
	for _, tc := range trustedPeerVectors(t).Cases {
		got := peerAddress(net.JoinHostPort(tc.Address, "40000")) == tc.Trusted
		if got != tc.Match {
			t.Errorf("%s: %q matched %q = %v, want %v", tc.Name, tc.Address, tc.Trusted, got, tc.Match)
		}
	}
}

// peerVectors is testdata/trusted-peer-vectors.json: how a caller's address is
// matched with the trusted peer, the peers accepted at start and the peers
// refused at start.
type peerVectors struct {
	Cases []struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Trusted string `json:"trusted"`
		Match   bool   `json:"match"`
	} `json:"cases"`
	Accepted []struct {
		Name    string `json:"name"`
		Trusted string `json:"trusted"`
	} `json:"accepted_at_start"`
	Refused []struct {
		Name    string `json:"name"`
		Trusted string `json:"trusted"`
	} `json:"refused_at_start"`
}

// trustedPeerVectors reads the shared trusted-peer vectors, and fails the test
// when any of its three lists is empty, so no case runs over nothing.
func trustedPeerVectors(t *testing.T) peerVectors {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/trusted-peer-vectors.json")
	if err != nil {
		t.Fatalf("read the vectors: %v", err)
	}
	var file peerVectors
	if err := json.Unmarshal(raw, &file); err != nil ||
		len(file.Cases) == 0 || len(file.Accepted) == 0 || len(file.Refused) == 0 {
		t.Fatalf("parse the vectors: %v (%d cases, %d accepted, %d refused)",
			err, len(file.Cases), len(file.Accepted), len(file.Refused))
	}
	return file
}

func testClock() clock.Clock { return clock.NewDeterministic(time.Unix(0, 0)) }
