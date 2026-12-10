package transport

import (
	"net/http"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// ConsoleTenantLookupPath is the console's seat lookup as the mux mounts it.
// TenantSelectionMiddleware lets it through without a seat, and
// ConsoleSignatureMiddleware still requires the console's signature on it,
// because it sits under ConsolePathPrefix like every other console route.
const ConsoleTenantLookupPath = "POST " + consoleapi.PathTenantLookup

// ConsoleTenantHandler serves the console's seat lookup: decode, call the
// service, encode.
type ConsoleTenantHandler struct {
	svc *service.ConsoleTenantLookup
}

// NewConsoleTenantHandler constructs the handler over the lookup service.
func NewConsoleTenantHandler(svc *service.ConsoleTenantLookup) *ConsoleTenantHandler {
	return &ConsoleTenantHandler{svc: svc}
}

// RegisterRoutes mounts the seat lookup.
func (h *ConsoleTenantHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc(ConsoleTenantLookupPath, h.lookup)
}

func (h *ConsoleTenantHandler) lookup(w http.ResponseWriter, r *http.Request) {
	var req consoleapi.TenantLookupRequest
	if err := decodeConsoleRequest(r, &req); err != nil {
		writeConsoleError(w, r, err)
		return
	}
	t, err := h.svc.Lookup(r.Context(), req.ConsoleHostname)
	if err != nil {
		writeConsoleError(w, r, err)
		return
	}
	writeConsoleJSON(w, consoleapi.Tenant{
		ExchangeHostname: t.ExchangeHostname,
		KeyDirectoryURL:  t.KeyDirectoryURL,
		Status:           string(t.Status),
	})
}
