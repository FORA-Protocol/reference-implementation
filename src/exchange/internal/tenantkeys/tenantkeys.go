// Package tenantkeys holds the Ed25519 keys of every seat this Exchange serves.
//
// Each seat has a key folder with one file per key, named by its key ref. Every
// key in the folder is published in the seat's key directory and accepted when
// a purchase presents an offer: the current key, and during a rotation the next
// key and the previous key. tenants.ed25519_key_ref names the one key that signs
// the seat's offers and delivery URLs.
//
// The keys are read again with every reread of the seat map, as one of its
// checks. A seat whose folder or any key file in it cannot be read or parsed,
// or whose folder has no file for the key its row names, fails that check: it
// answers unavailable, and nothing it held before is used. The Exchange only
// reads the folder. It never creates, replaces or deletes a key file.
package tenantkeys

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/signing"
)

// Key is one Ed25519 key of a seat, under its key ref.
type Key struct {
	Ref     string
	Private ed25519.PrivateKey
}

// public returns the key's public half.
func (k Key) public() ed25519.PublicKey {
	pub, _ := k.Private.Public().(ed25519.PublicKey)
	return pub
}

// Set is the keys one seat holds, as one read found them. It does not change
// after it is built.
type Set struct {
	keys       []Key
	signingRef string
	signer     *signing.Ed25519Signer
	loadedAt   time.Time
}

// NewSet builds the key set whose key under signingRef signs. keys must hold
// that key, no ref twice and no key under two refs.
func NewSet(signingRef string, loadedAt time.Time, keys ...Key) (*Set, error) {
	sorted := append([]Key(nil), keys...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Ref < sorted[j].Ref })
	var signer *signing.Ed25519Signer
	seen := map[string]string{}
	for i, k := range sorted {
		if i > 0 && sorted[i-1].Ref == k.Ref {
			return nil, fmt.Errorf("tenantkeys: key ref %q appears twice", k.Ref)
		}
		if len(k.Private) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("tenantkeys: key %q is not an Ed25519 private key", k.Ref)
		}
		// One key under two refs would be listed twice in the key directory.
		if other, dup := seen[string(k.public())]; dup {
			return nil, fmt.Errorf("tenantkeys: key files %q and %q hold the same key", other, k.Ref)
		}
		seen[string(k.public())] = k.Ref
		if k.Ref != signingRef {
			continue
		}
		s, err := signing.NewEd25519Signer(k.public(), k.Private)
		if err != nil {
			return nil, fmt.Errorf("tenantkeys: key %q: %w", k.Ref, err)
		}
		signer = s
	}
	if signer == nil {
		return nil, fmt.Errorf("tenantkeys: no key file for the signing key ref %q", signingRef)
	}
	return &Set{keys: sorted, signingRef: signingRef, signer: signer, loadedAt: loadedAt}, nil
}

// Signer signs the seat's offers.
func (s *Set) Signer() *signing.Ed25519Signer { return s.signer }

// SigningRef is the ref of the key that signs.
func (s *Set) SigningRef() string { return s.signingRef }

// LoadedAt is when the keys were read.
func (s *Set) LoadedAt() time.Time { return s.loadedAt }

// PublicKeys are the public halves of every key the seat holds, in ref order.
// They are what its key directory lists.
func (s *Set) PublicKeys() []ed25519.PublicKey {
	out := make([]ed25519.PublicKey, len(s.keys))
	for i, k := range s.keys {
		out[i] = k.public()
	}
	return out
}

// DirectorySigners sign the seat's key directory response, one per key and in
// the order of PublicKeys, each under its key's RFC 7638 thumbprint: a verifier
// trusts only the listed keys that signed the response.
func (s *Set) DirectorySigners() ([]helpers.Signer, error) {
	out := make([]helpers.Signer, len(s.keys))
	for i, k := range s.keys {
		keyID, err := helpers.Thumbprint(k.public())
		if err != nil {
			return nil, fmt.Errorf("tenantkeys: key %q thumbprint: %w", k.Ref, err)
		}
		if out[i], err = helpers.NewEd25519Signer(keyID, k.Private); err != nil {
			return nil, fmt.Errorf("tenantkeys: key %q: %w", k.Ref, err)
		}
	}
	return out, nil
}

// OfferKey returns the seat key whose signature offer carries, and false when
// none of the seat's keys signed it. Expiry is not checked here.
func (s *Set) OfferKey(offer *forav1.Offer) (ed25519.PublicKey, bool) {
	for _, k := range s.keys {
		pub := k.public()
		if helpers.VerifyOffer(offer, offer.GetSignature(), pub) == nil {
			return pub, true
		}
	}
	return nil, false
}

// Ed25519 returns the seat's key under ref. It is the Ed25519 half of the key
// store a delivery URL is signed through.
func (s *Set) Ed25519(ref string) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	for _, k := range s.keys {
		if k.Ref == ref {
			return k.public(), k.Private, nil
		}
	}
	return nil, nil, fmt.Errorf("tenantkeys: the seat holds no key %q", ref)
}

// Source reads the keys of one seat.
type Source func(t repo.Tenant) ([]Key, error)

// FolderSource reads each seat's keys from <root>/<tenant_id>/keys. Every entry
// in that folder is a key file named by its key ref, holding a PKCS#8 PEM
// Ed25519 private key. A folder that is missing, or an entry that is not a
// readable key file, is an error: no key is skipped.
func FolderSource(root string) Source {
	return func(t repo.Tenant) ([]Key, error) {
		if t.ID == "" || t.ID != filepath.Base(t.ID) || t.ID == "." || t.ID == ".." {
			return nil, fmt.Errorf("tenantkeys: tenant id %q cannot name a folder", t.ID)
		}
		return readFolder(Folder(root, t.ID))
	}
}

// Folder is the key folder of the seat tenantID under root, the folder
// FolderSource reads.
func Folder(root, tenantID string) string {
	return filepath.Join(root, tenantID, "keys")
}

func readFolder(dir string) ([]Key, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("tenantkeys: read key folder: %w", err)
	}
	keys := make([]Key, 0, len(entries))
	for _, e := range entries {
		raw, err := configuredfile.Read(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("tenantkeys: read key file %q: %w", e.Name(), err)
		}
		priv, err := pemkeys.ParseEd25519Private(raw)
		if err != nil {
			// The parse error is not wrapped: it could quote the file's bytes.
			return nil, fmt.Errorf("tenantkeys: key file %q is not a PKCS#8 PEM Ed25519 private key", e.Name())
		}
		keys = append(keys, Key{Ref: e.Name(), Private: priv})
	}
	return keys, nil
}

// FixedSource gives every seat the same keys. It is the single-key setup of a
// deployment without seat key folders: the one key from the environment, under
// its configured ref, and only a seat whose row names that ref can sign.
func FixedSource(keys ...Key) Source {
	return func(repo.Tenant) ([]Key, error) { return keys, nil }
}

// Resolver returns a seat's key set. Store is the production one.
type Resolver interface {
	For(tenantID string) (*Set, error)
}

// ErrNoKeys is returned for a seat whose keys are not loaded: the seat map has
// not read it yet, or its last read failed.
var ErrNoKeys = errors.New("tenantkeys: the seat's keys are not loaded")

// Store holds the key set of every seat. It is safe for concurrent use.
type Store struct {
	source Source
	now    func() time.Time

	mu   sync.RWMutex
	sets map[string]*Set
}

// NewStore returns an empty store that reads keys from source, dated by now.
func NewStore(source Source, now func() time.Time) *Store {
	return &Store{source: source, now: now, sets: map[string]*Set{}}
}

// Load reads seat t's keys and replaces its set. On failure the seat's set is
// removed, so nothing signs or verifies with keys that may be gone. Its
// signature is a seat-map check's.
func (s *Store) Load(_ context.Context, t repo.Tenant) error {
	set, err := s.read(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		delete(s.sets, t.ID)
		return err
	}
	s.sets[t.ID] = set
	return nil
}

func (s *Store) read(t repo.Tenant) (*Set, error) {
	keys, err := s.source(t)
	if err != nil {
		return nil, err
	}
	return NewSet(t.Ed25519KeyRef, s.now(), keys...)
}

// For returns the key set of the seat tenantID.
func (s *Store) For(tenantID string) (*Set, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	set, ok := s.sets[tenantID]
	if !ok {
		return nil, ErrNoKeys
	}
	return set, nil
}
