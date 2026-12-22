//go:build integration

package transport_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/account"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/directory"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/oauthserver"
)

// A sign-in whose email address the login provider has not confirmed is refused
// at the callback, and the refusal creates nothing. These tests drive it through
// the public routes (/register, /authorize, the provider, /callback) with the real
// upstream client against testutil's provider. So the claim the check reads is the
// one the client decoded from a signed ID token, including a token that carries no
// email claims at all, which Zitadel issues when the client's "User Info inside ID
// Token" setting is off, and one that carries the address but no email_verified,
// which a provider that does not send that claim issues.

const (
	developerSubject = "developer-1"
	developerEmail   = "editor@publisher.example"
	developerName    = "Edith Editor"

	// emailUnverifiedEvent is the WARN record the refusal writes.
	emailUnverifiedEvent = "identity.oauthserver.signin.email_unverified"
	// unconfirmedSentence is part of the page the refusal answers with.
	unconfirmedSentence = "has not confirmed your email address"
)

// answerAs is the provider's answer to the next sign-in: its token for the
// identity service, naming developerSubject with developerEmail, the address
// confirmed or not, and the members in omit left out.
func answerAs(provider *testutil.OIDCProvider, verified bool, omit ...string) func(string) string {
	return provider.Issuing(testutil.TokenSpec{
		Now: time.Now(), Audience: providerClientID, Subject: developerSubject,
		Email: developerEmail, EmailVerified: verified, Name: developerName, Omit: omit,
	})
}

// signInThroughProvider registers a client and runs one sign-in through the
// provider, returning the callback's answer.
func (f *authFixture) signInThroughProvider(t *testing.T) flowResp {
	t.Helper()
	return f.authorizeThenCallback(t, f.register(t), flowClientURI, pkceChallenge(t))
}

// assertUnconfirmedRefusal checks that the callback answered with the refusal
// page rather than a redirect, and that no sign-in is left to approve, so no
// authorization code can be issued for it.
func (f *authFixture) assertUnconfirmedRefusal(t *testing.T, cb flowResp) {
	t.Helper()
	if cb.status != http.StatusForbidden || !strings.Contains(string(cb.body), unconfirmedSentence) {
		t.Fatalf("callback = %d %q, want 403 saying the address is not confirmed", cb.status, cb.body)
	}
	if cb.location != "" {
		t.Fatalf("callback redirected to %q; the refusal answers with a page", cb.location)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, f.srv.URL+oauthserver.ConsentPath, nil)
	r := f.do(t, req)
	if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "no active sign-in session") {
		t.Fatalf("consent after the refusal = %d %q, want 400: no sign-in may be left to approve", r.status, r.body)
	}
}

// assertNothingServedFor checks that host serves neither a key directory nor a
// card: the documents a sign-up publishes at the address it mints.
func (f *authFixture) assertNothingServedFor(t *testing.T, host string) {
	t.Helper()
	for _, path := range []string{forawellknown.WBAPath, directory.CardPath} {
		if status, _, body := get(t, f.srv, host, path); status != http.StatusNotFound {
			t.Fatalf("%s at %s = %d %s after a refused sign-in, want 404", path, host, status, body)
		}
	}
}

// assertRefusalLogged checks the one WARN record the refusal writes: it names the
// account at the provider under the keys the console and the account table use
// (oidc_issuer, oidc_subject), so an operator can find it there, says whether the
// token carried an address, and never contains the address itself.
func assertRefusalLogged(t *testing.T, logs *testutil.LogCapture, issuer string, wantEmailClaim bool) {
	t.Helper()
	rec := logs.AssertLoggedOnce(t, emailUnverifiedEvent, "WARN")
	if rec["oidc_issuer"] != issuer || rec["oidc_subject"] != developerSubject || rec["email_claim"] != wantEmailClaim {
		t.Fatalf("refusal record = %v, want oidc_issuer %q, oidc_subject %q and email_claim %v",
			rec, issuer, developerSubject, wantEmailClaim)
	}
	logs.AssertNeverLogged(t, developerEmail, "the unconfirmed address")
}

// TestAuthFlow_CallbackRefusesAnUnconfirmedEmail refuses a sign-in whose token
// says the address is not confirmed, one whose token carries no email claims, and
// one whose token carries the address but no email_verified.
// Each is answered with the 403 page, leaves no sign-in to approve, creates no
// account, and publishes no key or card at the address the sign-up would have
// minted.
func TestAuthFlow_CallbackRefusesAnUnconfirmedEmail(t *testing.T) {
	cases := []struct {
		name           string
		omit           []string
		wantEmailClaim bool
	}{
		{name: "email_verified false", wantEmailClaim: true},
		{name: "no email claims in the ID token", omit: []string{"email", "email_verified"}},
		{name: "an address without email_verified", omit: []string{"email_verified"}, wantEmailClaim: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := testutil.StartOIDCProvider(t, nil)
			provider.Answer(answerAs(provider, false, tc.omit...))
			logs, logger := testutil.NewLogCapture()
			f := newProviderFixture(t, provider, authServerOpts{logger: logger})

			f.assertUnconfirmedRefusal(t, f.signInThroughProvider(t))

			assertRefusalLogged(t, logs, provider.URL, tc.wantEmailClaim)
			f.noDeveloperFor(t, provider.URL, developerSubject)
			f.assertNothingServedFor(t, f.subdomain)
		})
	}
}

// TestAuthFlow_CallbackRefusesAnExistingDeveloperAndChangesNothing is a developer
// who signed up before the check existed, with an address the provider never
// confirmed. Their next sign-in is refused, and nothing of theirs changes: the
// account keeps its agent, and the public card still says what it said.
func TestAuthFlow_CallbackRefusesAnExistingDeveloperAndChangesNothing(t *testing.T) {
	provider := testutil.StartOIDCProvider(t, nil)
	provider.Answer(answerAs(provider, false))
	f := newProviderFixture(t, provider, authServerOpts{})
	ctx := t.Context()

	// Arranged through the production repositories, the documented fallback (see
	// authFixture.cards for why not through the routes). The card's name is not the
	// one a sign-up would write, so a sign-up that rewrote the card would show.
	existing := "agent-exist0001." + baseZone
	if _, err := f.devs.Reserve(ctx, account.Developer{
		Issuer: provider.URL, Subject: developerSubject, Email: developerEmail, Subdomain: existing,
	}); err != nil {
		t.Fatalf("arrange the developer: %v", err)
	}
	arranged := directory.Card{
		ClientName: "An agent signed up earlier", ClientURI: "https://" + existing,
		Contacts: []string{"mailto:" + developerEmail},
	}
	if _, err := f.cards.Upsert(ctx, existing, arranged); err != nil {
		t.Fatalf("arrange the card: %v", err)
	}

	f.assertUnconfirmedRefusal(t, f.signInThroughProvider(t))

	dev, err := f.devs.BySubject(ctx, provider.URL, developerSubject)
	if err != nil || dev.Subdomain != existing {
		t.Fatalf("the account after the refusal = %+v, %v; want it unchanged, at %s", dev, err, existing)
	}
	// The agent's documents are read for the first time only now, so the document
	// cache holds no copy from before the refusal that could hide a change.
	status, _, body := get(t, f.srv, existing, directory.CardPath)
	var served directory.Card
	if status != http.StatusOK || json.Unmarshal(body, &served) != nil || !reflect.DeepEqual(served, arranged) {
		t.Fatalf("card after the refusal = %d %s, want the card as arranged: %+v", status, body, arranged)
	}
	// The arranged developer holds no key, and the refusal must not mint one: the
	// key directory at the agent's address still answers 404.
	if status, _, body := get(t, f.srv, existing, forawellknown.WBAPath); status != http.StatusNotFound {
		t.Fatalf("key directory at %s after the refusal = %d %s, want 404: no key may be minted", existing, status, body)
	}
}

// TestAuthFlow_CallbackLetsAConfirmedEmailThrough is the control for the tests
// above: the same sign-in through the same provider, with the address confirmed,
// passes the check and goes on to provision. Custody points at a mount that does
// not exist, so the sign-up stops at the key with a 503 after it has reserved the
// account. That row is the one noDeveloperFor looks for, so the refusals' "no
// account" is an answer the lookup could have contradicted. A sign-up that
// finishes is covered end to end by the e2e suite.
func TestAuthFlow_CallbackLetsAConfirmedEmailThrough(t *testing.T) {
	provider := testutil.StartOIDCProvider(t, nil)
	provider.Answer(answerAs(provider, true))
	logs, logger := testutil.NewLogCapture()
	f := newProviderFixture(t, provider, authServerOpts{keyMount: "nonexistent-outage-mount", logger: logger})

	cb := f.signInThroughProvider(t)
	if cb.status != http.StatusServiceUnavailable {
		t.Fatalf("callback = %d %q, want 503 from the key step a confirmed sign-in reaches", cb.status, cb.body)
	}
	dev, err := f.devs.BySubject(t.Context(), provider.URL, developerSubject)
	if err != nil || dev.Subdomain != f.subdomain {
		t.Fatalf("account = %+v, %v; want the one the sign-up reserved at %s", dev, err, f.subdomain)
	}
	if n := len(logs.Records(t, emailUnverifiedEvent)); n != 0 {
		t.Fatalf("a confirmed sign-in wrote %d %s records", n, emailUnverifiedEvent)
	}
}
