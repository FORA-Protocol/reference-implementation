//go:build integration

package mcp_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/signup"
)

// fixedSlug mints one chosen slug, so a test can read the agent's address
// before sign-up names it.
type fixedSlug string

func (s fixedSlug) New() (string, error) { return string(s), nil }

// shortWait bounds the address checks below.
const shortWait = 3 * time.Second

// Sign-up drops the server's cached documents for the new agent before it waits
// on the agent's address, so what the address serves is the directory the
// earlier steps published, not an absence the server remembered from a read
// made before the agent existed.
func TestSignIn_WaitsOnTheAddressAfterDroppingItsRememberedAbsence(t *testing.T) {
	f := newFixture(t)
	const slug = "agent-cachedab"
	host := slug + "." + baseZone

	reader := testutil.TLSFrontClient(t, f.srv.Listener.Addr().String())
	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		resolvers.WBADirectoryURL("https", host),
		http.NoBody,
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := reader.Do(req)
	if err != nil {
		t.Fatalf("read before sign-up: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("before sign-up the address answered %d, want 404", resp.StatusCode)
	}

	signUp := f.newSignUp(t, f.signUpConfig(fixedSlug(slug), f.addressCheck(t, f.srv, shortWait)))
	sub, err := signUp.SignIn(t.Context(), claimsFor("address-wait"))
	if err != nil {
		t.Fatalf("SignIn: %v: the address kept serving the absence remembered before sign-up", err)
	}
	if sub != host {
		t.Errorf("SignIn handed out %q, want %q", sub, host)
	}
}

// An agent whose address serves no directory is not handed out.
func TestSignIn_HandsOutNoAgentWhoseAddressServesNothing(t *testing.T) {
	f := newFixture(t)
	nothing := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(nothing.Close)

	signUp := f.newSignUp(t, f.signUpConfig(signup.RandomSlugGen{}, f.addressCheck(t, nothing, shortWait)))
	sub, err := signUp.SignIn(t.Context(), claimsFor("address-wait"))
	if !errors.Is(err, signup.ErrAddressUnavailable) {
		t.Fatalf("SignIn = (%q, %v), want ErrAddressUnavailable", sub, err)
	}
	if sub != "" {
		t.Errorf("SignIn handed out %q although its address served nothing", sub)
	}
}

// Sign-up cannot be built without an address check. Every other dependency is
// the fixture's real one, so the refusal can come from nothing else.
func TestSignUpNew_RefusesAMissingAddressCheck(t *testing.T) {
	f := newFixture(t)
	if _, err := signup.New(f.signUpConfig(signup.RandomSlugGen{}, nil)); err == nil {
		t.Fatal("signup.New with no address check returned no error")
	}
}
