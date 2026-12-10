package app

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// StatusPath is the status listener's one route.
const StatusPath = "/tenants"

// tenantStatus is one known console hostname as the status route reports it.
// It carries the login client's id and never its secret.
type tenantStatus struct {
	ConsoleHostname  string `json:"console_hostname"`
	ConsoleOrigin    string `json:"console_origin"`
	Source           string `json:"source"`
	File             string `json:"file"`
	Digest           string `json:"digest"`
	ClientID         string `json:"client_id"`
	ExchangeHostname string `json:"exchange_hostname"`
	Status           string `json:"status"`
	// LookedUpAt is RFC 3339, empty when the lookup never succeeded.
	LookedUpAt string   `json:"looked_up_at"`
	LastError  string   `json:"last_error"`
	Conflict   []string `json:"conflict"`
}

// StatusHandler is the status listener's handler: GET /tenants answers one
// entry per known console hostname, sorted by hostname. It is served on its
// own listener, never on the public one, because it names every tenant's
// hostname and login client. Like the public listener, it takes the caller's
// request id or mints one, echoes it, and logs under it.
func StatusHandler(logger *slog.Logger, tenants *tenant.Map) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+StatusPath, func(w http.ResponseWriter, r *http.Request) {
		known := tenants.Tenants()
		out := make([]tenantStatus, 0, len(known))
		for _, t := range known {
			s := tenantStatus{
				ConsoleHostname: t.ConsoleHostname, ConsoleOrigin: t.ConsoleOrigin, Source: string(t.Source),
				File: t.FileName, Digest: t.FileDigest, ClientID: t.ClientID,
				ExchangeHostname: t.ExchangeDomain, Status: t.Status, LastError: t.LastError,
				Conflict: t.Conflict,
			}
			if !t.LookedUpAt.IsZero() {
				s.LookedUpAt = t.LookedUpAt.UTC().Format(time.RFC3339)
			}
			if s.Conflict == nil {
				s.Conflict = []string{}
			}
			out = append(out, s)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			reqctx.FromContext(r.Context()).ErrorContext(r.Context(), "console.status_encode_failed", "err", err)
		}
	})
	return reqctx.RequestIDMiddleware(logger, mux)
}
