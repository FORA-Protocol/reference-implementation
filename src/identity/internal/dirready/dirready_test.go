package dirready_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/dialaddr"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	fwtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/httptesttls"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/dirready"
)

// agentHost is a name the httptest certificate covers.
const agentHost = "example.com"

// agentAddress serves h over TLS and returns a client that reaches it under
// agentHost, trusting its certificate and nothing else.
func agentAddress(t *testing.T, h http.HandlerFunc) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return &http.Client{Transport: transportTo(t, srv)}
}

// transportTo is a transport that dials the started TLS server srv whatever
// host a request names, and trusts the httptest certificate and nothing else.
func transportTo(t *testing.T, srv *httptest.Server) *http.Transport {
	t.Helper()
	tr, err := dialaddr.Transport(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dialaddr.Transport: %v", err)
	}
	tr.TLSClientConfig = httptesttls.Transport().TLSClientConfig
	return tr
}

func newChecker(t *testing.T, client *http.Client, budget time.Duration) *dirready.Checker {
	t.Helper()
	c, err := dirready.New(dirready.Config{Client: client, Budget: budget, Pause: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("dirready.New: %v", err)
	}
	return c
}

// serveDirectory answers a key directory signed by the one key it lists, under
// the authority it was fetched at.
func serveDirectory(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	now := time.Now()
	priv, key := fwtestutil.NewSigningKey("dirready-agent", now.Add(-time.Hour), now.Add(time.Hour))
	body := fwtestutil.MarshalWBA(fwtestutil.WBAFile(key))
	signers := []helpers.Signer{fwtestutil.DirectorySigner(priv)}
	if err := server.WriteDirectory(w, r, body, signers, server.NewSignatureCache(time.Now, 0)); err != nil {
		t.Errorf("serve the directory: %v", err)
	}
}

// Each attempt is a handshake read and the verifiers' read: two answers of 503,
// one attempt; then the signed directory, twice.
func TestAwait_ReturnsOnceTheDirectoryIsServed(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	client := agentAddress(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != resolvers.WBADirectoryPath {
			t.Errorf("read %q, want the key directory", r.URL.Path)
		}
		if reads.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		serveDirectory(t, w, r)
	})

	if err := newChecker(t, client, 5*time.Second).Await(t.Context(), agentHost); err != nil {
		t.Fatalf("Await: %v", err)
	}
	if got := reads.Load(); got != 4 {
		t.Errorf("reads = %d, want 4: one attempt refused, then one served", got)
	}
}

func TestAwait_HoldsBackWhatAVerifierRefuses(t *testing.T) {
	t.Parallel()
	answers := map[string]http.HandlerFunc{
		"another media type": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>a default site</html>`))
		},
		"a directory that lists no key": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", server.DirectoryMediaType)
			_, _ = w.Write([]byte(`{"keys":[]}`))
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := newChecker(t, agentAddress(t, answer), 200*time.Millisecond).Await(t.Context(), agentHost)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Await = %v, want the budget to run out", err)
			}
		})
	}
}

func TestAwait_EndsWhenTheBudgetRunsOut(t *testing.T) {
	t.Parallel()
	client := agentAddress(t, http.NotFound)
	budget := 200 * time.Millisecond

	start := time.Now()
	err := newChecker(t, client, budget).Await(t.Context(), agentHost)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await = %v, want an error wrapping the deadline", err)
	}
	if elapsed := time.Since(start); elapsed > budget+time.Second {
		t.Errorf("Await took %s, want it bounded by the %s budget", elapsed, budget)
	}
}

// A redirect is not the directory, and the target it names is not read.
func TestAwait_DoesNotCountOrFollowARedirect(t *testing.T) {
	t.Parallel()
	var followed atomic.Bool
	client := agentAddress(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			_, _ = w.Write([]byte(`{"keys":[]}`))
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})

	err := newChecker(t, client, 200*time.Millisecond).Await(t.Context(), agentHost)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await = %v, want the budget to run out", err)
	}
	if followed.Load() {
		t.Error("the redirect was followed")
	}
}

// When the caller gives up first, the error says so: it wraps the caller's
// cause, not only the last attempt's answer.
func TestAwait_EndsWhenTheCallerGivesUp(t *testing.T) {
	t.Parallel()
	client := agentAddress(t, http.NotFound)
	gone := errors.New("the browser went away")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stop := time.AfterFunc(100*time.Millisecond, func() { cancel(gone) })
	defer stop.Stop()

	start := time.Now()
	err := newChecker(t, client, time.Minute).Await(ctx, agentHost)
	if !errors.Is(err, gone) {
		t.Fatalf("Await = %v, want an error wrapping the caller's cause", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Await took %s after the caller gave up at 100ms", elapsed)
	}
}

func TestNew_RefusesAMissingClient(t *testing.T) {
	t.Parallel()
	if _, err := dirready.New(dirready.Config{}); err == nil {
		t.Fatal("New with no client returned no error")
	}
}

// harnessSeconds reads NAME = <seconds> from the e2e harness's sign-up driver.
func harnessSeconds(t *testing.T, src []byte, name string) time.Duration {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + name + ` = ([0-9.]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatalf("the harness sign-up driver no longer sets %s; update this test with it", name)
	}
	seconds, err := strconv.ParseFloat(string(m[1]), 64)
	if err != nil {
		t.Fatalf("%s = %q: %v", name, m[1], err)
	}
	return time.Duration(seconds * float64(time.Second))
}

func TestDefaultBudget_StaysWithinWhatOthersDependOn(t *testing.T) {
	t.Parallel()
	if dirready.DefaultBudget > 45*time.Second {
		t.Errorf("DefaultBudget = %s, above the 45s ADR-017's D2 adjustment states", dirready.DefaultBudget)
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "tests", "e2e", "harness", "identity_signup.py"))
	if err != nil {
		t.Fatalf("read the harness sign-up driver: %v", err)
	}
	if wait := harnessSeconds(t, src, "SIGN_UP_WAIT_S"); wait != dirready.DefaultBudget {
		t.Errorf("the harness's SIGN_UP_WAIT_S = %s, want DefaultBudget %s", wait, dirready.DefaultBudget)
	}
	read := harnessSeconds(t, src, "EXCHANGE_LONGEST_READ_S")
	if guarded := resolvers.NewGuardedClientFromEnv().Timeout; read != guarded {
		t.Errorf("the harness's EXCHANGE_LONGEST_READ_S = %s, want the guarded client's timeout %s", read, guarded)
	}
	if harness := harnessSeconds(t, src, "_TIMEOUT_SEC"); dirready.DefaultBudget >= harness {
		t.Errorf("DefaultBudget = %s, not below the harness sign-up timeout %s", dirready.DefaultBudget, harness)
	}
}
