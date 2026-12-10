//go:build integration

package mcp_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The endpoint is stateless: every POST is served on its own, with no session
// to open first and none kept afterwards. These tests drive that through the
// HTTP surface, for every protocol version the endpoint accepts.

const newProtocol = "2026-07-28"

// legacyVersions are the MCP versions older than the stateless one that the
// endpoint still serves.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// TestDiscover_AdvertisesEverySupportedVersionAndTheTools sends the stateless
// protocol's server/discover, which a 2026-07-28 client calls before anything
// else, and checks what it learns: the versions it may use, that the server has
// tools, and which server it is talking to.
func TestDiscover_AdvertisesEverySupportedVersionAndTheTools(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	c := &rawClient{f: f, bearer: a.Token, version: newProtocol}
	var res struct {
		SupportedVersions []string `json:"supportedVersions"`
		Capabilities      struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
		Meta struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"io.modelcontextprotocol/serverInfo"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(c.rpc(t, "server/discover", nil), &res); err != nil {
		t.Fatalf("decode server/discover result: %v", err)
	}
	for _, v := range append([]string{newProtocol}, legacyVersions...) {
		if !slices.Contains(res.SupportedVersions, v) {
			t.Errorf("supportedVersions = %v, missing %s", res.SupportedVersions, v)
		}
	}
	if res.Capabilities.Tools == nil {
		t.Error("capabilities carry no tools entry; a client would not look for the tools")
	}
	if res.Meta.ServerInfo.Name != "fora-registry" {
		t.Errorf("serverInfo name = %q, want fora-registry", res.Meta.ServerInfo.Name)
	}
}

// TestTransport_IssuesNoSessionID checks that initialize, the request that
// opened a session before, no longer returns a session id. rawClient checks the
// same on every response, and sends none itself, so every other test in this
// file also shows that no session id is required.
func TestTransport_IssuesNoSessionID(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	c := &rawClient{f: f, bearer: a.Token, version: legacyVersions[0]}
	c.rpc(t, "initialize", map[string]any{
		"protocolVersion": legacyVersions[0],
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "raw", "version": "1"},
	})
}

// TestTransport_AcceptsOnlyPOST checks that an authenticated GET, which opened
// the server-to-client event stream before, and an authenticated DELETE, which
// closed a session before, are both refused with 405 and Allow: POST. The
// DELETE carries a session id to show that one is not looked up.
func TestTransport_AcceptsOnlyPOST(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	for _, tc := range []struct {
		method string
		header http.Header
	}{
		{http.MethodGet, http.Header{"Accept": {"text/event-stream"}}},
		{http.MethodDelete, http.Header{"Mcp-Session-Id": {"any-session"}}},
	} {
		resp := sendMCP(t, f, tc.method, a.Token, tc.header, "")
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", tc.method, resp.StatusCode)
		}
		if allow := resp.Header.Get("Allow"); allow != http.MethodPost {
			t.Errorf("%s: Allow = %q, want POST", tc.method, allow)
		}
	}
}

// TestTransport_RefusesAnUnsupportedProtocolVersion sends a version older than
// any the endpoint serves. The SDK refuses it with 400 and names the versions it
// does support, and no tool runs.
func TestTransport_RefusesAnUnsupportedProtocolVersion(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	resp := sendMCP(t, f, http.MethodPost, a.Token,
		http.Header{"Mcp-Protocol-Version": {"2024-01-01"}},
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Unsupported protocol version") ||
		!strings.Contains(string(body), newProtocol) {
		t.Errorf("body = %q, want the SDK's unsupported-version error naming %s", body, newProtocol)
	}
}

// rawClient speaks MCP as bare JSON-RPC POSTs at one protocol version: no
// initialize, no session id. On the stateless version each request carries the
// per-request metadata that version requires instead of a handshake.
type rawClient struct {
	f       *fixture
	bearer  string
	version string
	n       int
}

// rpc sends one request and returns its result. It fails the test on any HTTP
// or JSON-RPC error, and on a response that carries a session id.
func (c *rawClient) rpc(t *testing.T, method string, params map[string]any) json.RawMessage {
	t.Helper()
	c.n++
	if params == nil {
		params = map[string]any{}
	}
	header := http.Header{"Mcp-Protocol-Version": {c.version}}
	if c.version >= newProtocol {
		// The stateless version requires the method, and a tool call's name, as
		// HTTP headers too, so a load balancer can route without reading the body.
		header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			header.Set("Mcp-Name", name)
		}
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    c.version,
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "raw", "version": "1"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.n, "method": method, "params": params})
	if err != nil {
		t.Fatalf("marshal %s: %v", method, err)
	}
	resp := sendMCP(t, c.f, http.MethodPost, c.bearer, header, string(body))
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s at %s: status %d: %s", method, c.version, resp.StatusCode, respBody)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.Errorf("%s at %s: the response issued session id %q; a stateless endpoint issues none",
			method, c.version, sid)
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		t.Fatalf("%s at %s: decode response %q: %v", method, c.version, respBody, err)
	}
	if out.Error != nil {
		t.Fatalf("%s at %s: JSON-RPC error %d: %s", method, c.version, out.Error.Code, out.Error.Message)
	}
	return out.Result
}
