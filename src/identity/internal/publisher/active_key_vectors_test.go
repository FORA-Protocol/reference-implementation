package publisher_test

import (
	"errors"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/directory"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore/keystoretest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/publisher"
)

// activeKeyCorpus is the repository-root copy of the SDK's active-key corpus,
// relative to this package directory.
const activeKeyCorpus = "../../../../testdata/active-ed25519-key-vectors.json"

// TestPublishedDirectoryLeadsTheSDKToTheCorpusKey replays the SDK's active-key
// corpus against the directory this service publishes. For each vector the
// custody stub holds the vector's keys in document order, the publisher builds
// the agent's directory from them at the corpus instant, and the SDK's own
// selector reads that directory at the same instant. It must select the key the
// corpus names, with the corpus's not_after, and it must read every key the
// directory lists as active on its own: presence in a directory is the validity
// statement a verifier reads, so the publisher lists no key the SDK would pass
// over. When the corpus selects no key, the publisher must serve no directory at
// all.
//
// The legs this traverses: stub custody → publisher.Service.Directory (its window
// filter, then directory.BuildWBA) → forawellknown.ParseWBA →
// resolvers.ActiveEd25519KeyWithExpiry. It is a round trip through the service
// surface, not through HTTP: the route that serves these bytes is covered by the
// identity server's end-to-end tests.
func TestPublishedDirectoryLeadsTheSDKToTheCorpusKey(t *testing.T) {
	t.Parallel()
	corpus := keystoretest.LoadActiveKeyCorpus(t, activeKeyCorpus)
	now := corpus.NowInstant(t)
	for _, v := range corpus.Vectors {
		t.Run(v.Label, func(t *testing.T) {
			t.Parallel()
			if reason, skip := v.ProducerSkipReason(); skip {
				t.Skip(reason)
			}
			keys, want := v.ProducerKeys(t)
			svc := newSvc(t, publisher.Config{
				Keys:  &stubKeys{keys: keys},
				Cards: &stubCards{err: directory.ErrCardNotFound},
				Clock: clock.NewDeterministic(now),
			})
			body, err := svc.Directory(t.Context(), validSub)
			if want < 0 {
				if !errors.Is(err, publisher.ErrAbsent) {
					t.Fatalf("Directory err = %v, want ErrAbsent: the SDK selects no key of this vector", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Directory: %v", err)
			}
			f, err := forawellknown.ParseWBA(body)
			if err != nil {
				t.Fatalf("ParseWBA: %v", err)
			}
			pub, notAfter, err := resolvers.ActiveEd25519KeyWithExpiry(f, now)
			if err != nil {
				t.Fatalf("the SDK selects no key from the published directory: %v", err)
			}
			if !pub.Equal(v.ExpectedPublic(t)) {
				t.Errorf("the SDK selects %s from the published directory, want the corpus key %s",
					forawellknown.EncodeEd25519X(pub), v.ExpectedPub)
			}
			if got := notAfter.UTC().Format(time.RFC3339); got != v.ExpectedNotAfter {
				t.Errorf("not_after = %s, want %s", got, v.ExpectedNotAfter)
			}
			for _, k := range f.GetKeys() {
				alone := &forawellknown.WBAFile{Keys: []*forawellknown.Key{k}}
				if _, err := resolvers.ActiveEd25519Key(alone, now); err != nil {
					t.Errorf("the directory lists %s, which the SDK reads as inactive: %v", k.GetX(), err)
				}
			}
		})
	}
}
