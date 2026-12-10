//go:build integration

package seatsetup_test

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

// A seat's status and its Broker entry change together. The entry is written
// before the status change commits, so a failed write leaves the seat as it was,
// and an ordinary setup run repairs an entry an earlier run left wrong.

// breakRegistry replaces the Broker registry file with one that does not parse,
// so the next write of the seat's entry fails.
func breakRegistry(t *testing.T, w *world) {
	t.Helper()
	w.write([]byte("exchanges: [\n"), "broker", "seats.yml")
}

func TestActivateKeepsTheSeatPendingWhenItsBrokerEntryCannotBeWritten(t *testing.T) {
	w := preparedSeat(t)
	breakRegistry(t, w)
	res, code := w.run("activate", "--tenant", seatB)
	if code != 1 || res.Status == "active" {
		t.Fatalf("activate with a broken registry file: exit %d, result %+v; want 1 and not active", code, res)
	}
	if got := w.seat(seatB).Status; got != "pending" {
		t.Fatalf("seat = %s, want pending: it would take business the Broker entry does not allow", got)
	}
}

func TestResumeKeepsTheSeatSuspendedWhenItsBrokerEntryCannotBeWritten(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "maintenance"); code != 0 {
		t.Fatalf("suspend exit %d", code)
	}
	breakRegistry(t, w)
	res, code := w.run("resume", "--tenant", seatB, "--reason", "maintenance over")
	if code != 1 {
		t.Fatalf("resume with a broken registry file: exit %d, result %+v; want 1", code, res)
	}
	if got := w.seat(seatB).Status; got != "suspended" {
		t.Fatalf("seat = %s, want suspended", got)
	}
}

// A suspend whose entry write failed leaves the seat suspended and its entry
// VERIFIED. A later setup run (prepare, then activate) sets the entry BLOCKED and
// leaves the seat suspended.
func TestSetupRepairsTheVerifiedEntryOfASuspendedSeat(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "abuse report"); code != 0 {
		t.Fatalf("suspend exit %d", code)
	}
	w.write(
		[]byte(strings.Replace(string(w.read("broker", "seats.yml")), "BLOCKED", "VERIFIED", 1)),
		"broker",
		"seats.yml",
	)
	wantEntry(t, w, "VERIFIED")

	if _, code := w.run(prepareArgs(seatB, domainB, consoleB, "--broker-exchange-id", brokerIDB)...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	res, code := w.run("activate", "--tenant", seatB)
	if code != 0 || res.Status != "suspended" {
		t.Fatalf("activate on a suspended seat: exit %d, result %+v; want 0 and suspended", code, res)
	}
	wantStep(t, res, "broker_entry", "done")
	wantEntry(t, w, "BLOCKED")
}

// A run whose host command was killed keeps running in its container and keeps
// the seat's run lock. A second run for the seat waits for it at most the lock
// wait, then gives up with exit 4 and changes nothing, so a suspend can never
// overlap an activation still in flight.
func TestASecondRunForTheSeatWaitsForTheRunInFlight(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	lockPath := w.write(nil, "locks", seatB+".run.lock")
	f, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	res, code := w.run("suspend", "--tenant", seatB, "--reason", "abuse report")
	if code != 4 || len(res.Steps) != 0 {
		t.Fatalf("suspend while a run holds the seat: exit %d, result %+v; want 4 and no step", code, res)
	}
	if got := w.seat(seatB).Status; got != "active" {
		t.Fatalf("seat = %s, want active", got)
	}
	wantEntry(t, w, "VERIFIED")

	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "abuse report"); code != 0 {
		t.Fatalf("suspend after the run ended: exit %d", code)
	}
}
