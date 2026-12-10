//go:build integration

package seatsetup_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// These tests drive the program through Run, its entry point, against a real
// Postgres and stubbed outside world. Each run is asserted through its result
// line, and the stored seat (when its status last changed, its key ref, its key
// history) through the result line of fora-seat status.

const (
	seatB    = "tenant-seat-b"
	domainB  = "seat-b.exchange.example"
	consoleB = "console-b.publisher.example"
)

func stepResults(res seatsetup.Result) map[string]string {
	out := map[string]string{}
	for _, s := range res.Steps {
		out[s.Name] = s.Result
	}
	return out
}

func wantStep(t *testing.T, res seatsetup.Result, name, result string) {
	t.Helper()
	if got := stepResults(res)[name]; got != result {
		t.Fatalf("step %s = %q, want %q; steps %+v", name, got, result, res.Steps)
	}
}

func TestPrepareCreatesThePendingSeatItsKeyProxyFileAndBlockedEntry(t *testing.T) {
	w := newWorld(t)
	res, code := w.run(prepareArgs(seatB, domainB, consoleB)...)
	if code != 0 {
		t.Fatalf("prepare exit %d, want 0", code)
	}
	want := seatsetup.Result{
		TenantID: seatB, Domain: domainB, ConsoleHostname: consoleB, Status: "pending", Exit: 0,
		Steps: res.Steps, RequestID: res.RequestID,
	}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	for _, s := range []string{"seat_row", "key_file", "proxy_file", "broker_entry"} {
		wantStep(t, res, s, "done")
	}
	wantStep(t, res, "dns", "kept")

	seat := w.seat(seatB)
	if !strings.HasPrefix(seat.Seat.KeyRef, "ed25519-") || len(seat.Seat.KeyRef) != len("ed25519-20060102T150405Z") {
		t.Fatalf("key ref = %q, want ed25519-<UTC time>", seat.Seat.KeyRef)
	}
	keyPath := tenantkeystest.KeyFile(w.tenantsDir(), seatB, seat.Seat.KeyRef)
	wantModes(t, map[string]os.FileMode{
		keyPath: 0o640, filepath.Dir(keyPath): 0o750 | os.ModeDir,
		w.path("proxy", seatB+".caddy"): 0o644,
		w.path("broker", "seats.yml"):   0o644,
	})
	if entries, _ := os.ReadDir(filepath.Dir(keyPath)); len(entries) != 1 {
		t.Fatalf("the key folder holds %d files, want the one key", len(entries))
	}
	wantSite := domainB + " {\n\treverse_proxy exchange:8081\n}\n\n" + consoleB + " {\n\treverse_proxy console:8085\n}\n"
	if got := string(w.read("proxy", seatB+".caddy")); got != wantSite {
		t.Fatalf("site file =\n%s\nwant\n%s", got, wantSite)
	}
	entry := w.registry()[seatB]
	if entry["domain"] != domainB || entry["endpoint"] != "https://"+domainB || entry["trust_level"] != "BLOCKED" ||
		entry["priority"] != 10 || fmt.Sprint(entry["supported_profiles"]) != "[fora-news-v1 fora-comp-v1 fora-music-v1]" {
		t.Fatalf("registry entry = %v", entry)
	}
}

func wantModes(t *testing.T, modes map[string]os.FileMode) {
	t.Helper()
	for path, mode := range modes {
		info, err := os.Stat(path)
		if err != nil || info.Mode() != mode {
			t.Fatalf("%s: stat %v, err %v; want mode %v", path, info, err, mode)
		}
	}
}

// A seat that uses the deployment's shared terms gets the legal route; a seat
// with terms of its own does not.
func TestPrepareWritesTheLegalRouteOnlyForASeatOnTheSharedTerms(t *testing.T) {
	w := newWorld(t)
	w.env.LegalPath = "/legal"
	if _, code := w.run(prepareArgs(seatB, domainB, consoleB)...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	want := domainB + " {\n\thandle_path /legal/* {\n\t\troot * /srv/exchange-terms\n\t\tfile_server\n\t}\n\n" +
		"\thandle {\n\t\treverse_proxy exchange:8081\n\t}\n}\n\n" + consoleB + " {\n\treverse_proxy console:8085\n}\n"
	if got := string(w.read("proxy", seatB+".caddy")); got != want {
		t.Fatalf("shared-terms site file =\n%s\nwant\n%s", got, want)
	}
	if _, code := w.run(prepareArgs("tenant-seat-c", "seat-c.exchange.example", "console-c.publisher.example",
		"--terms-uri", "https://publisher.example/terms", "--terms-digest", "sha-256=:abc=:")...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	if got := string(w.read("proxy", "tenant-seat-c.caddy")); strings.Contains(got, "handle_path") {
		t.Fatalf("a seat with its own terms got the legal route:\n%s", got)
	}
}

func TestPrepareForTheCurrentSeatRequiresTheBrokerIDAndWritesNoProxyFile(t *testing.T) {
	w := newWorld(t)
	w.provision(repo.NewSeat{
		TenantID: "tenant-current", Domain: currentDomain, Ed25519KeyRef: "exchange-primary",
		Status: repo.TenantStatusActive,
	})
	w.writeKey("tenant-current", "exchange-primary")
	args := prepareArgs("tenant-current", currentDomain, "console.publisher.example")

	res, code := w.run(args...)
	if code != 2 || !res.CurrentSeat || len(res.Steps) != 0 {
		t.Fatalf("current seat without --broker-exchange-id: exit %d, result %+v; want exit 2 and no step", code, res)
	}
	if got := w.seat("tenant-current"); got.ConsoleHostname != "" {
		t.Fatalf("the refused run set the console hostname %q", got.ConsoleHostname)
	}

	res, code = w.run(append(args, "--broker-exchange-id", "exchange-primary-id")...)
	if code != 0 || !res.CurrentSeat || res.Status != "active" {
		t.Fatalf("current seat prepare: exit %d, result %+v", code, res)
	}
	wantStep(t, res, "key_file", "kept")
	wantStep(t, res, "proxy_file", "skipped")
	if _, err := os.Stat(w.path("proxy", "tenant-current.caddy")); !os.IsNotExist(err) {
		t.Fatalf("the current seat got a site file: %v", err)
	}
	if e := w.registry()["exchange-primary-id"]; e["domain"] != currentDomain || e["trust_level"] != "VERIFIED" {
		t.Fatalf("registry = %v, want the active current seat VERIFIED under the flag's id", w.registry())
	}
}

// An entry the registry file already holds for the current seat's domain keeps
// its id, whatever the flag says.
func TestPrepareKeepsTheBrokerIDTheRegistryFileGivesTheCurrentSeat(t *testing.T) {
	w := newWorld(t)
	w.provision(repo.NewSeat{
		TenantID: "tenant-current", Domain: currentDomain, Ed25519KeyRef: "exchange-primary",
		Status: repo.TenantStatusActive,
	})
	w.writeKey("tenant-current", "exchange-primary")
	seeded := "exchanges:\n  - id: seeded-id\n    domain: \"" + currentDomain + "\"\n    endpoint: \"https://" +
		currentDomain + "\"\n    trust_level: VERIFIED\n    priority: 10\n    supported_profiles: [fora-news-v1]\n"
	w.write([]byte(seeded), "broker", "seats.yml")
	res, code := w.run(append(prepareArgs("tenant-current", currentDomain, "console.publisher.example"),
		"--broker-exchange-id", "flag-id")...)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantStep(t, res, "broker_entry", "kept")
	if got := string(w.read("broker", "seats.yml")); got != seeded {
		t.Fatalf("registry file changed:\n%s", got)
	}
}

// The Broker matches registry entries by id, so a new entry under an id that
// already names another domain would replace that seat's routing and trust.
// Both ways to choose the id are refused, and the file keeps its bytes.
func TestPrepareRefusesABrokerIDAnotherDomainHolds(t *testing.T) {
	for name, extra := range map[string][]string{
		"the tenant id":        nil,
		"--broker-exchange-id": {"--broker-exchange-id", "taken-id"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			id := seatB
			if extra != nil {
				id = "taken-id"
			}
			seeded := "exchanges:\n  - id: " + id + "\n    domain: taken.exchange.example\n" +
				"    endpoint: https://taken.exchange.example\n    trust_level: VERIFIED\n    priority: 10\n"
			w.write([]byte(seeded), "broker", "seats.yml")
			res, code := w.run(append(prepareArgs(seatB, domainB, consoleB), extra...)...)
			if code != 2 {
				t.Fatalf("exit %d, result %+v; want 2", code, res)
			}
			if got := string(w.read("broker", "seats.yml")); got != seeded {
				t.Fatalf("registry file changed:\n%s", got)
			}
		})
	}
}

func TestPrepareRefusesInputThatConflictsWithTheStoredSeats(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		owner string // the seat whose row must stay as it was
	}{
		{"another domain for the same id", prepareArgs(seatB, "other.exchange.example", consoleB), seatB},
		{"another console hostname for the same id", prepareArgs(seatB, domainB, "other.publisher.example"), seatB},
		{"a domain another seat holds as its domain", prepareArgs("tenant-x", domainB, "console-x.publisher.example"), seatB},
		{"a domain another seat holds as its console hostname", prepareArgs("tenant-x", consoleB, "console-x.publisher.example"), seatB},
		{"a console hostname another seat holds as its domain", prepareArgs("tenant-x", "x.exchange.example", domainB), seatB},
		{"a console hostname another seat holds as its console hostname", prepareArgs("tenant-x", "x.exchange.example", consoleB), seatB},
		{
			"a console hostname set on a stored seat that another seat holds",
			append(prepareArgs("tenant-current", currentDomain, domainB), "--broker-exchange-id", "x"), "tenant-current",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.provision(repo.NewSeat{
				TenantID: "tenant-current", Domain: currentDomain, Ed25519KeyRef: "exchange-primary",
				Status: repo.TenantStatusActive,
			})
			if _, code := w.run(prepareArgs(seatB, domainB, consoleB)...); code != 0 {
				t.Fatalf("seed prepare exit %d", code)
			}
			before := w.seat(tc.owner)
			registry := w.read("broker", "seats.yml")
			res, code := w.run(tc.args...)
			if code != 2 || res.Exit != 2 {
				t.Fatalf("exit %d, want 2", code)
			}
			wantStep(t, res, "seat_row", "failed")
			if len(res.Steps) != 1 {
				t.Fatalf("steps after the refusal: %+v", res.Steps)
			}
			if got := w.seat(tc.owner); !reflect.DeepEqual(got, before) {
				t.Fatalf("seat %s changed: %+v, want %+v", tc.owner, got, before)
			}
			if res, code := w.run("status", "--tenant", "tenant-x"); code != 2 {
				t.Fatalf("status of the refused seat tenant-x: exit %d, result %+v; want 2, no such seat", code, res)
			}
			if got := w.read("broker", "seats.yml"); string(got) != string(registry) {
				t.Fatalf("the registry changed after a refusal:\n%s", got)
			}
			if _, err := os.Stat(filepath.Join(w.tenantsDir(), "tenant-x")); !os.IsNotExist(err) {
				t.Fatalf("the refused seat got a key folder: %v", err)
			}
		})
	}
}

// Two seats claiming one hostname at the same time, one as its domain and the
// other as its console hostname: exactly one is set up and the other is
// refused, every time.
func TestPrepareConcurrentClaimsOfOneHostnameInDifferentColumns(t *testing.T) {
	w := newWorld(t)
	for i := range 8 {
		shared := fmt.Sprintf("shared-%d.example", i)
		var wg sync.WaitGroup
		codes := make([]int, 2)
		for j, args := range [][]string{
			prepareArgs(fmt.Sprintf("tenant-d%d", i), shared, fmt.Sprintf("console-d%d.example", i)),
			prepareArgs(fmt.Sprintf("tenant-e%d", i), fmt.Sprintf("e%d.example", i), shared),
		} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, codes[j] = w.run(args...)
			}()
		}
		wg.Wait()
		if codes[0]+codes[1] != 2 || codes[0]*codes[1] != 0 {
			t.Fatalf("round %d: exits %v, want exactly one 0 and one 2", i, codes)
		}
	}
}

func TestPrepareStopsOnASigningKeyFileThatIsMissingOrUnreadable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(path string) error
	}{
		{"missing", os.Remove},
		{"unreadable", func(path string) error { return os.WriteFile(path, []byte("not a key"), 0o640) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if _, code := w.run(prepareArgs(seatB, domainB, consoleB)...); code != 0 {
				t.Fatalf("first prepare exit %d", code)
			}
			ref := w.seat(seatB).Seat.KeyRef
			if err := tc.damage(tenantkeystest.KeyFile(w.tenantsDir(), seatB, ref)); err != nil {
				t.Fatal(err)
			}
			res, code := w.run(prepareArgs(seatB, domainB, consoleB)...)
			if code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}
			wantStep(t, res, "key_file", "failed")
			if _, ok := stepResults(res)["dns"]; ok {
				t.Fatal("the run went on after the key file step failed")
			}
			if got := w.seat(seatB).Seat.KeyRef; got != ref {
				t.Fatalf("key ref = %q, want %q kept", got, ref)
			}
			if entries, _ := os.ReadDir(w.keyFolder(seatB)); len(entries) > 1 {
				t.Fatalf("a key file was created beside the seat's: %d files", len(entries))
			}
		})
	}
}

func TestPrepareRefusesHostnamesThatDoNotResolveToThePublicAddresses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		set      func(k *knobs)
		wantCode int
	}{
		{"another address", func(k *knobs) { k.dnsAnswers = map[string][]string{consoleB: {"198.51.100.7"}} }, 1},
		{"one public and one other address", func(k *knobs) {
			k.dnsAnswers = map[string][]string{domainB: {publicAddr, "198.51.100.7"}}
		}, 1},
		{"no address", func(k *knobs) { k.dnsAnswers = map[string][]string{domainB: {}} }, 1},
		{"a lookup that never answers", func(k *knobs) { k.dnsHang = true }, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.set(tc.set)
			res, code := w.run(prepareArgs(seatB, domainB, consoleB)...)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d", code, tc.wantCode)
			}
			wantStep(t, res, "dns", "failed")
			if _, err := os.Stat(w.path("proxy", seatB+".caddy")); !os.IsNotExist(err) {
				t.Fatal("the run wrote the site file after the DNS check failed")
			}
		})
	}
}

// A registry lock held past the 30-second wait fails the step with exit 4 and
// leaves the file as it was.
func TestPrepareGivesUpOnARegistryLockHeldPastTheWait(t *testing.T) {
	w := newWorld(t)
	lockPath := w.write(nil, "broker", "seats.yml.lock")
	f, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	res, code := w.run(prepareArgs(seatB, domainB, consoleB)...)
	if code != 4 {
		t.Fatalf("exit %d, want 4", code)
	}
	wantStep(t, res, "broker_entry", "failed")
	if _, err := os.Stat(w.path("broker", "seats.yml")); !os.IsNotExist(err) {
		t.Fatalf("the registry file was written without the lock: %v", err)
	}
}

// Seats prepared by two runs at the same time each get their entry, and a
// reader never sees a partial file.
func TestPrepareRunsAtTheSameTimeLoseNoRegistryEntry(t *testing.T) {
	w := newWorld(t)
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		path := w.path("broker", "seats.yml")
		for {
			select {
			case <-stop:
				readErr <- nil
				return
			default:
			}
			raw, err := os.ReadFile(path)
			partial := !strings.HasPrefix(string(raw), "exchanges:\n") || !strings.HasSuffix(string(raw), "]\n")
			if err == nil && partial {
				readErr <- fmt.Errorf("a reader saw a partial file:\n%s", raw)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for g := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 4 {
				id := fmt.Sprintf("tenant-g%d-%d", g, i)
				if _, code := w.run(prepareArgs(id, id+".exchange.example", id+".console.example")...); code != 0 {
					t.Errorf("prepare %s exit %d", id, code)
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatal(err)
	}
	if got := len(w.registry()); got != 8 {
		t.Fatalf("registry holds %d entries, want 8: %v", got, w.registry())
	}
}

func TestRunRefusesBadInput(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{
		nil,
		{"unknown"},
		{"prepare", "--tenant", seatB},
		{"prepare", "--tenant", "../x", "--domain", domainB, "--console-hostname", consoleB, "--public-address", publicAddr},
		{"prepare", "--tenant", seatB, "--domain", "https://" + domainB, "--console-hostname", consoleB, "--public-address", publicAddr},
		{"prepare", "--tenant", seatB, "--domain", domainB, "--console-hostname", consoleB, "--public-address", "nope"},
		append(prepareArgs(seatB, domainB, consoleB), "--default-credits", "[1]"),
		{"activate"},
		{"activate", "--tenant", "tenant-nobody"},
	} {
		if res, code := w.run(args...); code != 2 || res.Status != "" {
			t.Fatalf("%v: exit %d status %q, want 2 and no seat", args, code, res.Status)
		}
	}
}
