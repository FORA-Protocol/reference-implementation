//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// A seat publishes its own terms where its row sets them, and the environment's
// where its row holds NULL. A seat whose own value fails the check the
// environment value gets answers unavailable, and another seat in the same
// process keeps serving. This is tested by starting the Exchange, as
// production composes it, and reading each seat's manifest by its hostname.
// The registration side of the same settings is tested through the Register
// RPC in the transport package.
//
// One database for the whole test: the Exchange starts once, and every case
// reads what that one process serves.

const (
	ownTermsTenant   = "seat-own-terms.example"
	ownTermsURI      = "https://seat-own-terms.example/terms/2026-10"
	badDigestTenant  = "seat-bad-digest.example"
	badCreditTenant  = "seat-bad-credit.example"
	halfTermsTenant  = "seat-half-terms.example"
	envTermsHostname = stepTenantDomain
)

// seedSettingsTenant stores an active seat with the given own settings.
//
// Arranged through the provisioning port: the seat setup command that will
// write these columns does not exist yet, and no public surface writes them.
func seedSettingsTenant(t *testing.T, pool *pgxpool.Pool, tenant repo.NewSeat) {
	t.Helper()
	ctx := context.Background()
	if tenant.TenantID == "" {
		tenant.TenantID = "t_" + strings.Split(tenant.Domain, ".")[0]
	}
	tenant.Ed25519KeyRef = stepKeyRef
	tenant.Status = repo.TenantStatusActive
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(ctx, tx, tenant)
		return err
	})
	if err != nil {
		t.Fatalf("seed seat %s: %v", tenant.Domain, err)
	}
}

// servedTerms is what a manifest says about its seat and its terms.
type servedTerms struct {
	Domain      string `json:"domain"`
	TermsURI    string `json:"terms_uri"`
	TermsDigest string `json:"terms_digest"`
}

// expectTerms checks that host serves its manifest naming itself with the
// given terms pair. It takes no *testing.T, so concurrent requests can call it.
func expectTerms(ctx context.Context, addr, host string, want servedTerms) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/.well-known/fora.json", nil)
	if err != nil {
		return err
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: manifest = %d, want 200", host, resp.StatusCode)
	}
	var got servedTerms
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		return fmt.Errorf("%s: manifest: %w", host, err)
	}
	if got != want {
		return fmt.Errorf("%s serves %+v, want %+v", host, got, want)
	}
	return nil
}

func TestTenantSettings_EachTenantPublishesItsOwnTermsFromOneProcess(t *testing.T) {
	dsn, pool := stepDatabase(t)
	ownURI, ownDigest := ownTermsURI, testutil.RevisedTermsDigest
	seedSettingsTenant(t, pool, repo.NewSeat{Domain: ownTermsTenant, TermsURI: &ownURI, TermsDigest: &ownDigest})
	// Only the digest is its own; the resolved pair, the environment's
	// document with this digest, fails the manifest's validation.
	badDigest := "sha256:not-hex"
	seedSettingsTenant(t, pool, repo.NewSeat{Domain: badDigestTenant, TermsDigest: &badDigest})
	// Only the document is its own; the digest falls back to the
	// environment's, and the resolved pair is valid.
	halfURI := "https://seat-half-terms.example/terms"
	seedSettingsTenant(t, pool, repo.NewSeat{Domain: halfTermsTenant, TermsURI: &halfURI})
	// A currency this deployment does not bill in: the environment value would
	// fail the boot with it.
	seedSettingsTenant(t, pool, repo.NewSeat{Domain: badCreditTenant, DefaultAgentCredits: []byte(`{"GBP": "10"}`)})
	addr := stepEnv(t, dsn)
	t.Setenv("EXCHANGE_TERMS_URI", testutil.TermsURI)
	t.Setenv("EXCHANGE_TERMS_DIGEST", testutil.TermsDigest)
	t.Setenv("EXCHANGE_DEFAULT_AGENT_CREDIT", "USD=2")
	startExchange(t, addr)
	envTenant := servedTerms{envTermsHostname, testutil.TermsURI, testutil.TermsDigest}
	ownTenant := servedTerms{ownTermsTenant, ownURI, ownDigest}

	t.Run("a seat with NULL columns publishes the environment's terms", func(t *testing.T) {
		if err := expectTerms(t.Context(), addr, envTermsHostname, envTenant); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a seat with its own terms publishes them", func(t *testing.T) {
		if err := expectTerms(t.Context(), addr, ownTermsTenant, ownTenant); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a seat with one column of its own takes the other from the environment", func(t *testing.T) {
		half := servedTerms{halfTermsTenant, halfURI, testutil.TermsDigest}
		if err := expectTerms(t.Context(), addr, halfTermsTenant, half); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a seat with an invalid value answers unavailable", func(t *testing.T) {
		for _, host := range []string{badDigestTenant, badCreditTenant} {
			status, body := getAs(t, addr, host, "/.well-known/fora.json")
			if status != http.StatusServiceUnavailable {
				t.Errorf("%s: manifest = %d %q, want 503", host, status, body)
			}
			// The whole seat is unavailable, not only its manifest: a route
			// that does not exist answers 503 from the seat check, before
			// routing would answer 404.
			if status, _ := getAs(t, addr, host, "/no-such-route"); status != http.StatusServiceUnavailable {
				t.Errorf("%s: an unknown route = %d, want 503", host, status)
			}
			// It never publishes the environment's terms instead.
			if strings.Contains(body, testutil.TermsDigest) || strings.Contains(body, testutil.TermsURI) {
				t.Errorf("%s: answered with the environment's terms: %q", host, body)
			}
		}
	})
	t.Run("both serving seats answer concurrent requests with their own terms", func(t *testing.T) {
		const perTenant = 10
		errs := make(chan error, 2*perTenant)
		var wg sync.WaitGroup
		for range perTenant {
			wg.Add(2)
			go func() {
				defer wg.Done()
				errs <- expectTerms(t.Context(), addr, envTermsHostname, envTenant)
			}()
			go func() {
				defer wg.Done()
				errs <- expectTerms(t.Context(), addr, ownTermsTenant, ownTenant)
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})
}
