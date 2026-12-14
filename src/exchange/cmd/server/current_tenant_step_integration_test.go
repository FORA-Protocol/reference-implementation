//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // the database/sql driver the test container helper uses

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The one-time current-seat step runs inside Exchange startup, so it is tested
// by starting the Exchange: run() against a real database that holds the
// current seat, as a deployment's database does when the new Exchange first
// starts. Each test, and each subtest, resets the package's shared database
// first, so the step's record from an earlier start never reaches a later one.

const (
	stepTenantID     = "t_current"
	stepTenantDomain = "exchange.example"
	stepKeyRef       = "exchange-primary"
	stepConsoleURL   = "https://console.publisher.example/.well-known/http-message-signatures-directory"
)

// stepDatabase is a migrated database holding the current seat, still pending,
// with its domain and key and no console hostname.
func stepDatabase(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := sharedb.OpenForTest(t, ctx, dsn)
	// Arranged through the provisioning port: no public surface creates a seat.
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(ctx, tx, repo.NewSeat{
			TenantID: stepTenantID, Domain: stepTenantDomain, Ed25519KeyRef: stepKeyRef,
			ActivateNewAgentsByDefault: true, Status: repo.TenantStatusPending,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed the current seat: %v", err)
	}
	return dsn, pool
}

// stepEnv sets what run() needs to start against dsn, listening on a free
// port, and returns that address.
func stepEnv(t *testing.T, dsn string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	for k, v := range map[string]string{
		"EXCHANGE_DSN":                      dsn,
		"EXCHANGE_SOR_DSN":                  dsn,
		"EXCHANGE_ADDR":                     addr,
		"ADMIN_ADDR":                        freeAddr(t),
		"EXCHANGE_DOMAIN":                   stepTenantDomain,
		"EXCHANGE_DEFAULT_TENANT":           "",
		"EXCHANGE_BOOT_FIXTURE_FILE":        "",
		"EXCHANGE_BROKER_WELLKNOWN_URL":     requiredBrokerURL,
		"EXCHANGE_CONSOLE_WELLKNOWN_URL":    stepConsoleURL,
		"EXCHANGE_CATALOG_CONTRIBUTOR_HOST": "contributor.example",
		"REDIS_URL":                         "",
		"FORA_ED25519_PRIVATE_PEM":          string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"FORA_DEMO_ED25519_KEY_REF":         stepKeyRef,
	} {
		t.Setenv(k, v)
	}
	return addr
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// startExchange runs the Exchange until the test ends and waits until it
// serves.
func startExchange(t *testing.T, addr string) {
	t.Helper()
	startExchangeWith(t, addr, discardLogger())
}

// startExchangeLogged is startExchange, and returns what the Exchange logs.
func startExchangeLogged(t *testing.T, addr string) *sharedtestutil.LogCapture {
	t.Helper()
	logs, logger := sharedtestutil.NewLogCapture()
	startExchangeWith(t, addr, logger)
	return logs
}

// startExchangeWith is startExchange with the logger run() writes to, so a test
// can read what the start logged. run() takes its logger as an argument, as
// main() passes it, so the test changes nothing else about the start.
func startExchangeWith(t *testing.T, addr string, logger *slog.Logger) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = run(ctx, logger)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case <-done:
			t.Fatalf("the Exchange stopped during start: %v", runErr)
		default:
		}
		if status, _ := getAs(t, addr, "", "/healthz"); status == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the Exchange did not start serving")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// getAs fetches path from the Exchange at addr with host as the Host.
func getAs(t *testing.T, addr, host, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// startOnce runs run() for a start that is expected to fail, and returns its
// error.
func startOnce(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := run(ctx, discardLogger())
	if err == nil {
		t.Fatal("run() returned without an error")
	}
	return err
}

func storedTenant(t *testing.T, pool *pgxpool.Pool) repo.Tenant {
	t.Helper()
	// Read back through the read port: the seat's state has no public read
	// surface on the Exchange yet (the console's seat lookup will be one).
	tenant, err := repo.NewTenantReadRepo(sqlc.New(pool)).ByID(context.Background(), stepTenantID)
	if err != nil {
		t.Fatalf("read the seat: %v", err)
	}
	return tenant
}

// stepRecorded reports whether the one-time step name is recorded. It asks
// the production repository: Record, in a transaction that is rolled back,
// returns false only when the step is recorded already, and leaves nothing
// behind. The steps have no read surface yet; startup needs only Record.
func stepRecorded(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fresh, err := repo.NewOneTimeStepRepo().Record(ctx, tx, name)
	if err != nil {
		t.Fatalf("probe one-time step %s: %v", name, err)
	}
	return !fresh
}

func TestCurrentTenantStep_TheFirstStartFillsTheTenantAndServesIt(t *testing.T) {
	dsn, pool := stepDatabase(t)
	addr := stepEnv(t, dsn)
	startExchange(t, addr)

	status, body := getAs(t, addr, stepTenantDomain, "/.well-known/fora.json")
	if status != http.StatusOK || !strings.Contains(body, stepTenantDomain) {
		t.Fatalf("the seat's manifest = %d %q, want 200 naming %s", status, body, stepTenantDomain)
	}
	tenant := storedTenant(t, pool)
	if tenant.ID != stepTenantID || tenant.Domain != stepTenantDomain || tenant.Ed25519KeyRef != stepKeyRef {
		t.Fatalf("the step changed the seat's identity: %+v", tenant)
	}
	if tenant.Status != repo.TenantStatusActive || tenant.ConsoleHostname != "console.publisher.example" {
		t.Fatalf("seat after the step = status %q console %q, want active on console.publisher.example",
			tenant.Status, tenant.ConsoleHostname)
	}
	if tenant.TermsURI != nil || tenant.TermsDigest != nil || tenant.DefaultAgentCredits != nil {
		t.Fatalf("the step set the seat's own settings: %+v", tenant)
	}
}

func TestCurrentTenantStep_ASecondStartSkipsTheStep(t *testing.T) {
	dsn, _ := stepDatabase(t)
	addr := stepEnv(t, dsn)
	startExchange(t, addr)

	// Settings the step would refuse: the default tenant names no seat.
	t.Setenv("EXCHANGE_DEFAULT_TENANT", "nobody.example")
	t.Setenv("EXCHANGE_ADDR", freeAddr(t))
	t.Setenv("ADMIN_ADDR", freeAddr(t))
	startExchange(t, os.Getenv("EXCHANGE_ADDR"))
}

func TestCurrentTenantStep_ARefusedStartWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, setting, value string
		// names are what the refusal must say.
		names []string
	}{
		{
			"settings name two seats", "EXCHANGE_DEFAULT_TENANT", "other.example",
			[]string{"current-seat step", "EXCHANGE_DEFAULT_TENANT"},
		},
		{
			"domain names no seat", "EXCHANGE_DOMAIN", "nobody.example",
			[]string{"current-seat step", "names no seat"},
		},
		// Refused before anything connects, so the step never runs on it: a step
		// that ran would record itself, and the console hostname it stored
		// would never be corrected once the URL was.
		{
			"console URL is not https", "EXCHANGE_CONSOLE_WELLKNOWN_URL",
			"http://console.publisher.example/.well-known/http-message-signatures-directory",
			[]string{"EXCHANGE_CONSOLE_WELLKNOWN_URL"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn, pool := stepDatabase(t)
			if tc.name == "settings name two seats" {
				seedOtherTenant(t, pool)
			}
			addr := stepEnv(t, dsn)
			t.Setenv(tc.setting, tc.value)
			err := startOnce(t)
			for _, want := range tc.names {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("run() = %v, want a refusal naming %q", err, want)
				}
			}
			if tenant := storedTenant(t, pool); tenant.Status != repo.TenantStatusPending || tenant.ConsoleHostname != "" {
				t.Fatalf("a refused start changed the seat: %+v", tenant)
			}
			// Nothing was recorded either: a start with correct settings runs
			// the step, and stores the console's hostname.
			t.Setenv(tc.setting, map[string]string{
				"EXCHANGE_DEFAULT_TENANT": "", "EXCHANGE_DOMAIN": stepTenantDomain,
				"EXCHANGE_CONSOLE_WELLKNOWN_URL": stepConsoleURL,
			}[tc.setting])
			startExchange(t, addr)
			tenant := storedTenant(t, pool)
			if tenant.Status != repo.TenantStatusActive || tenant.ConsoleHostname != "console.publisher.example" {
				t.Fatalf("the step did not run after a refused start: %+v", tenant)
			}
		})
	}
}

// seedOtherTenant stores a second seat, which EXCHANGE_DEFAULT_TENANT can name.
func seedOtherTenant(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSeat(t, pool, "t_other", "other.example", repo.TenantStatusActive)
}

// seedSeat stores the seat id on domain with status, through the provisioning
// port: no public surface creates a seat. A seat already stored is kept.
func seedSeat(t *testing.T, pool *pgxpool.Pool, id, domain string, status repo.TenantStatus) {
	t.Helper()
	ctx := context.Background()
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(ctx, tx, repo.NewSeat{
			TenantID: id, Domain: domain, Ed25519KeyRef: stepKeyRef, Status: status,
		})
		return err
	})
	if err != nil && !errors.Is(err, repo.ErrSeatDomainTaken) {
		t.Fatalf("seed the seat %s: %v", id, err)
	}
}
