package oidcup_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// New refuses an incomplete config before it attempts discovery, so these cases
// need no provider at all. Discovery itself runs against testutil's provider in
// the tests below, and against a real Zitadel in the e2e suite.
func TestNew_RejectsIncompleteConfig(t *testing.T) {
	cases := map[string]oidcup.Config{
		"no issuer":       {ClientID: "c", RedirectURL: "https://auth.example/callback"},
		"no client id":    {Issuer: "https://idp.example", RedirectURL: "https://auth.example/callback"},
		"no redirect":     {Issuer: "https://idp.example", ClientID: "c"},
		"all three unset": {},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := oidcup.New(context.Background(), cfg); err == nil {
				t.Fatalf("New(%+v) = nil error, want a validation failure", cfg)
			}
		})
	}
}

// The logout address is the provider's end_session_endpoint with this client
// and the post-logout address the person goes back to; a provider that
// advertises no endpoint yields none, and the caller ends only its own session.
func TestZitadel_LogoutURL(t *testing.T) {
	cfg := oidcup.Config{ClientID: "console", ClientSecret: "s", RedirectURL: "https://console.example/auth/callback"}

	cfg.Issuer = testutil.StartOIDCProvider(
		t,
		map[string]string{"end_session_endpoint": "https://idp.example/oidc/v1/end_session"},
	).URL
	z, err := oidcup.New(t.Context(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := url.Parse(z.LogoutURL("https://console.example/signed-out"))
	if err != nil {
		t.Fatalf("logout url: %v", err)
	}
	q := got.Query()
	if got.Scheme+"://"+got.Host+got.Path != "https://idp.example/oidc/v1/end_session" ||
		q.Get("client_id") != "console" || q.Get("post_logout_redirect_uri") != "https://console.example/signed-out" {
		t.Fatalf("logout url = %s", got)
	}

	cfg.Issuer = testutil.StartOIDCProvider(t, nil).URL
	z, err = oidcup.New(t.Context(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if u := z.LogoutURL("https://console.example/signed-out"); u != "" {
		t.Fatalf("a provider with no end_session_endpoint gave %q", u)
	}
}

// An ID token that carries no email_verified member reads as an address the
// provider has not confirmed, whether or not it carries the address itself. The
// token without either claim is the one Zitadel issues when the client's "User
// Info inside ID Token" is off; the one with the address alone comes from a
// provider that does not send email_verified. A caller that refuses an
// unconfirmed address must refuse both. The token that says true is the control:
// without it, a parser that never read the claim would pass.
func TestZitadel_ExchangeReadsAnAbsentEmailVerifiedAsUnconfirmed(t *testing.T) {
	provider := testutil.StartOIDCProvider(t, nil)
	z := provider.ClientFor(t, "identity", "https://id.example/callback")
	cases := []struct {
		name         string
		omit         []string
		wantEmail    string
		wantVerified bool
	}{
		{name: "neither email nor email_verified", omit: []string{"email", "email_verified"}},
		{name: "an address without email_verified", omit: []string{"email_verified"}, wantEmail: "dev@acme.example"},
		{name: "email_verified true", wantEmail: "dev@acme.example", wantVerified: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const nonce = "sign-in-nonce"
			provider.Answer(provider.Issuing(testutil.TokenSpec{
				Now: time.Now(), Audience: "identity", Subject: "developer-1",
				Email: "dev@acme.example", EmailVerified: true, Omit: tc.omit,
				// No authorize request comes before this exchange, so the provider
				// has recorded no nonce: the token carries the one the exchange checks.
				Change: func(c *testutil.IDTokenClaims) { c.Nonce = nonce },
			}))
			got, err := z.Exchange(t.Context(), "provider-code", "verifier", nonce)
			if err != nil {
				t.Fatalf("Exchange: %v", err)
			}
			if got.Email != tc.wantEmail || got.EmailVerified != tc.wantVerified {
				t.Fatalf("claims = email %q, email_verified %v; want %q, %v",
					got.Email, got.EmailVerified, tc.wantEmail, tc.wantVerified)
			}
		})
	}
}
