package testutil

import (
	"net/http"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/httptesttls"
)

// LoopbackTransport returns a plain transport that dials any address, loopback
// included, over plain http or over https to an httptest TLS server: it trusts
// the certificate every httptest TLS server presents, and only that one, in
// place of the system roots. A test hands it to a production constructor's own
// transport argument, so an httptest peer is reachable without the SDK's SSRF
// guard, which refuses a loopback address and, by default, plain http.
//
// It is built per test and its idle connections are closed when the test ends.
// Nothing about it is ambient: the code under test dials through it only where
// the test passed it in, and every client the test did not touch keeps the
// guard.
func LoopbackTransport(tb testing.TB) *http.Transport {
	tb.Helper()
	tr := httptesttls.Transport()
	tb.Cleanup(tr.CloseIdleConnections)
	return tr
}

// LoopbackClient returns a copy of c whose transport is LoopbackTransport.
// Everything else c carries is kept: its timeout, its redirect policy and its
// cookie jar. A test therefore drives the production client's own policy, and
// only the address and scheme guards differ.
//
// The redirect policy is c's own, so a client built by the SDK's guarded factory
// still refuses a redirect to plain http. A test that follows such a redirect
// passes a client of its own instead.
func LoopbackClient(tb testing.TB, c *http.Client) *http.Client {
	tb.Helper()
	out := *c
	out.Transport = LoopbackTransport(tb)
	return &out
}
