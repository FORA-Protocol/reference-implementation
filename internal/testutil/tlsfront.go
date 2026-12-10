//go:build integration

package testutil

import (
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
)

// StartTLSFront starts a TLS-terminating proxy in front of upstream, an http
// base URL, and returns it. It serves httptest's certificate, valid for
// 127.0.0.1, ::1 and example.com, so a client trusts it through httptesttls
// (Roots, or PEM for a component that takes a PEM bundle).
//
// Each request is sent to upstream with its method, path, headers and body.
// The caller closes the server.
func StartTLSFront(upstream *url.URL) *httptest.Server {
	front := httptest.NewUnstartedServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(upstream) },
	})
	front.StartTLS()
	return front
}
