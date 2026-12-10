//go:build integration

package seatsetup_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// Key rotation through the program. The design's timings: a next key signs
// 70 minutes after it is published at the earliest, and a previous key is
// retired 24 hours after its successor began to sign. The clock is moved
// between runs; the history is read back through fora-seat status.
//
// That a purchase accepts an offer the retained previous key signed is proven
// through the Exchange's own surface by
// TestTenantKeys_RotationListsTheNextKeyAndKeepsThePreviousWhileItsFileRemains
// in src/exchange/internal/transport/tenant_keys_integration_test.go.

const (
	leadTime  = 70 * time.Minute
	retention = 24 * time.Hour
)

// rotatingSeat is seat B, prepared and active, with the clock a minute past the
// creation of its first key, so the next key's name differs from it.
func rotatingSeat(t *testing.T) *world {
	t.Helper()
	w := preparedSeat(t)
	if _, code := w.run("activate", "--tenant", seatB); code != 0 {
		t.Fatalf("activate exit %d", code)
	}
	w.clock.advance(time.Minute)
	return w
}

// keyFiles are the names in seat B's key folder.
func (w *world) keyFiles() []string {
	w.t.Helper()
	entries, err := os.ReadDir(w.keyFolder(seatB))
	if err != nil {
		w.t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// history is seat B's history of the key ref.
func (w *world) history(ref string) seatsetup.KeyState {
	w.t.Helper()
	keys := w.seat(seatB).Seat.Keys
	i := slices.IndexFunc(keys, func(k seatsetup.KeyState) bool { return k.KeyRef == ref })
	if i < 0 {
		w.t.Fatalf("no history for the key %s: %+v", ref, keys)
	}
	return keys[i]
}

// rotateWant runs rotate with flags and checks its exit status and the result
// of the step named step.
func (w *world) rotateWant(code int, step, result string, flags ...string) seatsetup.Result {
	w.t.Helper()
	res, got := w.run(append([]string{"rotate", "--tenant", seatB}, flags...)...)
	if got != code {
		w.t.Fatalf("rotate %v: exit %d, want %d: %+v", flags, got, code, res.Steps)
	}
	if step != "" {
		wantStep(w.t, res, step, result)
	}
	return res
}

// wantStore checks what the Exchange's key store reads from the folder: the
// number of keys it publishes and the key the seat's row names to sign.
func (w *world) wantStore(keys int, signing string) {
	w.t.Helper()
	store := tenantkeys.NewStore(tenantkeys.FolderSource(w.tenantsDir()), time.Now)
	if err := store.Load(w.ctx, repo.Tenant{ID: seatB, Ed25519KeyRef: w.seat(seatB).Seat.KeyRef}); err != nil {
		w.t.Fatal(err)
	}
	set, err := store.For(seatB)
	if err != nil {
		w.t.Fatal(err)
	}
	if len(set.PublicKeys()) != keys || set.SigningRef() != signing {
		w.t.Fatalf("the store holds %d keys signing with %s, want %d signing with %s",
			len(set.PublicKeys()), set.SigningRef(), keys, signing)
	}
}

func TestRotatePublishesSwitchesAndRetiresInTurn(t *testing.T) {
	w := rotatingSeat(t)
	first := w.seat(seatB).Seat.KeyRef

	w.rotateWant(0, "publish", "done")
	files := w.keyFiles()
	if len(files) != 2 {
		t.Fatalf("key folder after publish = %v, want two files", files)
	}
	next := files[slices.IndexFunc(files, func(f string) bool { return f != first })]
	w.wantStore(2, first)

	// Before the lead time the plain run reports what is pending, and the
	// forced steps out of order are refused.
	res := w.rotateWant(0, "pending", "skipped")
	if !strings.Contains(res.Steps[0].Detail, next) {
		t.Fatalf("the pending step does not name the next key: %+v", res.Steps)
	}
	w.rotateWant(2, "switch", "failed", "--switch")
	w.rotateWant(2, "retire", "failed", "--retire")
	w.rotateWant(2, "publish", "failed", "--publish-only")
	if got := w.seat(seatB).Seat.KeyRef; got != first {
		t.Fatalf("a refused run switched the key to %s", got)
	}

	w.clock.advance(leadTime)
	w.rotateWant(0, "switch", "done")
	if got := w.seat(seatB).Seat.KeyRef; got != next {
		t.Fatalf("signing key = %s, want %s", got, next)
	}
	w.wantStore(2, next)
	switched := w.history(next).SwitchedAt

	// A rerun does not repeat the switch that committed: the retention is
	// pending, and a forced switch finds no next key.
	w.rotateWant(0, "pending", "skipped")
	w.rotateWant(2, "switch", "failed", "--switch")
	w.rotateWant(2, "retire", "failed", "--retire")
	if got := w.history(next).SwitchedAt; got == nil || !got.Equal(*switched) {
		t.Fatalf("switched_at moved from %v to %v", switched, got)
	}

	w.clock.advance(retention)
	w.rotateWant(0, "retire", "done")
	if files := w.keyFiles(); len(files) != 1 || files[0] != next {
		t.Fatalf("key folder after retire = %v, want only %s", files, next)
	}
	w.wantStore(1, next)
	old, cur := w.history(first), w.history(next)
	if old.RetiredAt == nil || cur.SwitchedAt == nil || cur.RetiredAt != nil ||
		cur.SwitchedAt.Sub(cur.PublishedAt) < leadTime || old.RetiredAt.Sub(*cur.SwitchedAt) < retention {
		t.Fatalf("history: previous %+v, current %+v", old, cur)
	}
}

func TestRotateRecoversFromARunThatStoppedHalfway(t *testing.T) {
	t.Run("a key file with no history is recorded", func(t *testing.T) {
		w := rotatingSeat(t)
		w.writeKey(seatB, "ed25519-20260101T000000Z")
		before := w.clock.Now()
		w.rotateWant(0, "publish", "done")
		if files := w.keyFiles(); len(files) != 2 {
			t.Fatalf("the rerun created another key file: %v", files)
		}
		if k := w.history("ed25519-20260101T000000Z"); k.PublishedAt.Before(before.Add(-time.Second)) {
			t.Fatalf("published_at = %s, want the rerun's time", k.PublishedAt)
		}
		// The lead time runs from the record, not from the file.
		w.rotateWant(2, "switch", "failed", "--switch")
	})
	t.Run("a retired key's missing file is marked", func(t *testing.T) {
		w := rotatingSeat(t)
		first := w.seat(seatB).Seat.KeyRef
		w.rotateWant(0, "publish", "done")
		w.clock.advance(leadTime)
		w.rotateWant(0, "switch", "done")
		w.clock.advance(retention)
		if err := os.Remove(tenantkeystest.KeyFile(w.tenantsDir(), seatB, first)); err != nil {
			t.Fatal(err)
		}
		w.rotateWant(0, "retire", "done")
		if w.history(first).RetiredAt == nil {
			t.Fatalf("the previous key is not marked retired: %+v", w.history(first))
		}
	})
}

func TestRotateRefusesAPendingSeatAndTwoForcedSteps(t *testing.T) {
	w := preparedSeat(t)
	w.rotateWant(2, "", "")
	if _, code := w.run("activate", "--tenant", seatB); code != 0 {
		t.Fatalf("activate exit %d", code)
	}
	w.rotateWant(2, "", "", "--switch", "--retire")
}

func TestRevokeReplacesASuspendedSeatsSigningKeyAndResumeWaitsTheLeadTime(t *testing.T) {
	w := rotatingSeat(t)
	first := w.seat(seatB).Seat.KeyRef
	w.rotateWant(2, "", "", "--revoke", first)
	if files := w.keyFiles(); len(files) != 1 {
		t.Fatalf("a refused revoke deleted the key: %v", files)
	}

	if _, code := w.run("suspend", "--tenant", seatB, "--reason", "key compromised"); code != 0 {
		t.Fatalf("suspend exit %d", code)
	}
	w.rotateWant(0, "revoke", "done", "--revoke", first)
	if files := w.keyFiles(); len(files) != 0 {
		t.Fatalf("key folder after revoke = %v, want empty", files)
	}
	if w.history(first).RetiredAt == nil {
		t.Fatal("the revoked key is not marked retired")
	}

	// The next rotate creates the next key and signs with it at once.
	w.clock.advance(time.Second)
	res := w.rotateWant(0, "publish", "done")
	wantStep(t, res, "switch", "done")
	seat := w.seat(seatB)
	if files := w.keyFiles(); len(files) != 1 || files[0] != seat.Seat.KeyRef || seat.Seat.KeyRef == first {
		t.Fatalf("key folder %v, signing key %s, want one new key that signs", files, seat.Seat.KeyRef)
	}

	res, code := w.run("resume", "--tenant", seatB, "--reason", "new key")
	if code != 1 || res.Status != "suspended" {
		t.Fatalf("resume within the lead time: exit %d status %q, want 1 and suspended", code, res.Status)
	}
	wantStep(t, res, "lead_time", "failed")
	if got := w.registry()[seatB]["trust_level"]; got != "BLOCKED" {
		t.Fatalf("trust level = %v, want BLOCKED", got)
	}

	w.clock.advance(leadTime)
	res, code = w.run("resume", "--tenant", seatB, "--reason", "new key")
	if code != 0 || res.Status != "active" {
		t.Fatalf("resume after the lead time: exit %d, result %+v", code, res)
	}
	if got := w.registry()[seatB]["trust_level"]; got != "VERIFIED" {
		t.Fatalf("trust level = %v, want VERIFIED", got)
	}
}
