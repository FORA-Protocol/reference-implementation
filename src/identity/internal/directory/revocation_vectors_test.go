// Cross-implementation replay of the SDK's revocation-membership corpus against
// the revocation lists this service builds. The SDK's WBAKeyResolver.Revoked is
// the consumer's verdict on whether a key is revoked: membership in the
// revocation list of the directory the key is asked about, and in no other
// directory's list. This service is the producer of those lists and of the
// directories that advertise them, so the corpus is replayed with every served
// document built by the producer's own builders and every verdict read back
// through the real SDK resolver.
//
// Provenance and refresh rule. testdata/revocation-membership-vectors.json at
// the repository root is a verbatim byte copy of
// sdk/go/resolvers/testdata/revocation-membership-vectors.json in the pinned
// module github.com/FORA-Protocol/protocol. The copy is refreshed from the module
// at every re-pin and never edited by hand, and
// scripts/check-sdk-pin-consistency.sh enforces that: its corpus section
// byte-compares the copy against the module's and fails when the two differ. It
// is copied rather than read from the module cache because testdata cannot cross
// a module boundary and a cache read breaks in vendored or air-gapped CI.
package directory_test

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	rwtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/directory"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
)

// revocationCorpusPath is the repository-root copy of the SDK's
// revocation-membership corpus, relative to this package directory.
const revocationCorpusPath = "../../../../testdata/revocation-membership-vectors.json"

// revocationCorpus is the decoded corpus: the instant the lists are dated and
// the resolver is clocked at, the served directories, and the questions asked.
type revocationCorpus struct {
	AsOf        string                `json:"as_of"`
	Directories []revocationDirectory `json:"directories"`
	Cases       []revocationCase      `json:"cases"`
}

// revocationDirectory is one served directory: the keys it lists, its own
// revocation list, and the thumbprint resolved against it to load that list.
// Directory is a symbolic name ("A", "B"), because each directory is served on a
// loopback origin whose port is only known at run time.
type revocationDirectory struct {
	Directory       string          `json:"directory"`
	DirectoryKeys   []revocationKey `json:"directory_keys"`
	Revoked         []string        `json:"revoked"`
	PrimeThumbprint string          `json:"prime_thumbprint"`
	PrimeResolves   bool            `json:"prime_resolves"`
}

// revocationKey is one listed key: its public x and its validity window.
type revocationKey struct {
	X         string `json:"x"`
	NotBefore string `json:"not_before"`
	NotAfter  string `json:"not_after"`
}

// revocationCase asks whether thumbprint is revoked by the directory named
// Directory ("" for none), written as an https origin ("origin") or as a bare
// host:port ("bare").
type revocationCase struct {
	Label           string `json:"label"`
	Thumbprint      string `json:"thumbprint"`
	Directory       string `json:"directory"`
	Form            string `json:"form"`
	ExpectedRevoked bool   `json:"expected_revoked"`
}

func loadRevocationCorpus(t *testing.T, path string) revocationCorpus {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("read the revocation-membership corpus: %v", err)
	}
	var corpus revocationCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatalf("decode the revocation-membership corpus: %v", err)
	}
	revoked, kept := 0, 0
	for _, c := range corpus.Cases {
		if c.ExpectedRevoked {
			revoked++
		} else {
			kept++
		}
	}
	// The assertion has a revoked branch and an unrevoked one, and the vector
	// decides which runs, so a corpus that drifted to one verdict would still pass.
	if revoked == 0 || kept == 0 {
		t.Fatalf("the corpus has %d revoked and %d unrevoked cases; both must occur", revoked, kept)
	}
	return corpus
}

// newListedKey mints a key for a directory to list, valid over w, and returns it
// with its private half, which signs the directory response.
func newListedKey(t *testing.T, w keystore.Window) (keystore.Key, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	thumbprint, err := helpers.Thumbprint(pub)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	return keystore.Key{Ref: keystore.Ref{Thumbprint: thumbprint}, Public: pub, Window: w}, priv
}

// servedDirectory is one corpus directory as this test serves it.
type servedDirectory struct {
	spec   revocationDirectory
	origin *rwtestutil.Origin
	keys   []keystore.Key
	privs  []ed25519.PrivateKey
}

// thumbprintMap is the one substitution the replay makes. The corpus gives only
// the public x of each listed key, and the SDK hands out only the keys that
// signed the directory response, so a listed key must be one this test can sign
// with. For every key a corpus directory lists, the test mints a fresh key over
// the same window, and every thumbprint in the corpus equal to the listed key's
// RFC 7638 thumbprint — in a revoked list, a prime thumbprint, or a case — is
// replaced by the fresh key's. Every other thumbprint is used as written. One
// corpus key can stand for only one fresh key, so the corpus must list each key
// once; mintListedKeys fails when it does not.
type thumbprintMap map[string]string

func (m thumbprintMap) of(thumbprint string) string {
	if fresh, ok := m[thumbprint]; ok {
		return fresh
	}
	return thumbprint
}

// mintListedKeys mints the fresh keys for every listed key and records the
// substitution. It fails on a key the corpus lists twice, in one directory or in
// two: the second listing would re-point the key's thumbprint at its own fresh
// key, so a case about the first listing could ask about a key that directory
// does not list, and still pass. A directory whose prime resolves can only do so
// through a key it lists, so its prime thumbprint must be among those
// substituted: that is the check that the substitution is exercised at all.
func mintListedKeys(t *testing.T, corpus revocationCorpus) ([]*servedDirectory, thumbprintMap) {
	t.Helper()
	remap := thumbprintMap{}
	served := make([]*servedDirectory, 0, len(corpus.Directories))
	for _, spec := range corpus.Directories {
		d := &servedDirectory{spec: spec}
		for _, listed := range spec.DirectoryKeys {
			corpusKey := corpusThumbprint(t, listed.X)
			if _, listedBefore := remap[corpusKey]; listedBefore {
				t.Fatalf("directory %s lists key %s, which the corpus lists already: "+
					"one corpus key cannot stand for two fresh keys", spec.Directory, corpusKey)
			}
			key, priv := newListedKey(t, corpusWindow(t, listed))
			remap[corpusKey] = key.Ref.Thumbprint
			d.keys = append(d.keys, key)
			d.privs = append(d.privs, priv)
		}
		if _, substituted := remap[spec.PrimeThumbprint]; spec.PrimeResolves && !substituted {
			t.Fatalf("directory %s: its prime resolves, yet it lists no key with thumbprint %s",
				spec.Directory, spec.PrimeThumbprint)
		}
		served = append(served, d)
	}
	return served, remap
}

func corpusWindow(t *testing.T, k revocationKey) keystore.Window {
	t.Helper()
	notBefore, err := time.Parse(time.RFC3339, k.NotBefore)
	if err != nil {
		t.Fatalf("not_before %q: %v", k.NotBefore, err)
	}
	notAfter, err := time.Parse(time.RFC3339, k.NotAfter)
	if err != nil {
		t.Fatalf("not_after %q: %v", k.NotAfter, err)
	}
	return keystore.Window{NotBefore: notBefore, NotAfter: notAfter}
}

func corpusThumbprint(t *testing.T, x string) string {
	t.Helper()
	pub, err := forawellknown.DecodeEd25519X(x)
	if err != nil {
		t.Fatalf("corpus x %q: %v", x, err)
	}
	thumbprint, err := helpers.Thumbprint(pub)
	if err != nil {
		t.Fatalf("corpus thumbprint: %v", err)
	}
	return thumbprint
}

// serve starts d's origin and serves its directory and its revocation list, both
// built by the producer. A directory that lists keys comes from directory.BuildWBA,
// is signed by each key it lists, and advertises the revocation URL
// forawellknown.RevocationURL builds from the origin's host, the function the
// publisher builds each agent's URL with. A directory that lists none is built by
// the fixture instead, with the fixture's own revocation URL: BuildWBA refuses an
// empty key set, because the service serves no directory for an agent with no key,
// while the corpus serves one to show that its revocation list still loads. Every
// revocation list comes from directory.BuildRevocation.
func (d *servedDirectory) serve(t *testing.T, asOf time.Time, remap thumbprintMap) {
	t.Helper()
	d.origin = rwtestutil.NewOrigin(nil)
	t.Cleanup(d.origin.Close)
	if len(d.keys) > 0 {
		revocationURL, err := forawellknown.RevocationURL(d.origin.Host())
		if err != nil {
			t.Fatalf("directory %s: RevocationURL: %v", d.spec.Directory, err)
		}
		raw, err := directory.BuildWBA(d.keys, revocationURL)
		if err != nil {
			t.Fatalf("directory %s: BuildWBA: %v", d.spec.Directory, err)
		}
		d.origin.SetWBA(raw)
		d.origin.SetWBASigners(d.privs...)
	} else {
		f := rwtestutil.WBAFile()
		f.RevocationUrl = rwtestutil.Ptr(d.origin.RevocationURL())
		d.origin.SetWBA(rwtestutil.MarshalWBA(f))
	}
	revoked := make([]string, 0, len(d.spec.Revoked))
	for _, tp := range d.spec.Revoked {
		revoked = append(revoked, remap.of(tp))
	}
	list, err := directory.BuildRevocation(asOf, revoked)
	if err != nil {
		t.Fatalf("directory %s: BuildRevocation: %v", d.spec.Directory, err)
	}
	d.origin.SetRevocation(list)
}

// TestServedRevocationListsAnswerTheSDKMembershipCorpus serves the corpus
// directories from the producer's builders and asks the SDK every question the
// corpus asks. The legs it traverses: forawellknown.RevocationURL,
// directory.BuildWBA and directory.BuildRevocation → a fixture origin over TLS →
// the SDK's directory fetch, which keeps only the keys that signed the response,
// and its revocation fetch, which follows the advertised URL only when it is
// anchored to the directory's host → the SDK's membership verdict,
// WBAKeyResolver.Revoked. It exercises the builders and the URL derivation the
// publisher serves from, not the publisher service or its HTTP route: which host
// the publisher derives the URL for, and which thumbprints it puts on an agent's
// list, are not on this path.
func TestServedRevocationListsAnswerTheSDKMembershipCorpus(t *testing.T) {
	t.Parallel()
	corpus := loadRevocationCorpus(t, revocationCorpusPath)
	asOf, err := time.Parse(time.RFC3339, corpus.AsOf)
	if err != nil {
		t.Fatalf("as_of %q: %v", corpus.AsOf, err)
	}
	served, remap := mintListedKeys(t, corpus)
	byName := map[string]*servedDirectory{}
	for _, d := range served {
		d.serve(t, asOf, remap)
		byName[d.spec.Directory] = d
	}
	// One resolver reads every origin through one client, which works because every
	// httptest TLS server presents the same certificate. That standard-library
	// detail is checked once, in internal/testutil/httptesttls, which the client
	// is built from.
	//
	// The corpus-dated clock keeps the listed windows open and the fixture's
	// response signatures valid. Resolve loads a directory and its revocation list
	// synchronously, so no poller is started.
	r := resolvers.NewWBAKeyResolver(resolvers.WBAKeyResolverOptions{
		HTTP: served[0].origin.HTTPClient(),
		Now:  func() time.Time { return asOf },
	})
	for _, d := range served {
		primeDirectory(t, r, d, remap)
	}
	for _, c := range corpus.Cases {
		t.Run(c.Label, func(t *testing.T) {
			t.Parallel()
			ref := directoryRef(t, byName, c)
			if got := r.Revoked(remap.of(c.Thumbprint), ref); got != c.ExpectedRevoked {
				t.Errorf("Revoked(%s, %q) = %v, want %v", c.Thumbprint, ref, got, c.ExpectedRevoked)
			}
		})
	}
}

// primeDirectory resolves d's prime thumbprint against d, in corpus file order,
// which is what loads d's revocation list into the resolver.
func primeDirectory(t *testing.T, r *resolvers.WBAKeyResolver, d *servedDirectory, remap thumbprintMap) {
	t.Helper()
	keyID := remap.of(d.spec.PrimeThumbprint)
	pub, err := r.Resolve(helpers.WithSignatureAgent(t.Context(), d.origin.DirectoryOrigin()), keyID)
	if !d.spec.PrimeResolves {
		if !errors.Is(err, resolvers.ErrUnknownKey) {
			t.Fatalf("prime %s: err = %v, want ErrUnknownKey", d.spec.Directory, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("prime %s: %v", d.spec.Directory, err)
	}
	for _, k := range d.keys {
		if k.Ref.Thumbprint == keyID {
			if !pub.Equal(k.Public) {
				t.Fatalf("prime %s resolved a key other than the one it lists", d.spec.Directory)
			}
			return
		}
	}
	t.Fatalf("prime %s: no listed key has thumbprint %s", d.spec.Directory, keyID)
}

// directoryRef spells the directory a case asks about the way the case says: an
// https origin, a bare host:port, or nothing.
func directoryRef(t *testing.T, byName map[string]*servedDirectory, c revocationCase) string {
	t.Helper()
	if c.Directory == "" {
		return ""
	}
	d, ok := byName[c.Directory]
	if !ok {
		t.Fatalf("case %q names directory %q, which the corpus does not serve", c.Label, c.Directory)
	}
	switch c.Form {
	case "origin":
		return d.origin.DirectoryOrigin()
	case "bare":
		return d.origin.Host()
	default:
		t.Fatalf("case %q: unknown form %q", c.Label, c.Form)
		return ""
	}
}
