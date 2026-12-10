// Package httptesttls is the trust a test client needs to reach an httptest TLS
// server. Every httptest TLS server presents the same certificate, valid for
// 127.0.0.1, ::1 and example.com, so one pool holding it lets a client reach any
// of them. The package imports nothing of this repository's but
// internal/tlsclient and internal/testutil/testfile, neither of which imports
// anything of it, so any test helper can build on it without an import cycle.
package httptesttls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/tlsclient"
)

// served is the certificate every httptest TLS server presents, with its key
// and parsed. It is read once per process, from one throwaway server, so a test
// that builds a client per request does not start and stop a server each time.
var served = sync.OnceValues(func() (tls.Certificate, *x509.Certificate) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.StartTLS()
	defer srv.Close()
	return srv.TLS.Certificates[0], srv.Certificate()
})

// certificate is the certificate every httptest TLS server presents.
func certificate() *x509.Certificate {
	_, cert := served()
	return cert
}

// ServerCertificate is the certificate every httptest TLS server presents,
// with its key, for a test server that is not an httptest.Server, such as a
// mail relay that upgrades with STARTTLS.
func ServerCertificate() tls.Certificate {
	cert, _ := served()
	return cert
}

// Roots is a pool holding the certificate every httptest TLS server presents.
func Roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(certificate())
	return pool
}

// PEM is the certificate Roots holds, PEM-encoded, for a component that takes
// its trust root as a PEM bundle rather than as a pool.
func PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate().Raw})
}

// CAFile writes PEM to a file that tb removes at the end of the test, and
// returns its path: the file a CA-file setting names to trust any httptest TLS
// server, and the certificate file of a server that presents the httptest
// certificate.
func CAFile(tb testing.TB) string {
	tb.Helper()
	return testfile.Write(tb, "ca.pem", PEM())
}

// Client is a client that trusts Roots in place of the platform's roots.
// timeout bounds one request; zero means no bound.
//
// Keep-alives are off. httptest.Server.Close calls
// http.DefaultTransport.CloseIdleConnections, and a test that shared pooled
// connections with a parallel peer could have one closed under it. A transport
// with no idle pool has nothing for a peer's Close to disturb.
func Client(timeout time.Duration) *http.Client {
	tr := Transport()
	tr.DisableKeepAlives = true
	return &http.Client{Timeout: timeout, Transport: tr}
}

// Transport is a clone of http.DefaultTransport that trusts Roots, and only
// Roots, in place of the platform's roots. Its TLS settings come from tlsclient,
// as those of tlstrust's transports do, so they are written once.
func Transport() *http.Transport {
	return tlsclient.Transport(Roots())
}

// TrustProcess makes every client in this test process trust Roots in place of
// the platform's roots. It is for a test that drives a client the service
// builds itself, from the SDK's guarded factory with the default roots, against
// an httptest TLS server; a test that injects its own client uses Client
// instead.
//
// It must run before anything in the process has verified a TLS certificate,
// at the top of TestMain, and it takes effect only in a test binary whose
// package declares
//
//	//go:debug x509usefallbackroots=1
//
// in one of its _test.go files: without that setting Go keeps preferring the
// platform's roots. Production code is untouched: the setting and the roots
// exist only in the test binary.
func TrustProcess() {
	x509.SetFallbackRoots(Roots())
}
