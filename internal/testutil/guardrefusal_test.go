package testutil

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"
)

// recordingTB stands in for a test so a matcher's verdict can be read: it
// records a failure instead of failing the test that runs it.
type recordingTB struct {
	testing.TB
	failed bool
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(string, ...any) { r.failed = true }

func (r *recordingTB) Fatalf(string, ...any) {
	r.failed = true
	runtime.Goexit()
}

// passes reports whether match accepts, run against a recordingTB.
func passes(t *testing.T, match func(testing.TB)) bool {
	t.Helper()
	rec := &recordingTB{TB: t}
	var wg sync.WaitGroup
	wg.Go(func() { match(rec) })
	wg.Wait()
	return !rec.failed
}

// TestGuardRefusalMatchers_TellTheThreeRefusalsApart feeds each matcher the
// SDK's own error from each of the three places its guarded client refuses: the
// address guard at dial time, the scheme guard before the dial, and the scheme
// check on a redirect. Each matcher accepts its own guard's refusal and no
// other. If the two message constants are made to agree, or the scheme
// matcher is shortened until a redirect refusal contains it, a case here fails.
//
// Every error comes from a guard that does not read the SDK's environment
// opt-outs: the address guard is resolvers.SSRFGuard itself, and the scheme is
// one the SDK refuses in every posture.
func TestGuardRefusalMatchers_TellTheThreeRefusalsApart(t *testing.T) {
	peer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(peer.Close)
	const scheme = "ftp"
	refusals := map[string]error{
		"address": sendGet(t, &http.Client{Transport: resolvers.SSRFGuard(nil)}, peer.URL),
		"scheme":  sendGet(t, resolvers.NewGuardedClientFromEnv(), scheme+"://example.invalid/"),
		"redirect": func() error {
			next, err := http.NewRequestWithContext(t.Context(), http.MethodGet, scheme+"://example.invalid/", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			return resolvers.NewGuardedClientFromEnv().CheckRedirect(next, []*http.Request{next})
		}(),
	}
	// Each guard's matcher in both forms: on the error, and on its text alone.
	matchers := map[string]func(err error) []func(testing.TB){
		"address": func(err error) []func(testing.TB) {
			return []func(testing.TB){
				func(tb testing.TB) { AssertAddressGuardRefusal(tb, err, peer) },
				func(tb testing.TB) { AssertAddressGuardRefusalText(tb, err.Error(), peer) },
			}
		},
		"scheme": func(err error) []func(testing.TB) {
			return []func(testing.TB){
				func(tb testing.TB) { AssertSchemeGuardRefusal(tb, err, scheme) },
				func(tb testing.TB) { AssertSchemeGuardRefusalText(tb, err.Error(), scheme) },
			}
		},
	}
	for refusal, err := range refusals {
		if err == nil {
			t.Fatalf("the %s guard refused nothing", refusal)
		}
		for matcher, forms := range matchers {
			want := matcher == refusal
			for form, match := range forms(err) {
				if got := passes(t, match); got != want {
					t.Errorf("the %s matcher (form %d) on the %s refusal (%v): accepted %v, want %v",
						matcher, form, refusal, err, got, want)
				}
			}
		}
	}
}

// TestGuardRefusalMatchers_RefuseNoRefusal: no error, and an empty text, are
// not a guard's refusal, so a call that was never refused cannot pass as one.
func TestGuardRefusalMatchers_RefuseNoRefusal(t *testing.T) {
	peer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(peer.Close)
	for name, match := range map[string]func(testing.TB){
		"address, no error":   func(tb testing.TB) { AssertAddressGuardRefusal(tb, nil, peer) },
		"address, empty text": func(tb testing.TB) { AssertAddressGuardRefusalText(tb, "", peer) },
		"scheme, no error":    func(tb testing.TB) { AssertSchemeGuardRefusal(tb, nil, "http") },
		"scheme, empty text":  func(tb testing.TB) { AssertSchemeGuardRefusalText(tb, "", "http") },
	} {
		if passes(t, match) {
			t.Errorf("%s: accepted as a guard refusal", name)
		}
	}
}
