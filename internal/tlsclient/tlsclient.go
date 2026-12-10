// Package tlsclient writes TLS client settings: TLS 1.2 or later, verified
// against the roots the caller names. It imports nothing of this repository's,
// so tlstrust, for production, and httptesttls, for tests, both build on it
// without an import cycle. A depguard rule refuses an import of it anywhere
// else.
package tlsclient

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
)

// Config speaks TLS 1.2 or later and verifies a server's certificate against
// roots, or against the system roots when roots is nil.
func Config(roots *x509.CertPool) *tls.Config {
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}

// Transport is a clone of http.DefaultTransport whose TLS settings are
// Config(roots).
func Transport(roots *x509.CertPool) *http.Transport {
	transport := &http.Transport{}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	transport.TLSClientConfig = Config(roots)
	return transport
}
