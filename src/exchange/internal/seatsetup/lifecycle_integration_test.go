//go:build integration

package seatsetup_test

import (
	"testing"
)

// The Broker id seat B's entry is written under, which differs from its tenant
// id, so a test sees that suspend and resume keep the id the file holds.
const brokerIDB = "broker-seat-b"

// activeSeatUnderBrokerID prepares seat B with its own Broker id, writes its
// credentials file and activates it.
func activeSeatUnderBrokerID(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.addSeat(seatB, domainB, consoleB)
	if _, code := w.run(prepareArgs(seatB, domainB, consoleB, "--broker-exchange-id", brokerIDB)...); code != 0 {
		t.Fatalf("prepare exit %d", code)
	}
	w.writeCredentials(seatB, consoleB, "client-b")
	if _, code := w.run("activate", "--tenant", seatB); code != 0 {
		t.Fatalf("activate exit %d", code)
	}
	return w
}

// wantEntry checks that the registry holds seat B's entry under brokerIDB, at
// trust, and under no other id.
func wantEntry(t *testing.T, w *world, trust string) {
	t.Helper()
	reg := w.registry()
	if got := reg[brokerIDB]["trust_level"]; got != trust {
		t.Fatalf("the entry %s is %v, want %s: %v", brokerIDB, got, trust, reg)
	}
	if _, ok := reg[seatB]; ok {
		t.Fatalf("the registry has a second entry for the seat under its tenant id: %v", reg)
	}
}

func TestSuspendStoresTheReasonAndBlocksTheEntryUnderItsID(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	before := w.seat(seatB)
	res, code := w.run("suspend", "--tenant", seatB, "--reason", "abuse report")
	if code != 0 || res.Status != "suspended" {
		t.Fatalf("suspend: exit %d, result %+v", code, res)
	}
	wantStep(t, res, "suspend", "done")
	wantStep(t, res, "broker_entry", "kept")
	after := w.seat(seatB)
	if after.Status != "suspended" || after.Seat.StatusReason != "abuse report" {
		t.Fatalf("seat = %s %q, want suspended with the reason", after.Status, after.Seat.StatusReason)
	}
	if !after.Seat.StatusChangedAt.After(before.Seat.StatusChangedAt) {
		t.Fatalf("status_changed_at did not move: %s, then %s", before.Seat.StatusChangedAt, after.Seat.StatusChangedAt)
	}
	wantEntry(t, w, "BLOCKED")

	res, code = w.run("suspend", "--tenant", seatB, "--reason", "again")
	if code != 0 {
		t.Fatalf("a second suspend: exit %d", code)
	}
	wantOnlyKeptOrSkipped(t, res)
	if again := w.seat(
		seatB,
	); again.Seat.StatusReason != "abuse report" ||
		!again.Seat.StatusChangedAt.Equal(after.Seat.StatusChangedAt) {
		t.Fatalf("a second suspend changed the seat: %q %s", again.Seat.StatusReason, again.Seat.StatusChangedAt)
	}
}

func TestResumeActivatesASuspendedSeatOnlyWhenEveryCheckPasses(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "maintenance"); code != 0 {
		t.Fatalf("suspend exit %d", code)
	}
	before := w.seat(seatB)

	w.set(func(k *knobs) { k.manifestDomain = "other.exchange.example" })
	res, code := w.run("resume", "--tenant", seatB, "--reason", "maintenance over")
	if code != 1 || res.Status != "suspended" {
		t.Fatalf("resume with a failing check: exit %d status %q, want 1 and suspended", code, res.Status)
	}
	wantStep(t, res, "manifest", "failed")
	wantEntry(t, w, "BLOCKED")
	if got := w.seat(seatB); got.Status != "suspended" {
		t.Fatalf("seat = %s, want suspended", got.Status)
	}

	w.set(func(k *knobs) { k.manifestDomain = "" })
	res, code = w.run("resume", "--tenant", seatB, "--reason", "maintenance over")
	if code != 0 || res.Status != "active" {
		t.Fatalf("resume: exit %d, result %+v", code, res)
	}
	wantStep(t, res, "resume", "done")
	wantEntry(t, w, "VERIFIED")
	after := w.seat(seatB)
	if after.Status != "active" || after.Seat.StatusReason != "maintenance over" {
		t.Fatalf("seat = %s %q, want active with the reason", after.Status, after.Seat.StatusReason)
	}
	if after.TenantID != before.TenantID || after.Seat.KeyRef != before.Seat.KeyRef ||
		after.Seat.LedgerNamespace == nil || *after.Seat.LedgerNamespace != *before.Seat.LedgerNamespace {
		t.Fatalf("resume changed the seat's identity: before %+v, after %+v", before, after)
	}
}

func TestSuspendAndResumeRefuseAnEmptyReasonAndAnUnknownSeat(t *testing.T) {
	w := activeSeatUnderBrokerID(t)
	before := w.seat(seatB)
	for _, cmd := range []string{"suspend", "resume"} {
		for name, args := range map[string][]string{
			"no reason":       {cmd, "--tenant", seatB},
			"a blank reason":  {cmd, "--tenant", seatB, "--reason", "  "},
			"an unknown seat": {cmd, "--tenant", "tenant-unknown", "--reason", "test"},
		} {
			t.Run(cmd+" with "+name, func(t *testing.T) {
				res, code := w.run(args...)
				if code != 2 || len(res.Steps) != 0 {
					t.Fatalf("exit %d steps %+v, want 2 and no step", code, res.Steps)
				}
			})
		}
	}
	after := w.seat(seatB)
	if after.Status != before.Status || !after.Seat.StatusChangedAt.Equal(before.Seat.StatusChangedAt) {
		t.Fatalf("a refused run changed the seat: %+v", after)
	}
	wantEntry(t, w, "VERIFIED")
}

func TestResumeRefusesAPendingSeat(t *testing.T) {
	w := preparedSeat(t)
	res, code := w.run("resume", "--tenant", seatB, "--reason", "test")
	if code != 2 || res.Status != "pending" {
		t.Fatalf("exit %d status %q, want 2 and pending", code, res.Status)
	}
}
