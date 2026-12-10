// Package keystoretest holds this service's producer side to the SDK's rule for
// which Web Bot Auth key is active at an instant. Two producer paths answer that
// question — custody picks the key an agent signs with (keystore.KeyStore.Active),
// and the directory publisher picks the keys an agent's directory lists — and the
// SDK answers it again on the consumer side, when a verifier selects a key from
// the published directory. This package loads the SDK's corpus of verdicts so the
// tests of both producer paths replay the same vectors the SDK is held to.
//
// Provenance and refresh rule. testdata/active-ed25519-key-vectors.json at the
// repository root is a verbatim byte copy of
// sdk/go/resolvers/testdata/active-ed25519-key-vectors.json in the pinned module
// github.com/FORA-Protocol/protocol. The copy is refreshed from the module at every
// re-pin and never edited by hand, and scripts/check-sdk-pin-consistency.sh
// enforces that: its corpus section byte-compares the copy against the module's
// and fails when the two differ. It is copied rather than read from the module
// cache because testdata cannot cross a module boundary and a cache read breaks in
// vendored or air-gapped CI.
//
// A replay gives the producer only the keys a producer could hold. A producer key
// is a decoded Ed25519 public key with a parsed validity window, so a vector key
// that cannot be decoded that way — a kty or crv other than OKP and Ed25519, an x
// that is not 32 bytes of unpadded base64url, a bound that is not RFC 3339 —
// cannot exist on the producer side and is left out. The key a vector expects the
// SDK to select is always one a producer can hold; ProducerKeys fails the test
// when it is not.
//
// Three kinds of vector have no meaning on the producer side, and a replay skips
// them with the reason ProducerSkipReason gives. A max_scan bound is an option of
// the consumer's selector: it limits how far a verifier reads into a directory
// another party published, and a producer selecting among its own keys has no such
// option. A non-empty revoked set asks the selector to pass over a revoked key,
// which needs a revocation screen the producer's selection does not have. And a
// vector that lists keys a producer could hold none of, and selects none of them,
// asks only how the consumer treats keys no producer could publish: the producer
// would be left with no key and would select none whatever its window rule did, so
// the replay would pass without testing that rule. A vector that lists no key at
// all still runs, because a producer can hold no key for an agent.
package keystoretest

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
)

// ActiveKeyCorpus is the decoded corpus: the instant every vector is judged at,
// and the vectors.
type ActiveKeyCorpus struct {
	Note    string            `json:"note"`
	Now     string            `json:"now"`
	Vectors []ActiveKeyVector `json:"vectors"`
}

// ActiveKeyVectorKey is one key of a vector's directory, spelled as the corpus
// spells it.
type ActiveKeyVectorKey struct {
	Kty       string `json:"kty"`
	Crv       string `json:"crv"`
	X         string `json:"x"`
	NotBefore string `json:"not_before"`
	NotAfter  string `json:"not_after"`
}

// ActiveKeyVector is one directory and the SDK's verdict on it: the document
// position of the key the SDK selects (-1 when it selects none), and that key's
// public key (base64url) and not_after (RFC 3339), both empty when it selects
// none. MaxScan and Revoked are options of the SDK's selector.
type ActiveKeyVector struct {
	Label            string               `json:"label"`
	Note             string               `json:"note"`
	MaxScan          *int                 `json:"max_scan"`
	Keys             []ActiveKeyVectorKey `json:"keys"`
	Revoked          []string             `json:"revoked"`
	ExpectedIndex    int                  `json:"expected_index"`
	ExpectedPub      string               `json:"expected_pub"`
	ExpectedNotAfter string               `json:"expected_not_after"`
}

// LoadActiveKeyCorpus reads the corpus at path, which is relative to the calling
// test's package directory. It fails tb when the corpus has no vectors, when a
// vector expects a key a producer cannot hold, and when the vectors a producer
// replays do not include both verdicts — at least one that selects a key and one
// that selects none. A replay asserts differently on the two, so a corpus that
// drifted to one verdict would leave half of each replay unexercised and still
// pass.
func LoadActiveKeyCorpus(tb testing.TB, path string) ActiveKeyCorpus {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		tb.Fatalf("read the active-key corpus: %v", err)
	}
	var corpus ActiveKeyCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		tb.Fatalf("decode the active-key corpus: %v", err)
	}
	if len(corpus.Vectors) == 0 {
		tb.Fatal("the active-key corpus has no vectors")
	}
	selects, none := 0, 0
	for _, v := range corpus.Vectors {
		if _, skip := v.ProducerSkipReason(); skip {
			continue
		}
		if _, want := v.ProducerKeys(tb); want < 0 {
			none++
		} else {
			selects++
		}
	}
	if selects == 0 || none == 0 {
		tb.Fatalf("the vectors a producer replays select a key %d times and none %d times; both must occur",
			selects, none)
	}
	return corpus
}

// NowInstant is the instant every vector is judged at.
func (c ActiveKeyCorpus) NowInstant(tb testing.TB) time.Time {
	tb.Helper()
	now, err := time.Parse(time.RFC3339, c.Now)
	if err != nil {
		tb.Fatalf("the active-key corpus instant %q: %v", c.Now, err)
	}
	return now
}

// ProducerSkipReason reports whether a producer cannot replay v, and why: a
// max_scan bound is an option only the consumer's selector has, a revoked set
// needs a revocation screen the producer's selection does not have, and a vector
// that selects none of its keys when a producer could hold none of them leaves
// the producer no key to select from.
func (v ActiveKeyVector) ProducerSkipReason() (reason string, skip bool) {
	switch {
	case v.MaxScan != nil:
		return "max_scan bounds how far a verifier reads into another party's directory; " +
			"a producer selecting among its own keys has no such option", true
	case len(v.Revoked) > 0:
		return "a revoked set needs a revocation screen the producer's key selection does not have", true
	case len(v.Keys) > 0 && v.ExpectedIndex < 0 && !v.anyHoldable():
		return "a producer could hold none of this vector's keys, so it selects none " +
			"whatever its window rule does", true
	default:
		return "", false
	}
}

// ProducerKeys returns the keys of v a producer could hold, in document order,
// and the position among them of the key the SDK selects (-1 when it selects
// none). A key is held when holdable decodes it, and each held key's Ref carries
// its RFC 7638 thumbprint and no subdomain.
func (v ActiveKeyVector) ProducerKeys(tb testing.TB) (keys []keystore.Key, want int) {
	tb.Helper()
	if v.ExpectedIndex < -1 || v.ExpectedIndex >= len(v.Keys) {
		tb.Fatalf("vector %q: expected_index %d does not name one of its %d keys",
			v.Label, v.ExpectedIndex, len(v.Keys))
	}
	want = -1
	for i, k := range v.Keys {
		key, held := producerKey(tb, k)
		if !held {
			if i == v.ExpectedIndex {
				tb.Fatalf("vector %q: the SDK selects key %d, which a producer cannot hold", v.Label, i)
			}
			continue
		}
		if i == v.ExpectedIndex {
			want = len(keys)
		}
		keys = append(keys, key)
	}
	return keys, want
}

// ExpectedPublic is the public key the SDK selects for v. It fails tb when v
// selects none.
func (v ActiveKeyVector) ExpectedPublic(tb testing.TB) ed25519.PublicKey {
	tb.Helper()
	pub, err := forawellknown.DecodeEd25519X(v.ExpectedPub)
	if err != nil {
		tb.Fatalf("vector %q: expected_pub: %v", v.Label, err)
	}
	return pub
}

// anyHoldable reports whether a producer could hold at least one key of v.
func (v ActiveKeyVector) anyHoldable() bool {
	for _, k := range v.Keys {
		if _, _, ok := holdable(k); ok {
			return true
		}
	}
	return false
}

// holdable decodes k the way a producer holds a key: an Ed25519 public key and a
// validity window. It reports false when no producer key can carry k: kty or crv
// is not OKP and Ed25519 ignoring case, as the SDK reads them, x does not decode
// as unpadded base64url to 32 bytes, or a bound does not parse as RFC 3339.
func holdable(k ActiveKeyVectorKey) (ed25519.PublicKey, keystore.Window, bool) {
	if !strings.EqualFold(k.Kty, "OKP") || !strings.EqualFold(k.Crv, "Ed25519") {
		return nil, keystore.Window{}, false
	}
	pub, err := forawellknown.DecodeEd25519X(k.X)
	if err != nil {
		return nil, keystore.Window{}, false
	}
	notBefore, err := time.Parse(time.RFC3339, k.NotBefore)
	if err != nil {
		return nil, keystore.Window{}, false
	}
	notAfter, err := time.Parse(time.RFC3339, k.NotAfter)
	if err != nil {
		return nil, keystore.Window{}, false
	}
	return pub, keystore.Window{NotBefore: notBefore, NotAfter: notAfter}, true
}

// producerKey is k as a producer would hold it, or false when no producer key can
// carry it.
func producerKey(tb testing.TB, k ActiveKeyVectorKey) (keystore.Key, bool) {
	tb.Helper()
	pub, window, held := holdable(k)
	if !held {
		return keystore.Key{}, false
	}
	thumbprint, err := helpers.Thumbprint(pub)
	if err != nil {
		tb.Fatalf("thumbprint of %s: %v", k.X, err)
	}
	return keystore.Key{
		Ref:    keystore.Ref{Thumbprint: thumbprint},
		Public: pub,
		Window: window,
	}, true
}
