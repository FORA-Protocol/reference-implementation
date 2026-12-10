//go:build integration

package seatsetup_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// preparedSeat runs prepare for seat B, writes its credentials file as the
// bootstrap's tenant mode would, and makes the stubs answer for it.
func preparedSeat(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.addSeat(seatB, domainB, consoleB)
	if _, code := w.run(prepareArgs(seatB, domainB, consoleB)...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	w.writeCredentials(seatB, consoleB, "client-b")
	return w
}

// snapshot is everything a run could change for seat B.
type snapshot struct {
	key, proxy, registry []byte
	status               string
	changedAt            time.Time
}

func (w *world) snapshot() snapshot {
	seat := w.seat(seatB)
	key, err := os.ReadFile(tenantkeystest.KeyFile(w.tenantsDir(), seatB, seat.Seat.KeyRef))
	if err != nil {
		w.t.Fatal(err)
	}
	return snapshot{
		key:   key,
		proxy: w.read("proxy", seatB+".caddy"), registry: w.read("broker", "seats.yml"),
		status: seat.Status, changedAt: seat.Seat.StatusChangedAt,
	}
}

func (s snapshot) equal(o snapshot) bool {
	return bytes.Equal(s.key, o.key) && bytes.Equal(s.proxy, o.proxy) && bytes.Equal(s.registry, o.registry) &&
		s.status == o.status && s.changedAt.Equal(o.changedAt)
}

func wantOnlyKeptOrSkipped(t *testing.T, res seatsetup.Result) {
	t.Helper()
	for _, s := range res.Steps {
		if s.Result != "kept" && s.Result != "skipped" {
			t.Fatalf("a rerun reported step %s %s: %+v", s.Name, s.Result, res.Steps)
		}
	}
}

func TestPrepareThenActivateActivatesTheSeatAndARerunChangesNothing(t *testing.T) {
	w := preparedSeat(t)
	res, code := w.run("activate", "--tenant", seatB)
	if code != 0 || res.Status != "active" || res.CurrentSeat {
		t.Fatalf("activate: exit %d, result %+v", code, res)
	}
	// The stubs answer for the seat at once, so activation does not wait.
	wantStep(t, res, "wait", "kept")
	if waited := w.clock.elapsed(); waited != 0 {
		t.Fatalf("activation waited %s with every check passing", waited)
	}
	wantStep(t, res, "activate", "done")
	wantStep(t, res, "broker_entry", "kept")
	if got := w.registry()[seatB]["trust_level"]; got != "VERIFIED" {
		t.Fatalf("trust level = %v, want VERIFIED", got)
	}

	before := w.snapshot()
	res, code = w.run(prepareArgs(seatB, domainB, consoleB)...)
	if code != 0 || res.Status != "active" {
		t.Fatalf("second prepare: exit %d, result %+v", code, res)
	}
	wantOnlyKeptOrSkipped(t, res)
	res, code = w.run("activate", "--tenant", seatB)
	if code != 0 {
		t.Fatalf("second activate: exit %d", code)
	}
	wantOnlyKeptOrSkipped(t, res)
	if after := w.snapshot(); !after.equal(before) {
		t.Fatalf("the reruns changed the seat:\nbefore %+v\nafter  %+v", before, after)
	}
}

// A check an outside service fails is repeated until the 60-second refresh
// deadline expires, because a service that has not reread the seat yet fails it
// too; then the run fails on that check. A failed check of the seat's own
// credentials file fails at once: no service rereading the seat can change it.
func TestActivateKeepsAPendingSeatPendingWhenACheckFails(t *testing.T) {
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	credentials := func(w *world) string { return w.path("console", seatB+".json") }
	for _, tc := range []struct {
		name    string
		arrange func(w *world)
		step    string
		polls   bool
	}{
		{"an invalid certificate", func(w *world) { w.set(func(k *knobs) { k.otherCA = true }) }, "exchange_certificate", true},
		{"a manifest naming another domain", func(w *world) {
			w.set(func(k *knobs) { k.manifestDomain = "other.exchange.example" })
		}, "manifest", true},
		{"a directory that does not list the seat's key", func(w *world) {
			w.set(func(k *knobs) { k.otherDirectoryKey = otherKey })
		}, "key_directory", true},
		{"a redirect outside the issuer", func(w *world) {
			w.set(func(k *knobs) { k.loginLocation = "https://login.example.evil/oauth/v2/authorize?client_id=client-b" })
		}, "sign_in", true},
		{"a redirect with another client id", func(w *world) {
			w.set(func(k *knobs) { k.loginLocation = issuer + "/oauth/v2/authorize?client_id=client-other" })
		}, "sign_in", true},
		{"a status entry with another digest", func(w *world) {
			w.set(func(k *knobs) { k.statusDigest = "sha256:00" })
		}, "console_status", true},
		{"a status route that does not answer", func(w *world) {
			w.set(func(k *knobs) { k.statusClosed = true })
		}, "console_status", true},
		{"no credentials file", func(w *world) {
			if err := os.Remove(credentials(w)); err != nil {
				t.Fatal(err)
			}
		}, "console_status", false},
		{"an empty credentials file", func(w *world) {
			if err := os.WriteFile(credentials(w), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "console_status", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := preparedSeat(t)
			tc.arrange(w)
			res, code := w.run("activate", "--tenant", seatB)
			if code != 1 || res.Status != "pending" {
				t.Fatalf("exit %d status %q, want 1 and pending", code, res.Status)
			}
			wantStep(t, res, tc.step, "failed")
			// The deadline counts from prepare's last write, a moment before the run.
			if waited := w.clock.elapsed(); tc.polls != (waited >= 55*time.Second) {
				t.Fatalf("the run waited %s; want it to wait for the 60 s deadline: %v", waited, tc.polls)
			}
			if _, ok := stepResults(res)["activate"]; ok {
				t.Fatal("the run went on to activation after a failed check")
			}
			if got := w.registry()[seatB]["trust_level"]; got != "BLOCKED" {
				t.Fatalf("trust level = %v, want BLOCKED", got)
			}
		})
	}
}

// A console that has not reread the seat's new credentials file reports its
// old digest. Activation repeats the checks until the console has reread the
// file, and activates the seat then, well before the refresh deadline.
func TestActivateWaitsForAStaleConsoleOnlyUntilItCatchesUp(t *testing.T) {
	w := preparedSeat(t)
	w.set(func(k *knobs) { k.staleStatus = 3 })
	res, code := w.run("activate", "--tenant", seatB)
	if code != 0 || res.Status != "active" {
		t.Fatalf("activate: exit %d, result %+v", code, res)
	}
	wantStep(t, res, "wait", "done")
	wantStep(t, res, "console_status", "kept")
	if waited := w.clock.elapsed(); waited <= 0 || waited >= time.Minute {
		t.Fatalf("activation waited %s, want more than nothing and less than the 60 s deadline", waited)
	}
}

// A server that accepts the connection and never answers fails its check at
// the 10-second deadline, with exit 4.
func TestActivateGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	w := preparedSeat(t)
	w.set(func(k *knobs) { k.hang = true })
	started := time.Now()
	res, code := w.run("activate", "--tenant", seatB)
	if code != 4 || res.Status != "pending" {
		t.Fatalf("exit %d status %q, want 4 and pending", code, res.Status)
	}
	wantStep(t, res, "exchange_certificate", "failed")
	if took := time.Since(started); took < 10*time.Second || took > 20*time.Second {
		t.Fatalf("the check took %s, want the 10 s deadline", took)
	}
}

// An ordinary run never changes an active or a suspended seat's status: it
// runs the checks, a failed one exits 1, and a suspended seat's entry stays
// BLOCKED.
func TestActivateNeverChangesAnActiveOrSuspendedSeat(t *testing.T) {
	w := preparedSeat(t)
	if _, code := w.run("activate", "--tenant", seatB); code != 0 {
		t.Fatalf("activate exit %d", code)
	}
	active := w.snapshot()
	w.set(func(k *knobs) { k.manifestDomain = "other.exchange.example" })
	res, code := w.run("activate", "--tenant", seatB)
	if code != 1 || res.Status != "active" {
		t.Fatalf("an active seat with a failed check: exit %d status %q, want 1 and active", code, res.Status)
	}
	if got := w.snapshot(); !got.equal(active) {
		t.Fatalf("the failed run changed the active seat: %+v", got)
	}

	w.set(func(k *knobs) { k.manifestDomain = "" })
	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "test"); code != 0 {
		t.Fatalf("suspend exit %d", code)
	}
	suspended := w.snapshot()
	res, code = w.run("activate", "--tenant", seatB)
	if code != 0 || res.Status != "suspended" {
		t.Fatalf("a suspended seat: exit %d status %q, want 0 and suspended", code, res.Status)
	}
	wantStep(t, res, "activate", "kept")
	wantStep(t, res, "broker_entry", "kept")
	if got := w.snapshot(); !got.equal(suspended) {
		t.Fatalf("the run changed the suspended seat: %+v", got)
	}
}

// The current seat has no credentials file: the console's configured client is
// the expected one, and its entry keeps the id the registry gives it.
func TestActivateChecksTheCurrentSeatAgainstTheConfiguredClient(t *testing.T) {
	w := newWorld(t)
	w.provision(repo.NewSeat{
		TenantID: "tenant-current", Domain: currentDomain, Ed25519KeyRef: "exchange-primary",
		Status: repo.TenantStatusActive,
	})
	w.writeKey("tenant-current", "exchange-primary")
	w.addSeat("tenant-current", currentDomain, "console.publisher.example")
	w.set(func(k *knobs) { k.current = "tenant-current" })
	if _, code := w.run(append(prepareArgs("tenant-current", currentDomain, "console.publisher.example"),
		"--broker-exchange-id", "exchange-primary-id")...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	res, code := w.run("activate", "--tenant", "tenant-current")
	if code != 0 || !res.CurrentSeat || res.Status != "active" {
		t.Fatalf("activate: exit %d, result %+v", code, res)
	}
	wantStep(t, res, "activate", "kept")
	if got := w.registry()["exchange-primary-id"]["trust_level"]; got != "VERIFIED" {
		t.Fatalf("registry = %v, want the current seat VERIFIED under its id", w.registry())
	}
}

// One run has one request id: it is on the result line, on every log line the
// run writes and on every check the run sends, so a failed run's lines can be
// joined to each other and to what the services it reached logged.
func TestARunCarriesOneRequestIDOnItsResultLogsAndChecks(t *testing.T) {
	w := preparedSeat(t)
	w.receivedRequestIDs() // the prepare's checks
	res, code := w.run("activate", "--tenant", seatB)
	if code != 0 || res.RequestID == "" {
		t.Fatalf("activate: exit %d, request id %q; want 0 and an id", code, res.RequestID)
	}
	ids := w.receivedRequestIDs()
	if len(ids) == 0 {
		t.Fatal("the run sent no check")
	}
	for _, id := range ids {
		if id != res.RequestID {
			t.Fatalf("a check carried X-Request-ID %q, want the run's %q", id, res.RequestID)
		}
	}
	w.mu.Lock()
	lines := strings.Split(strings.TrimSpace(w.stderr), "\n")
	w.mu.Unlock()
	for _, line := range lines {
		var rec struct {
			RequestID string `json:"request_id"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.RequestID != res.RequestID {
			t.Fatalf("log line %q does not carry the run's request id %q", line, res.RequestID)
		}
	}
	if again, _ := w.run("activate", "--tenant", seatB); again.RequestID == res.RequestID {
		t.Fatalf("a second run reused the request id %q", res.RequestID)
	}
}

// The console's status route lists every tenant's login client, so the run
// reads it over TLS only, trusting CONSOLE_STATUS_CA_FILE alone. A status URL
// that is not https, and a CA file that is unset, absent or holds no
// certificate, stop the run with exit 2 before any check, naming the setting
// once. A CA file that holds another CA lets
// the run start, and the status check fails on the certificate. So does a
// status route served under the CA every other check trusts: the CA file is the
// only root the status check trusts.
func TestActivateReadsTheStatusRouteOverTLSOnly(t *testing.T) {
	absent := testfile.Write(t, "status-ca.pem", nil) + ".absent"
	for _, tc := range []struct {
		name, setting, refusal string
		arrange                func(w *world)
	}{
		{"an http status URL", "CONSOLE_STATUS_URL", "CONSOLE_STATUS_URL", func(w *world) {
			w.env.StatusURL = "http" + strings.TrimPrefix(w.env.StatusURL, "https")
		}},
		{
			"no CA file", "CONSOLE_STATUS_CA_FILE", "CONSOLE_STATUS_CA_FILE is not set",
			func(w *world) { w.env.StatusCAFile = "" },
		},
		{
			"an absent CA file", "CONSOLE_STATUS_CA_FILE",
			"CONSOLE_STATUS_CA_FILE: open " + absent + ": no such file or directory",
			func(w *world) { w.env.StatusCAFile = absent },
		},
		{
			"a CA file with no certificate", "CONSOLE_STATUS_CA_FILE", "CONSOLE_STATUS_CA_FILE: holds no PEM certificate",
			func(w *world) { w.env.StatusCAFile = testfile.Write(t, "status-ca.pem", []byte("not a certificate\n")) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := preparedSeat(t)
			tc.arrange(w)
			res, code := w.run("activate", "--tenant", seatB)
			if code != 2 {
				t.Fatalf("exit %d, want 2", code)
			}
			if !strings.Contains(w.stderr, tc.refusal) || strings.Count(w.stderr, tc.setting) != 1 {
				t.Fatalf("the refusal is not %q, naming %s once:\n%s", tc.refusal, tc.setting, w.stderr)
			}
			if len(res.Steps) != 0 {
				t.Fatalf("the run ran steps before refusing: %+v", res.Steps)
			}
			if got := w.seat(seatB).Status; got != "pending" {
				t.Fatalf("the seat is %q, want it left pending", got)
			}
		})
	}
	t.Run("a CA file of another CA", func(t *testing.T) {
		w := preparedSeat(t)
		w.env.StatusCAFile = testfile.Write(t, "status-ca.pem", newTestCA(t).pem())
		res, code := w.run("activate", "--tenant", seatB)
		if code != 1 || res.Status != "pending" {
			t.Fatalf("exit %d status %q, want 1 and pending", code, res.Status)
		}
		wantStep(t, res, "console_status", "failed")
	})
	t.Run("a status route under the CA the other checks trust", func(t *testing.T) {
		w := preparedSeat(t)
		w.set(func(k *knobs) { k.statusUnderTrustedCA = true })
		res, code := w.run("activate", "--tenant", seatB)
		if code != 1 || res.Status != "pending" {
			t.Fatalf("exit %d status %q, want 1 and pending", code, res.Status)
		}
		wantStep(t, res, "console_certificate", "kept")
		wantStep(t, res, "console_status", "failed")
	})
}
