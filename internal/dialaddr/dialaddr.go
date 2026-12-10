// Package dialaddr reaches a service at a fixed address whatever host a request
// names. Only test code imports it: TestProductionCompilesNoTestOnlyPackage in
// internal/guards fails when a production binary compiles it.
package dialaddr

import (
	"context"
	"errors"
	"net"
	"net/http"
)

// Transport is a transport like the default one, except that it opens every
// connection to address, whatever host the request names. The request's URL and
// Host header are not changed, so a server that selects by Host still sees the
// host the request names, for a test whose server answers on one address for
// several hostnames. No proxy is used, whatever the environment names, so every
// connection does go to address.
func Transport(address string) (*http.Transport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("dialaddr: the default HTTP transport is not an *http.Transport")
	}
	tr := base.Clone()
	tr.Proxy = nil
	dial := tr.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, address)
	}
	return tr, nil
}
