//go:build integration

package transport_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/oauthserver"
)

// Negatives that end before a developer is signed up: they reject before the
// upstream is ever called, or drive a callback failure a real Zitadel cannot
// stage on demand.

func TestAuthFlow_AuthorizeRejectsUnregisteredRedirect(t *testing.T) {
	f := newAuthFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// A loopback URL that is well-formed but was never registered for this client
	// must be refused outright — no redirect, no leaked code, upstream never called.
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID},
		"redirect_uri": {"http://127.0.0.1:9999/evil"}, "state": {"s"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	r := f.getAuthorize(t, q)
	if r.status != http.StatusBadRequest {
		t.Fatalf("authorize with unregistered redirect = %d, want 400", r.status)
	}
	if r.location != "" {
		t.Fatalf("a rejected authorize must not redirect; got Location %q", r.location)
	}
	// The reject happens before the upstream leg is built, so AuthCodeURL — which
	// records the state on the fake — was never called.
	if up, ok := f.up.(*fakeUpstream); ok && up.state != "" {
		t.Fatalf("upstream was contacted despite the unregistered redirect (state %q)", up.state)
	}
}

func TestAuthFlow_CallbackRejectsUpstreamFailure(t *testing.T) {
	f := newFailingUpstreamFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// The upstream (Zitadel) exchange fails; the callback must surface an error,
	// not redirect, and provision no developer identity. This is the case a real,
	// well-behaved Zitadel cannot reproduce, so it keeps the fake.
	cb := f.authorizeThenCallback(t, clientID, flowClientURI, challenge)
	if cb.status != http.StatusBadGateway {
		t.Fatalf("callback on upstream failure = %d, want 502", cb.status)
	}
	if cb.location != "" {
		t.Fatalf("a failed callback must not redirect; got Location %q", cb.location)
	}
	f.noDeveloperProvisioned(t)
}

func TestAuthFlow_CallbackRejectsStateMismatch(t *testing.T) {
	f := newAuthFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// Authorize to seal the flow cookie (the client jar keeps it), then return to
	// /callback with a state that does not match the sealed upstream state — the
	// CSRF / session-binding control the ticket names as "bad state". The sealed
	// state is server-minted randomness, so any fixed value here mismatches.
	f.startAuthorize(t, clientID, flowClientURI, challenge)

	cb := url.Values{"code": {"upstream-code"}, "state": {"not-the-sealed-state"}}
	creq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		f.srv.URL+oauthserver.CallbackPath+"?"+cb.Encode(), nil)
	r := f.do(t, creq)
	if r.status != http.StatusBadRequest {
		t.Fatalf("callback with mismatched state = %d, want 400", r.status)
	}
	if r.location != "" {
		t.Fatalf("a state-mismatch callback must not redirect; got Location %q", r.location)
	}
	f.noDeveloperProvisioned(t)
}

func TestAuthFlow_CallbackRejectsUpstreamDenial(t *testing.T) {
	f := newAuthFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// Authorize to seal the flow cookie; the fake records the server-minted upstream
	// state so the callback's state check passes and we reach the denial branch.
	f.startAuthorize(t, clientID, flowClientURI, challenge)
	up, ok := f.up.(*fakeUpstream)
	if !ok {
		t.Fatal("expected the fake upstream fixture")
	}

	// The user denies consent at Zitadel: the upstream redirects to /callback with
	// error=access_denied. The handler must send a fixed access_denied back to the
	// client — not reflect the raw upstream string — and provision no developer.
	cb := url.Values{"error": {"access_denied"}, "state": {up.state}}
	creq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		f.srv.URL+oauthserver.CallbackPath+"?"+cb.Encode(), nil)
	r := f.do(t, creq)
	if got := clientRedirectQuery(t, r).Get("error"); got != "access_denied" {
		t.Fatalf("denial error param = %q, want access_denied", got)
	}
	f.noDeveloperProvisioned(t)
}

func TestAuthFlow_RegisterRejectsBadRedirectURIs(t *testing.T) {
	f := newAuthFixture(t)
	// The open-redirect guard: DCR must reject any redirect_uri that is not https or a
	// loopback http URL, and must reject a fragment — the exact predicate the gosec
	// G710 exclusion trusts.
	for _, bad := range []string{
		"myapp://cb",             // custom (non-http/https) scheme
		"http://evil.com/cb",     // non-loopback http host
		"https://x.example/cb#f", // carries a fragment
	} {
		body := `{"redirect_uris":["` + bad + `"],"client_name":"x"}`
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost,
			f.srv.URL+oauthserver.RegisterPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r := f.do(t, req)
		if r.status != http.StatusBadRequest {
			t.Errorf("register %q = %d, want 400", bad, r.status)
		}
		if !strings.Contains(string(r.body), "invalid_redirect_uri") {
			t.Errorf("register %q body = %s, want invalid_redirect_uri", bad, r.body)
		}
	}
}

func TestAuthFlow_AuthorizeRejectsBadParams(t *testing.T) {
	f := newAuthFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// Once the client and redirect_uri are trusted, a malformed request is reported by
	// redirecting to the client with an OAuth error (RFC 6749 §4.1.2.1), not a 400 —
	// and the upstream is never contacted for a request that cannot proceed.
	cases := []struct {
		name    string
		params  url.Values
		wantErr string
	}{
		{
			"unsupported response_type",
			url.Values{
				"response_type": {"token"}, "client_id": {clientID}, "redirect_uri": {flowClientURI},
				"state": {"s"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
			},
			"unsupported_response_type",
		},
		{
			"missing code_challenge",
			url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {flowClientURI}, "state": {"s"}},
			"invalid_request",
		},
		{
			"non-S256 challenge method",
			url.Values{
				"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {flowClientURI},
				"state": {"s"}, "code_challenge": {challenge}, "code_challenge_method": {"plain"},
			},
			"invalid_request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := clientRedirectQuery(t, f.getAuthorize(t, tc.params))
			if got := q.Get("error"); got != tc.wantErr {
				t.Errorf("%s error = %q, want %q", tc.name, got, tc.wantErr)
			}
			if up, ok := f.up.(*fakeUpstream); ok && up.state != "" {
				t.Errorf("%s: upstream was contacted for a malformed request (state %q)", tc.name, up.state)
			}
		})
	}
}

func TestAuthFlow_AuthorizeRejectsUnknownClient(t *testing.T) {
	f := newAuthFixture(t)
	challenge := pkceChallenge(t)

	// No /register: this client_id was never registered. Until the client is trusted
	// no error may be redirected, so it is a plain 400, not a redirect.
	r := f.getAuthorize(t, url.Values{
		"response_type": {"code"}, "client_id": {"mcp-never-registered"}, "redirect_uri": {flowClientURI},
		"state": {"s"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	})
	if r.status != http.StatusBadRequest {
		t.Fatalf("authorize with unknown client = %d, want 400", r.status)
	}
	if r.location != "" {
		t.Fatalf("an unknown client must not redirect; got %q", r.location)
	}
}

func TestAuthFlow_TokenRejectsMalformedRequests(t *testing.T) {
	f := newAuthFixture(t)
	cases := []struct {
		name    string
		vals    url.Values
		wantErr string
	}{
		{
			"unsupported grant_type",
			url.Values{"grant_type": {"password"}, "code": {"x"}, "code_verifier": {"y"}},
			"unsupported_grant_type",
		},
		{"missing code", url.Values{"grant_type": {"authorization_code"}, "code_verifier": {"y"}}, "invalid_request"},
		{"missing code_verifier", url.Values{"grant_type": {"authorization_code"}, "code": {"x"}}, "invalid_request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := f.postToken(t, tc.vals)
			if r.status != http.StatusBadRequest {
				t.Fatalf("%s = %d, want 400", tc.name, r.status)
			}
			if !strings.Contains(string(r.body), tc.wantErr) {
				t.Errorf("%s body = %s, want %s", tc.name, r.body, tc.wantErr)
			}
		})
	}

	// A body that will not URL-decode must be rejected at parse time.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost,
		f.srv.URL+oauthserver.TokenPath, strings.NewReader("%zz"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if r := f.do(t, req); r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "invalid_request") {
		t.Fatalf("malformed token body = %d body %s, want 400 invalid_request", r.status, r.body)
	}
}

func TestAuthFlow_CallbackServesUnavailableOnKeystoreOutage(t *testing.T) {
	f := newKeystoreOutageFixture(t)
	challenge := pkceChallenge(t)
	clientID := f.register(t)

	// Provisioning mints the agent's first key via the Vault keystore. With custody
	// unavailable, SignIn returns a wrapped keystore.ErrUnavailable and /callback must
	// answer a retryable 503 (the cross-backend outage mapping), not a bare 500.
	cb := f.authorizeThenCallback(t, clientID, flowClientURI, challenge)
	if cb.status != http.StatusServiceUnavailable {
		t.Fatalf("callback with keystore unavailable = %d, want 503", cb.status)
	}
	if cb.location != "" {
		t.Fatalf("a failed callback must not redirect; got %q", cb.location)
	}
	// Sign-up reserved the account before custody failed, so the row is under the
	// key noDeveloperProvisioned looks up: this is that check's positive control.
	if _, err := f.devs.BySubject(t.Context(), stubUpstreamIssuer, stubUpstreamSubject); err != nil {
		t.Fatalf("the reserved developer is not under the upstream's identity: %v", err)
	}
}
