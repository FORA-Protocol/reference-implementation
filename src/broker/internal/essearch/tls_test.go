package essearch_test

import (
	"context"
	"crypto/x509"
	"errors"
	"slices"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/essearch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/essearch/essearchtest"
)

// A configured CA file decides which server the connection trusts, and without
// one the system roots decide. The stand-in serves a certificate no system
// trusts, so each case shows which roots were used.
func TestTLS_OnlyTheConfiguredCAIsTrusted(t *testing.T) {
	t.Parallel()
	es := essearchtest.NewServer(t)
	es.Script(essearchtest.Reply{URLs: []string{urlA}})

	trusted := es.Config()
	got, err := newSearcher(t, trusted).Search(context.Background(), "q", none)
	if err != nil || !slices.Equal(got, []string{urlA}) {
		t.Fatalf("with the server's CA: %v, %v", got, err)
	}

	for name, caFile := range map[string]string{
		"the system roots": "", "another CA": testfile.Write(t, "ca.pem", selfSignedPEM(t)),
	} {
		cfg := trusted
		cfg.CAFile = caFile
		_, err := newSearcher(t, cfg).Search(context.Background(), "q", none)
		var unknown x509.UnknownAuthorityError
		if !errors.Is(err, essearch.ErrUnavailable) || !errors.As(err, &unknown) {
			t.Errorf("with %s: err = %v, want an unknown-authority failure", name, err)
		}
	}
}
