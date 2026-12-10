// Package tenantmap holds the seats one Exchange process serves, and the seat a
// request selected.
//
// One process serves several seats (ADR-026). Each fora.tenants row is one seat,
// and every public request selects exactly one of them by the Host it arrives
// on. The map is loaded at start, and the Exchange does not start without it. It
// is reread every RefreshInterval; a failed reread keeps the last map. A map
// whose last successful read is older than MaxAge still serves old business, but
// refuses new business, because a seat may have been suspended since.
//
// A seat whose row, key or settings cannot be used is kept in the map in the
// unusable state: it answers unavailable on its hostnames, and nothing from
// another seat or from the environment is used in its place. Other seats keep
// working.
package tenantmap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/sitedomain"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// RefreshInterval is how often the map is reread.
const RefreshInterval = 30 * time.Second

// MaxAge is how old the last successful read may be before new business is
// refused.
const MaxAge = 60 * time.Second

// Lister reads every seat of the deployment.
type Lister interface {
	ListAll(ctx context.Context) ([]repo.Tenant, error)
}

// Check reports why one seat cannot be served, or nil when it can. Checks run
// for every seat on every read; a seat whose check fails is unusable until a
// later read passes.
type Check func(ctx context.Context, t repo.Tenant) error

// Entry is one seat as the last read found it. Unusable is non-nil when a check
// failed for it.
type Entry struct {
	Tenant   repo.Tenant
	Unusable error
}

// Map is the seat map. It is safe for concurrent use.
type Map struct {
	list   Lister
	checks []Check
	clock  clock.Clock
	logger *slog.Logger

	mu       sync.RWMutex
	byHost   map[string]Entry
	byID     map[string]Entry
	loadedAt time.Time
}

// New returns an empty map. Call Load before serving.
func New(list Lister, clk clock.Clock, logger *slog.Logger, checks ...Check) *Map {
	return &Map{list: list, checks: checks, clock: clk, logger: logger}
}

// Load reads every seat and replaces the map. On error the previous map stays.
func (m *Map) Load(ctx context.Context) error {
	tenants, err := m.list.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("tenantmap: read seats: %w", err)
	}
	byHost := make(map[string]Entry, len(tenants))
	byID := make(map[string]Entry, len(tenants))
	for _, t := range tenants {
		e := Entry{Tenant: t}
		for _, check := range m.checks {
			if cerr := check(ctx, t); cerr != nil {
				e.Unusable = cerr
				m.logger.WarnContext(ctx, "seat is unusable", "tenant_id", t.ID, "error", cerr)
				break
			}
		}
		host := sitedomain.HostKey(t.Domain)
		if other, taken := byHost[host]; taken {
			// Hostnames compare without case and without port, so two seats on
			// one name would leave which seat answers to the order of the read.
			// The database refuses two seats whose domains differ only in case;
			// two that differ only in port are refused here, and a map that
			// holds either pair is not served.
			return fmt.Errorf("tenantmap: seats %q and %q share the hostname %q", other.Tenant.ID, t.ID, host)
		}
		byHost[host] = e
		byID[t.ID] = e
	}
	m.mu.Lock()
	m.byHost, m.byID, m.loadedAt = byHost, byID, m.clock.Now()
	m.mu.Unlock()
	return nil
}

// Run rereads the map every RefreshInterval until ctx ends. A failed reread is
// logged and the last map keeps serving.
func (m *Map) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.clock.After(RefreshInterval):
			if err := m.Load(ctx); err != nil && ctx.Err() == nil {
				m.logger.ErrorContext(ctx, "seat map reread failed; keeping the last map", "error", err)
			}
		}
	}
}

// ByHost returns the seat that answers on host, compared without case and
// without port.
func (m *Map) ByHost(host string) (Entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.byHost[sitedomain.HostKey(host)]
	return e, ok
}

// ByID returns the seat with tenant id id.
func (m *Map) ByID(id string) (Entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.byID[id]
	return e, ok
}

// Stale reports whether the last successful read is older than MaxAge.
func (m *Map) Stale() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.clock.Now().Sub(m.loadedAt) > MaxAge
}

// Selected is the seat a request selected, as the request context carries it.
type Selected struct {
	Tenant repo.Tenant
	// stale is the map's age verdict when the request arrived.
	stale bool
}

type selectedKey struct{}

// WithSelected returns ctx carrying the seat e, selected from m.
func WithSelected(ctx context.Context, m *Map, e Entry) context.Context {
	return context.WithValue(ctx, selectedKey{}, Selected{Tenant: e.Tenant, stale: m.Stale()})
}

// WithTenant returns ctx carrying t as the selected seat, read from a fresh
// map. It is for callers that select the seat themselves rather than from Host:
// a background job that acts for one seat, and the tests of a service.
func WithTenant(ctx context.Context, t repo.Tenant) context.Context {
	return context.WithValue(ctx, selectedKey{}, Selected{Tenant: t})
}

// ErrNoTenant is returned when a request reached seat-scoped code without a
// selected seat. It is a wiring fault: every public route selects one.
var ErrNoTenant = errors.New("tenantmap: no seat selected for this request")

// FromContext returns the seat the request selected.
func FromContext(ctx context.Context) (Selected, error) {
	s, ok := ctx.Value(selectedKey{}).(Selected)
	if !ok {
		return Selected{}, ErrNoTenant
	}
	return s, nil
}
