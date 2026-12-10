//go:build integration

package keystore_test

import (
	"errors"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore/keystoretest"
)

// activeKeyCorpus is the repository-root copy of the SDK's active-key corpus,
// relative to this package directory.
const activeKeyCorpus = "../../../../testdata/active-ed25519-key-vectors.json"

// TestSigningKeySelectionMatchesTheCorpus replays the SDK's active-key corpus
// against the key this service signs an agent's requests with. For each vector
// the store holds one key per vector key a producer could hold, with that key's
// window, listed in the vector's document order. Asked at the corpus instant,
// Active must return the key at the position the SDK selects, or ErrNotFound when
// the SDK selects none.
//
// Vault mints the keys, so the stored public keys are not the vector's x values,
// and the comparison is by position in the listing, never by key bytes. The
// listing is newest first, so the keys are created in reverse document order on a
// clock that steps forward between creates. The test checks that List reproduces
// document order before it asks Active, because a replay over a listing in any
// other order would compare nothing.
//
// The legs this traverses: KeyStore.Create → Vault → KeyStore.List and
// KeyStore.Active, all through the custody port production uses. Each subtest
// starts from an empty Vault mount.
func TestSigningKeySelectionMatchesTheCorpus(t *testing.T) {
	corpus := keystoretest.LoadActiveKeyCorpus(t, activeKeyCorpus)
	now := corpus.NowInstant(t)
	for _, v := range corpus.Vectors {
		t.Run(v.Label, func(t *testing.T) {
			if reason, skip := v.ProducerSkipReason(); skip {
				t.Skip(reason)
			}
			held, want := v.ProducerKeys(t)
			store, clk := newStore(t)
			clk.SetNow(now.Add(-time.Hour))
			created := createInDocumentOrder(t, store, clk, held)
			clk.SetNow(now)
			active, err := store.Active(t.Context(), agent)
			if want < 0 {
				if !errors.Is(err, keystore.ErrNotFound) {
					t.Fatalf("Active = (%+v, %v), want ErrNotFound: the SDK selects no key of this vector",
						active.Ref, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Active: %v", err)
			}
			if active.Ref != created[want].Ref {
				t.Errorf("Active returns the key at listing position %d, want position %d",
					positionOf(created, active.Ref), want)
			}
		})
	}
}

// createInDocumentOrder stores one key per held key, with that key's window, so
// that List returns them in the order given, and returns the stored keys indexed
// by that order. List is newest first, so the last key is created first.
func createInDocumentOrder(
	t *testing.T, store keystore.KeyStore, clk *clock.DeterministicClock, held []keystore.Key,
) []keystore.Key {
	t.Helper()
	created := make([]keystore.Key, len(held))
	for i := len(held) - 1; i >= 0; i-- {
		key, err := store.Create(t.Context(), agent, held[i].Window)
		if err != nil {
			t.Fatalf("create key %d: %v", i, err)
		}
		created[i] = key
		clk.Advance(time.Second)
	}
	listed, err := store.List(t.Context(), agent)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != len(created) {
		t.Fatalf("List returns %d keys, want %d", len(listed), len(created))
	}
	for i := range created {
		if listed[i].Ref != created[i].Ref {
			t.Fatalf("List position %d holds a different key than document position %d: "+
				"the listing does not reproduce document order", i, i)
		}
	}
	return created
}

// positionOf is the position of ref in keys, or -1.
func positionOf(keys []keystore.Key, ref keystore.Ref) int {
	for i, k := range keys {
		if k.Ref == ref {
			return i
		}
	}
	return -1
}
