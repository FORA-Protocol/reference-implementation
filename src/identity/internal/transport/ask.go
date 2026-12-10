package transport

import (
	"context"
	"log/slog"
	"net/http"
)

// AskPath is the route a TLS front asks before it orders a certificate on demand
// for a name in the agent zone, as GET AskPath?domain=<name>. Caddy's on_demand_tls
// ask calls it this way, and orders a certificate only on a 2xx answer.
const AskPath = "/tls/ask"

// AgentRegistry answers whether a subdomain names a registered agent.
// *publisher.Service satisfies it.
type AgentRegistry interface {
	Registered(ctx context.Context, subdomain string) (bool, error)
}

// NewAskServer returns the certificate ask for the zone base, behind the
// request-id middleware. It mounts GET AskPath and nothing else; the identity
// service serves it on a listener of its own, apart from NewServer's routes.
func NewAskServer(logger *slog.Logger, base string, reg AgentRegistry) http.Handler {
	zone := normalizeZone(base)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+AskPath, func(w http.ResponseWriter, r *http.Request) {
		serveAsk(w, r, zone, reg)
	})
	return RequestIDMiddleware(logger, mux)
}

// serveAsk answers 200 when domain is a single-label name in the zone that a
// registered agent holds, 404 for any other name, a missing one included, and
// writeFault's 503 or 500 when the registration cannot be read.
func serveAsk(w http.ResponseWriter, r *http.Request, zone string, reg AgentRegistry) {
	subdomain, ok := askedName(r, zone)
	if !ok {
		http.NotFound(w, r)
		return
	}
	registered, err := reg.Registered(r.Context(), subdomain)
	switch {
	case err == nil && registered:
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	case err == nil:
		http.NotFound(w, r)
	default:
		writeFault(w, r, "identity.ask", subdomain, err)
	}
}

// askedName returns the name the front asks about, exactly as it was sent. It
// refuses unless the request carries exactly one domain value, and unless that
// value is already in the form a front sends: a single label in the zone, in
// lower case, with no port. parseHost is a Host-header parser: it strips a port
// and folds case, Unicode case included, so the Kelvin sign folds to "k". A
// value it changed in any way is refused, never read as the agent it folds to.
func askedName(r *http.Request, base string) (string, bool) {
	values := r.URL.Query()["domain"]
	if len(values) != 1 {
		return "", false
	}
	name, ok := parseHost(values[0], base)
	if !ok || name != values[0] {
		return "", false
	}
	return name, true
}
