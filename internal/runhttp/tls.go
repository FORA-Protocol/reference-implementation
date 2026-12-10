package runhttp

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
)

// EnvTLSCertificate reads the certificate and private key a listener serves
// TLS with, from the files the settings certName and keyName name. Both are
// required, and the pair must load. A refusal names the settings and never
// repeats a file's content.
func EnvTLSCertificate(certName, keyName string) (tls.Certificate, error) {
	certFile, keyFile := EnvTrimmed(certName), EnvTrimmed(keyName)
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, fmt.Errorf("%s and %s are required: the listener serves TLS only", certName, keyName)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%s and %s do not name a certificate and its private key: %w",
			certName, keyName, err)
	}
	return cert, nil
}

// ListenTLS binds addr and accepts TLS 1.2 or later on it, presenting cert. The
// listener is ServerSpec.Listener for a server that serves TLS only.
func ListenTLS(ctx context.Context, addr string, cert tls.Certificate) (net.Listener, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}), nil
}
