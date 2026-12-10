//go:build integration

package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/auth"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
)

// The sign-in on two console hostnames. Each hostname signs people in through
// its own login client, and nothing a sign-in or a session leaves on one
// hostname opens the other.

// TestSignIn_ReturnsToTheHostnameItStartedOn signs in on each hostname. The
// sign-in goes through that hostname's own login client, comes back to the
// callback on the same hostname, and lands on that hostname's home page.
func TestSignIn_ReturnsToTheHostnameItStartedOn(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	providers := map[string]string{
		f.currentHost():   f.upstream.authorizeBase,
		secondConsoleHost: f.secondUpstream(t).authorizeBase,
	}
	for host, provider := range providers {
		t.Run(host, func(t *testing.T) {
			visited, status, body := f.walkSignIn(t, host)
			if status != http.StatusOK {
				t.Fatalf("the sign-in on %s ended with %d: %s", host, status, head(body))
			}
			if len(visited) < 4 || !strings.HasPrefix(visited[1].String(), provider+"?") {
				t.Fatalf("the sign-in on %s did not go through its own client %s: %v", host, provider, visited)
			}
			callback, landing := visited[2], visited[3]
			if callback.Path != auth.CallbackPath || callback.Hostname() != host {
				t.Fatalf("the sign-in on %s came back to %s", host, callback)
			}
			if landing.Path != web.HomePath || landing.Hostname() != host {
				t.Fatalf("the sign-in on %s landed on %s, want its own home", host, landing)
			}
		})
	}
}

// TestSignIn_RefusesACallbackOnAnotherHostname starts a sign-in on the
// current hostname and carries its flow cookie and its state to the second
// hostname's callback. The second hostname sends the browser back to its own
// sign-in and sets no session, and its provider is never asked to exchange the
// code: the hostname is checked before the exchange. The same state is still
// good on the hostname it started on, so it is the hostname that was refused.
func TestSignIn_RefusesACallbackOnAnotherHostname(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	start := f.doOn(t, f.currentHost(), "", http.MethodGet, auth.LoginPath, nil)
	_ = start.Body.Close()
	flow := onlyCookie(t, start)
	requireHostOnly(t, flow)
	state := mustParse(t, start.Header.Get("Location")).Query().Get("state")
	callback := auth.CallbackPath + "?code=test-code&state=" + url.QueryEscape(state)

	f.client.Jar.SetCookies(mustParse(t, f.originOn(secondConsoleHost)),
		[]*http.Cookie{{Name: flow.Name, Value: flow.Value}})
	refused := f.doOn(t, secondConsoleHost, "", http.MethodGet, callback, nil)
	if refused.StatusCode != http.StatusFound || refused.Header.Get("Location") != auth.LoginPath {
		t.Fatalf("the callback on the other hostname = %d to %q, want a restart at %s",
			refused.StatusCode, refused.Header.Get("Location"), auth.LoginPath)
	}
	_ = refused.Body.Close()
	requireNoSessionSet(t, refused)
	if n := f.secondUpstream(t).exchanged.Load(); n != 0 {
		t.Fatalf("the second hostname's provider was asked to exchange %d codes, want none", n)
	}
	f.requireSignInOn(t, secondConsoleHost)

	done := f.doOn(t, f.currentHost(), "", http.MethodGet, callback, nil)
	_ = done.Body.Close()
	if done.StatusCode != http.StatusFound || done.Header.Get("Location") != web.HomePath {
		t.Fatalf("the callback on the hostname the sign-in started on = %d to %q",
			done.StatusCode, done.Header.Get("Location"))
	}
	for _, c := range done.Cookies() {
		if c.Name == auth.SessionCookie {
			requireHostOnly(t, c)
		}
	}
}

// TestSignIn_RefusesATokenIssuedToAnotherClient has the second hostname's
// provider issue a token to the current hostname's client, and then one that
// names no client. Both end in the error page with no session.
func TestSignIn_RefusesATokenIssuedToAnotherClient(t *testing.T) {
	for name, azp := range map[string]string{"another tenant's client": testClientID, "no azp": ""} {
		t.Run(name, func(t *testing.T) {
			f := startTenantsConsole(t, verifiedClaims())
			f.loadSecond(t)
			f.secondUpstream(t).clientID = azp
			_, status, body := f.walkSignIn(t, secondConsoleHost)
			if status != http.StatusInternalServerError || !strings.Contains(body, signInFailed) {
				t.Fatalf("the sign-in ended with %d: %s", status, head(body))
			}
			f.requireSignInOn(t, secondConsoleHost)
		})
	}
}

// TestSignIn_ReadsTheAuthorizedPartyFromTheRealToken signs in through the
// real provider client, whose tokens name the console's client as their azp
// unless a case changes it. A token issued to another client, or naming none,
// records no account and opens no session.
func TestSignIn_ReadsTheAuthorizedPartyFromTheRealToken(t *testing.T) {
	provider := testutil.StartOIDCProvider(t, nil)
	issued := func(azp string) func(string) string {
		return func(nonce string) string {
			claims := provider.Claims(time.Now(), consoleClient, "publisher-1", nonce)
			claims.Email, claims.EmailVerified, claims.AuthorizedParty = "editor@publisher.example", true, azp
			return provider.Sign(provider.Key, provider.KeyID, claims)
		}
	}
	for name, azp := range map[string]string{"issued to the identity service": identityClient, "naming no client": ""} {
		t.Run(name, func(t *testing.T) {
			accounts := &recordingAccounts{}
			f := startConsole(t, verifiedClaims(), throughProvider(t, provider, accounts, testutil.DiscardLogger()))
			provider.Answer(issued(azp))
			if status, body := f.get(t, auth.LoginPath); status != http.StatusInternalServerError ||
				!strings.Contains(body, signInFailed) {
				t.Fatalf("the sign-in ended with %d: %s", status, head(body))
			}
			if n := accounts.upserts.Load(); n != 0 {
				t.Fatalf("a refused sign-in recorded %d accounts", n)
			}
			f.requireNoSession(t)
		})
	}
	t.Run("issued to the console", func(t *testing.T) {
		f := startConsole(t, verifiedClaims(), throughProvider(t, provider, &recordingAccounts{}, testutil.DiscardLogger()))
		provider.Answer(issued(consoleClient))
		f.signIn(t)
		if !f.signedIn(t) {
			t.Fatal("a token issued to the console's own client did not sign the person in")
		}
	})
}

// TestSignIn_ASessionStaysOnItsHostname signs in on the current hostname. The
// browser does not send that session to the second hostname, which sends it
// to sign in.
func TestSignIn_ASessionStaysOnItsHostname(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	f.signIn(t)
	if !f.signedIn(t) {
		t.Fatal("the sign-in on the current hostname opened no session")
	}
	f.requireSignInOn(t, secondConsoleHost)
}

// TestSignIn_SignOutOnTheSecondHostnameUsesItsOwnClient signs out on the
// second hostname. The browser goes to the logout address of the second
// hostname's own client, which is told to return to that hostname's
// signed-out page, and the session there is gone.
func TestSignIn_SignOutOnTheSecondHostnameUsesItsOwnClient(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	b := f.onSecond(t, harmoniaClaims())
	status, location := b.postFor(t, auth.LogoutPath, signOutForm,
		http.Header{"Sec-Fetch-Site": {"same-origin"}, "Origin": {b.server.URL}})
	if status != http.StatusSeeOther {
		t.Fatalf("the sign-out = %d, want %d", status, http.StatusSeeOther)
	}
	logout := mustParse(t, location)
	if base := f.secondUpstream(t).endSessionBase; !strings.HasPrefix(location, base+"?") {
		t.Fatalf("the sign-out went to %s, not to the second client's logout %s", location, base)
	}
	if back := logout.Query().Get("post_logout_redirect_uri"); back != b.server.URL+auth.SignedOutPath {
		t.Fatalf("the sign-out returns to %q, want %q", back, b.server.URL+auth.SignedOutPath)
	}
	if b.signedIn(t) {
		t.Fatal("the sign-out left the session open")
	}
}

// TestSignIn_RefusesAPostFromTheOtherHostname covers the cross-origin
// protection between the two hostnames: each refuses a POST the other's page
// caused, and accepts one from its own page.
func TestSignIn_RefusesAPostFromTheOtherHostname(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	f.signIn(t)
	b := f.onSecond(t, harmoniaClaims())
	crossSite := func(origin string) http.Header {
		return http.Header{"Sec-Fetch-Site": {"cross-site"}, "Origin": {origin}}
	}

	if status, body := f.post(
		t,
		web.APIPublisherPath,
		businessCall,
		crossSite(b.server.URL),
	); status != http.StatusForbidden {
		t.Fatalf("a POST to the current hostname from the second one = %d: %s", status, head(body))
	}
	// An older browser sends only the Origin header, which names the second
	// hostname while the Host names the current one.
	old := f.doOn(t, strings.TrimPrefix(f.server.URL, "http://"), b.server.URL, http.MethodPost,
		web.APIPublisherPath, strings.NewReader(businessCall.body))
	_ = old.Body.Close()
	if old.StatusCode != http.StatusForbidden {
		t.Fatalf("an Origin-only POST to the current hostname from the second one = %d", old.StatusCode)
	}
	if f.mine(t).Registered {
		t.Fatal("a POST from the second hostname registered a publisher on the current one")
	}
	// The current tenant's own origin is CONSOLE_PUBLIC_ORIGIN. It is trusted
	// nowhere beyond its own Host, so it cannot change the second tenant.
	if status, body := b.post(
		t,
		web.APIPublisherPath,
		businessCall,
		crossSite(f.server.URL),
	); status != http.StatusForbidden {
		t.Fatalf("a POST to the second hostname from the current tenant's public origin = %d: %s", status, head(body))
	}
	fromCurrent := f.doOn(t, secondConsoleHost, f.server.URL, http.MethodPost,
		web.APIPublisherPath, strings.NewReader(businessCall.body))
	_ = fromCurrent.Body.Close()
	if fromCurrent.StatusCode != http.StatusForbidden {
		t.Fatalf("an Origin-only POST to the second hostname from the current tenant = %d", fromCurrent.StatusCode)
	}
	if status, body := b.post(
		t,
		web.APIPublisherPath,
		businessCall,
		crossSite("http://console.third.example"),
	); status != http.StatusForbidden {
		t.Fatalf("a POST to the second hostname from another one = %d: %s", status, head(body))
	}
	if id := b.secondRegistrations(t).PublisherID; id != "" {
		t.Fatalf("a POST from another hostname registered publisher %s on the second one", id)
	}
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}, "Origin": {b.server.URL}}
	if status, body := b.post(t, web.APIPublisherPath, businessCall, same); status != http.StatusOK {
		t.Fatalf("a POST to the second hostname from its own page = %d: %s", status, head(body))
	}
	if b.secondRegistrations(t).PublisherID == "" {
		t.Fatal("a POST from the second hostname's own page registered no publisher")
	}
}

// TestSignIn_AForgedReturnStaysOnTheConsole starts a sign-in on each hostname
// with a return address that points off the console. The sign-in lands on
// that hostname's own home page instead.
func TestSignIn_AForgedReturnStaysOnTheConsole(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	for _, host := range []string{f.currentHost(), secondConsoleHost} {
		for _, next := range []string{"https://elsewhere.example/home", "//elsewhere.example/home"} {
			t.Run(host+" "+next, func(t *testing.T) {
				visited, _, _ := f.walkSignInFrom(t, host, auth.LoginPath+"?next="+url.QueryEscape(next))
				landing := visited[len(visited)-1]
				for i, u := range visited {
					if u.Path == auth.CallbackPath && i+1 < len(visited) {
						landing = visited[i+1]
					}
				}
				if landing.Hostname() != host || landing.Path != web.HomePath {
					t.Fatalf("a sign-in carrying ?next=%s landed on %s", next, landing)
				}
			})
		}
	}
}

// TestSignIn_AHostnameWithNoClientIsUnavailable names the second hostname in
// two files, so the console loads no login client for it. Its sign-in answers
// 503 and starts no flow.
func TestSignIn_AHostnameWithNoClientIsUnavailable(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.addSecondTenant(t)
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "secret-1"))
	f.writeCredentials(t, "duplicate.json", f.secondCredentials("console-duplicate", "secret-2"))
	f.refresh(t)
	resp := f.doOn(t, secondConsoleHost, "", http.MethodGet, auth.LoginPath, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the sign-in on a hostname with no client = %d, want 503", resp.StatusCode)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatalf("the refused sign-in set cookies: %v", resp.Cookies())
	}
}

// walkSignIn signs the fixture's browser in on host, following every
// redirect. It returns every address the browser visited, in order, and the
// last answer's status and body.
func (f *consoleFixture) walkSignIn(t *testing.T, host string) ([]*url.URL, int, string) {
	t.Helper()
	return f.walkSignInFrom(t, host, auth.LoginPath)
}

// walkSignInFrom is walkSignIn starting at path.
func (f *consoleFixture) walkSignInFrom(t *testing.T, host, path string) ([]*url.URL, int, string) {
	t.Helper()
	var visited []*url.URL
	browser := &http.Client{
		Jar: f.client.Jar, Transport: f.client.Transport,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			visited = append(visited, req.URL)
			return nil
		},
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.originOn(host)+path, http.NoBody)
	if err != nil {
		t.Fatalf("build the sign-in on %s: %v", host, err)
	}
	visited = append(visited, req.URL)
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatalf("sign in on %s: %v", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return visited, resp.StatusCode, readAll(t, resp)
}

// requireSignInOn fails the test if the browser holds a session for host, or
// if host's home page does not send it to sign in.
func (f *consoleFixture) requireSignInOn(t *testing.T, host string) {
	t.Helper()
	for _, c := range f.client.Jar.Cookies(mustParse(t, f.originOn(host))) {
		if c.Name == auth.SessionCookie && c.Value != "" {
			t.Fatalf("the browser holds a session on %s", host)
		}
	}
	resp := f.doOn(t, host, "", http.MethodGet, web.HomePath, nil)
	_ = resp.Body.Close()
	if to := mustParse(t, resp.Header.Get("Location")); resp.StatusCode != http.StatusFound || to.Path != auth.LoginPath {
		t.Fatalf("home on %s = %d to %s, want the sign-in", host, resp.StatusCode, to)
	}
}

// postFor is post answering the status and the Location header.
func (f *consoleFixture) postFor(t *testing.T, path string, body postBody, hdr http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+path, strings.NewReader(body.body))
	if err != nil {
		t.Fatalf("build POST %s: %v", path, err)
	}
	req.Header = hdr.Clone()
	req.Header.Set("Content-Type", body.contentType)
	resp, err := f.noRedirect().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// onlyCookie is the one cookie an answer sets.
func onlyCookie(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	if cs := resp.Cookies(); len(cs) == 1 {
		return cs[0]
	}
	t.Fatalf("the answer set %d cookies, want 1: %v", len(resp.Cookies()), resp.Cookies())
	return nil
}

// requireHostOnly fails the test if a cookie names a Domain, which would send
// it to other hostnames too.
func requireHostOnly(t *testing.T, c *http.Cookie) {
	t.Helper()
	if c.Domain != "" {
		t.Fatalf("cookie %s names the domain %q; it must be host-only", c.Name, c.Domain)
	}
}

// requireNoSessionSet fails the test if an answer sets a session cookie.
func requireNoSessionSet(t *testing.T, resp *http.Response) {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie && c.Value != "" {
			t.Fatal("the answer set a session cookie")
		}
	}
}
