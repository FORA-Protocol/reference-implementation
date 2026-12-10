package testutil

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/guardedfetch"
)

// The SDK's guarded client refuses a request in one of three places, and each
// refusal names its guard only in its text: the pinned SDK exports no sentinel
// for them. A test that names the guard it watched refuse therefore matches the
// text, and the text is written here once, so an SDK rewording is one edit.
//
// Each helper matches the full dial-time message, so it accepts its own guard's
// refusal and no other. The address message names the peer's host, which
// neither scheme refusal does. The scheme check on a redirect says "refusing
// redirect to disallowed scheme", which does not contain the dial-time scheme
// message, so a test of the dial-time scheme guard cannot pass on a redirect
// refusal. TestGuardRefusalMatchers_TellTheThreeRefusalsApart feeds each
// matcher all three of the SDK's refusals and fails if either property breaks.
const (
	addressGuardRefusal = `refusing to dial %q (SSRF guard)`
	schemeGuardRefusal  = `refusing to dial disallowed scheme %q (SSRF guard)`
)

// AssertAddressGuardRefusal fails unless err is the address guard refusing to
// dial peer's host. Without that guard the dial to an httptest peer succeeds,
// and the request fails or succeeds for some other reason, so the text is what
// tells a guard refusal from a handshake or status failure.
func AssertAddressGuardRefusal(tb testing.TB, err error, peer *httptest.Server) {
	tb.Helper()
	AssertAddressGuardRefusalText(tb, errorText(tb, err, "address guard"), peer)
}

// AssertAddressGuardRefusalText is AssertAddressGuardRefusal for a refusal the
// caller holds only as text: a log field, a stored failure reason, or a tool
// error message that carried the SDK's error across a boundary.
func AssertAddressGuardRefusalText(tb testing.TB, text string, peer *httptest.Server) {
	tb.Helper()
	host, _, splitErr := net.SplitHostPort(peer.Listener.Addr().String())
	if splitErr != nil {
		tb.Fatalf("peer address %q: %v", peer.Listener.Addr(), splitErr)
	}
	assertRefusal(tb, text, fmt.Sprintf(addressGuardRefusal, host), "address guard")
}

// AssertSchemeGuardRefusal fails unless err is the scheme guard refusing to send
// the first request of a fetch over scheme, before anything is dialled.
func AssertSchemeGuardRefusal(tb testing.TB, err error, scheme string) {
	tb.Helper()
	AssertSchemeGuardRefusalText(tb, errorText(tb, err, "scheme guard"), scheme)
}

// AssertSchemeGuardRefusalText is AssertSchemeGuardRefusal for a refusal the
// caller holds only as text.
func AssertSchemeGuardRefusalText(tb testing.TB, text, scheme string) {
	tb.Helper()
	assertRefusal(tb, text, fmt.Sprintf(schemeGuardRefusal, scheme), "scheme guard")
}

// AssertGetRefusedByAddressGuard sends c one GET to rawURL and fails unless the
// address guard refuses to dial peer's host.
func AssertGetRefusedByAddressGuard(tb testing.TB, c guardedfetch.HTTPDoer, rawURL string, peer *httptest.Server) {
	tb.Helper()
	AssertAddressGuardRefusal(tb, sendGet(tb, c, rawURL), peer)
}

// AssertGetRefusedBySchemeGuard sends c one GET to rawURL and fails unless the
// scheme guard refuses rawURL's scheme before anything is dialled.
func AssertGetRefusedBySchemeGuard(tb testing.TB, c guardedfetch.HTTPDoer, rawURL string) {
	tb.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		tb.Fatalf("parse %q: %v", rawURL, err)
	}
	AssertSchemeGuardRefusal(tb, sendGet(tb, c, rawURL), u.Scheme)
}

// sendGet sends c one GET to rawURL and returns the error Do answered. A
// response that does come back, from a client that should have refused, is
// closed here, so no caller has to remember to.
func sendGet(tb testing.TB, c guardedfetch.HTTPDoer, rawURL string) error {
	tb.Helper()
	req, err := http.NewRequestWithContext(tb.Context(), http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		tb.Fatalf("request %q: %v", rawURL, err)
	}
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

// errorText is err's message. It fails the test when err is nil, because then
// nothing refused.
func errorText(tb testing.TB, err error, guard string) string {
	tb.Helper()
	if err == nil {
		tb.Fatalf("no error; want the %s's refusal", guard)
	}
	return err.Error()
}

func assertRefusal(tb testing.TB, text, want, guard string) {
	tb.Helper()
	if !strings.Contains(text, want) {
		tb.Errorf("refusal = %q; want the %s's refusal %q", text, guard, want)
	}
}
