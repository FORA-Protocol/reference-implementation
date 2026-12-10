package transport

import (
	"context"
	"errors"
	"net/http"
	"strings"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// Paths that answer without a seat: the liveness and readiness probes, which
// describe the process and are called by address, not by a seat's hostname;
// and the console's seat lookup, which names the console hostname it asks
// about in its body and is still verified by ConsoleSignatureMiddleware.
var tenantlessPaths = map[string]bool{
	"/healthz": true, "/readyz": true, consoleapi.PathTenantLookup: true,
}

// connectErrors writes a refusal in the caller's own RPC protocol.
var connectErrors = connect.NewErrorWriter()

// TenantSelectionMiddleware selects the seat every public request is served as,
// from the Host the request arrived on, and puts it in the request context.
//
// Only Host counts. X-Forwarded-Host and every other client header are ignored,
// so a request whose Host names seat A is served as seat A whatever those
// headers say; the layer outside this one has already refused an
// absolute-form request line, so Host is the header the client sent. A Host
// that names no seat, an IP address among them, is refused before any handler
// runs: not_found for an RPC, HTTP 404 for a document. A seat in the unusable
// state answers unavailable (HTTP 503) on its hostnames.
func TenantSelectionMiddleware(tenants *tenantmap.Map, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tenantlessPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		entry, ok := tenants.ByHost(r.Host)
		if !ok {
			reqctx.FromContext(r.Context()).InfoContext(r.Context(), "seat.unknown_host", "host", r.Host)
			refuseTenant(w, r, unknownHostKind(r), "this host is not served here")
			return
		}
		if entry.Unusable != nil {
			reqctx.FromContext(r.Context()).WarnContext(r.Context(), "seat.unusable",
				"tenant_id", entry.Tenant.ID, "error", entry.Unusable)
			refuseTenant(w, r, exchange.KindUnavailable, "this host is unavailable")
			return
		}
		next.ServeHTTP(w, r.WithContext(tenantmap.WithSelected(r.Context(), tenants, entry)))
	})
}

// unknownHostKind is how a Host that names no seat is refused: not found for an
// RPC or a document. The console is the one caller the operator configures with
// the hostname to use, so on its routes an unknown host is the deployment's
// fault, and it is answered unavailable for the console to report as its own.
func unknownHostKind(r *http.Request) exchange.Kind {
	if strings.HasPrefix(r.URL.Path, ConsolePathPrefix) {
		return exchange.KindUnavailable
	}
	return exchange.KindNotFound
}

// refuseTenant answers in the shape the caller reads: the console's own error
// body on the console routes, the caller's RPC protocol on an RPC, and a plain
// status otherwise. The text names no seat, so a caller learns nothing about
// which hostnames this deployment serves.
func refuseTenant(w http.ResponseWriter, r *http.Request, kind exchange.Kind, msg string) {
	status := connectHTTPStatus[kind.ConnectCode()]
	switch {
	case strings.HasPrefix(r.URL.Path, ConsolePathPrefix):
		writeConsoleRefusal(w, status, kind, msg)
	case connectErrors.IsSupported(r):
		_ = connectErrors.Write(w, r, connect.NewError(kind.ConnectCode(), errors.New(msg)))
	default:
		http.Error(w, msg, status)
	}
}

// SelectedTenantDomain returns the domain of the seat the request selected: the
// Exchange's own identity for that request, which a recipient field must name.
func SelectedTenantDomain(ctx context.Context) (string, error) {
	s, err := tenantmap.FromContext(ctx)
	if err != nil {
		return "", err
	}
	return s.Tenant.Domain, nil
}
