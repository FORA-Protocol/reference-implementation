package wellknown

import (
	"context"
	"net/http"
	"sync"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// TenantManifests serves /.well-known/fora.json as the manifest of the seat
// the request's Host selected. One process serves several seats, and each one
// publishes its own domain, endpoints and terms.
//
// Its Check builds a seat's manifest with the protocol's validation, which is
// the validation the environment's terms pair gets at boot. A seat whose
// manifest fails it is unusable in the seat map, so it answers unavailable on
// its hostnames and no other document is served in its place.
type TenantManifests struct {
	config func(repo.Tenant) Config
	// built holds each document by the fields that differ between seats, so a
	// seat's manifest is validated once and not on every request.
	mu    sync.Mutex
	built map[manifestKey][]byte
}

// manifestKey is every Config field config may set per seat. The other fields
// are the same for every seat of the process.
type manifestKey struct {
	domain, endpoint, healthEndpoint, catalogEndpoint, termsURI, termsDigest string
}

// NewTenantManifests returns the handler. config returns the manifest Config
// of one seat; its key fields are ignored.
func NewTenantManifests(config func(repo.Tenant) Config) *TenantManifests {
	return &TenantManifests{config: config, built: map[manifestKey][]byte{}}
}

// Config returns the manifest Config of seat t.
func (m *TenantManifests) Config(t repo.Tenant) Config {
	return m.config(t)
}

// Document returns seat t's manifest, or the reason it cannot be built.
func (m *TenantManifests) Document(t repo.Tenant) ([]byte, error) {
	cfg := m.config(t)
	key := manifestKey{
		cfg.Domain, cfg.Endpoint, cfg.HealthEndpoint, cfg.CatalogEndpoint, cfg.TermsURI, cfg.TermsDigest,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if raw, ok := m.built[key]; ok {
		return raw, nil
	}
	raw, err := server.Build(manifestConfig(cfg))
	if err != nil {
		return nil, err
	}
	// ponytail: one entry per distinct seat setting, never evicted; a seat's
	// settings change rarely, so the map stays about as small as the seat count.
	m.built[key] = raw
	return raw, nil
}

// Check reports why seat t's manifest cannot be built, or nil. It has the
// shape of a seat-map check.
func (m *TenantManifests) Check(_ context.Context, t repo.Tenant) error {
	_, err := m.Document(t)
	return err
}

// ServeHTTP writes the selected seat's manifest.
func (m *TenantManifests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	selected, err := tenantmap.FromContext(r.Context())
	if err != nil {
		// Every public route selects a seat before it is reached.
		reqctx.FromContext(r.Context()).ErrorContext(r.Context(), "wellknown.manifest_no_seat", "err", err)
		http.Error(w, "document unavailable", http.StatusInternalServerError)
		return
	}
	raw, err := m.Document(selected.Tenant)
	if err != nil {
		// Not reached for a seat the map admitted: the map's check ran this
		// same build. Answered as the map answers an unusable seat.
		reqctx.FromContext(r.Context()).WarnContext(r.Context(), "wellknown.manifest_unavailable",
			"tenant_id", selected.Tenant.ID, "err", err)
		http.Error(w, "this host is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// RegisterRoutes mounts the manifest route on mux.
func (m *TenantManifests) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("GET "+forawellknown.Path, m)
}
