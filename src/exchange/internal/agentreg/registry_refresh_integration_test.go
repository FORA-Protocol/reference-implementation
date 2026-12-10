//go:build integration

package agentreg_test

import (
	"net/http"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/agentreg"
)

// TestRegistry_RefreshDirectoryKey_RepinsRotatedKey proves the fix for the
// key-rotation lockout: once an agent is registered, RefreshDirectoryKey
// re-fetches its WBA directory and re-pins the currently-valid key, so a caller
// that rotated its signing key is recognized without operator DB surgery.
func TestRegistry_RefreshDirectoryKey_RepinsRotatedKey(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, _, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	keyA := mustEd25519(t)
	keyB := mustEd25519(t)
	agentID := "agent.repin.test"
	origin := newFixtureOrigin(t, agentID, []fixtureKey{{
		kid: "a", pub: keyA,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	rw.set(agentID, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("initial register: %v", err)
	}
	if got, _ := reg.LookupPublicKey(ctx, agentID); !keyA.Equal(got) {
		t.Fatal("keyA must be pinned after initial registration")
	}

	// The agent rotates: its directory now publishes keyB instead of keyA.
	origin.setKeys(agentID, []fixtureKey{{
		kid: "b", pub: keyB,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})

	if err := reg.RefreshDirectoryKey(ctx, agentID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got, _ := reg.LookupPublicKey(ctx, agentID); !keyB.Equal(got) {
		t.Fatal("RefreshDirectoryKey must re-pin the rotated key keyB")
	}
}

// TestRegistry_RefreshDirectoryKey_Debounced proves the re-fetch is bounded: a
// burst of refreshes for one directory within the debounce window coalesces into
// a single WBA-directory fetch, so a stream of key-mismatch requests cannot
// amplify into a fetch storm against the directory host. The clock is fixed, so
// every refresh falls inside the one-minute window.
//
// The burst deliberately uses a DIFFERENT SPELLING of the one directory each
// time. The window is documented as one fetch per window per directory, and a
// debounce keyed on the caller's text would make it one fetch per window per
// SPELLING instead — one victim host, as many fetch budgets as the caller cares
// to invent, which is no bound at all. One of the two production callers passes
// an unverified caller_id straight off a catalog push, so the spellings really
// are caller-chosen. Every entry below is the same directory to DNS.
func TestRegistry_RefreshDirectoryKey_Debounced(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rw := newHostRewriter()
	reg := agentreg.New(agentreg.Config{
		Repo:            newTestAgentRepo(t),
		HTTP:            &http.Client{Transport: rw},
		Clock:           &fixedClock{now: now},
		RefreshDebounce: time.Minute,
	})
	ctx := t.Context()

	keyA := mustEd25519(t)
	agentID := "agent.debounce.test"
	origin := newFixtureOrigin(t, agentID, []fixtureKey{{
		kid: "a", pub: keyA,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	rw.set(agentID, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register: %v", err)
	}
	base := origin.hitCount()

	spellings := []string{
		agentID,
		"https://" + agentID,          // scheme
		"HTTPS://Agent.Debounce.Test", // scheme and case
		agentID + ".",                 // trailing root dot
		"https://" + agentID + ":443", // the port https already implies
		"https://" + agentID + ":0443",
	}
	for _, spelling := range spellings {
		if err := reg.RefreshDirectoryKey(ctx, spelling); err != nil {
			t.Fatalf("refresh %q: %v", spelling, err)
		}
	}
	if fetched := origin.hitCount() - base; fetched != 1 {
		t.Fatalf("debounce: want exactly 1 directory fetch for %d refreshes of one directory, got %d — "+
			"the anti-amplification bound is per-directory, not per-spelling", len(spellings), fetched)
	}
}
