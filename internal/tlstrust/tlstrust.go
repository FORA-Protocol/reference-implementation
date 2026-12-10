// Package tlstrust builds the roots a client trusts on one hop: the CA
// certificates of an operator's CA file, or the system roots. A depguard rule
// refuses an import of it in test code; TestTLSTrustRuleCoversAllTestCode in
// internal/guards fails when a file no production build compiles is outside
// that rule.
package tlstrust

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/tlsclient"
)

// CARoots are the CA certificates a client trusts on one hop, and nothing
// else. CARootsFile is the only way to fill them.
type CARoots struct{ pem []byte }

// CARootsFile reads the CA certificates in the PEM file at path: the only roots
// a client trusts on one internal hop. An empty path, a file that cannot be
// read and a file that holds no certificate are refused. A refusal is the
// reason alone and names no setting, so the caller names the setting that holds
// path, once, in front of it.
func CARootsFile(path string) (CARoots, error) {
	if path == "" {
		return CARoots{}, errors.New("is required")
	}
	pem, err := configuredfile.Read(path)
	if err != nil {
		return CARoots{}, err
	}
	if !x509.NewCertPool().AppendCertsFromPEM(pem) {
		return CARoots{}, errors.New("holds no PEM certificate")
	}
	return CARoots{pem: pem}, nil
}

// TransportTrusting is a clone of http.DefaultTransport that speaks TLS 1.2 or
// later and verifies a server's certificate against roots alone.
func TransportTrusting(roots CARoots) *http.Transport {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(roots.pem)
	return tlsclient.Transport(pool)
}

// ConfigSystemRoots is the TLS client configuration of a connection that is
// not HTTP, such as a mail relay's STARTTLS: TLS 1.2 or later, verifying the
// certificate of serverName against the system roots.
func ConfigSystemRoots(serverName string) *tls.Config {
	c := tlsclient.Config(nil)
	c.ServerName = serverName
	return c
}

// TransportSystemRoots is a clone of http.DefaultTransport that speaks TLS 1.2
// or later and verifies a server's certificate against the system roots, for a
// hop whose operator configured no CA file of its own.
func TransportSystemRoots() *http.Transport {
	return tlsclient.Transport(nil)
}
