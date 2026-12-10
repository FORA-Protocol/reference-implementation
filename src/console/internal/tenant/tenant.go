// Package tenant decides which tenant a console request serves, from the Host
// the request arrived on.
//
// The console serves several tenants from one process. Each tenant has its own
// console hostname. The hostnames the console knows are the host of its own
// public origin (the current tenant) and the host of every credentials file in
// its credentials directory. The console asks the Exchange's tenant lookup
// which tenant each known hostname belongs to, and asks again on every refresh.
// A request on a hostname the console does not know is answered 404, so a
// request can never make the console call the Exchange about a hostname of its
// choosing.
package tenant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/sitedomain"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
)

// DefaultInterval is how often the map is refreshed when no interval is
// configured.
const DefaultInterval = 30 * time.Second

// ErrNotFound is the lookup's answer for a console hostname no tenant has. The
// map turns it into "no tenant here", which the middleware answers with 404.
var ErrNotFound = errors.New("tenant: no tenant has this console hostname")

// Upstream is the login provider client of one console hostname: it signs a
// person in, and ends their session there when they sign out.
type Upstream interface {
	oidcup.Authenticator
	oidcup.Logouter
	// Issuer is the provider's issuer. It is the only one a session may carry:
	// a deployment that moves its publishers to another provider ends every
	// session sealed under the old one.
	Issuer() string
}

// Source says where a hostname's login client comes from.
type Source string

// The two sources of a login client.
const (
	// SourceConfiguration is the current tenant: its client is the one the
	// CONSOLE_OIDC_* settings name.
	SourceConfiguration Source = "configuration"
	// SourceFile is a tenant whose client comes from a credentials file.
	SourceFile Source = "file"
)

// Tenant is one console hostname as the map last saw it.
type Tenant struct {
	// ConsoleHostname is the hostname, lower case, without a port.
	ConsoleHostname string
	// ConsoleOrigin is the console's address on this hostname: scheme, host
	// and an optional port.
	ConsoleOrigin string
	// ExchangeURL is the address the console calls this tenant's Exchange at.
	ExchangeURL string
	// ExchangeDomain is the Exchange hostname exactly as the lookup returned it.
	ExchangeDomain string
	// KeyDirectoryURL is the Exchange's key directory as the lookup returned
	// it, unchanged.
	KeyDirectoryURL string
	// Status is the tenant's state as the lookup returned it: pending, active
	// or suspended.
	Status string
	Source Source
	// ClientID is the login client's id, and Upstream is the client itself.
	// Upstream is nil until a client is loaded.
	ClientID string
	Upstream Upstream
	// FileName and FileDigest name the credentials file the client was loaded
	// from, for a file-sourced tenant. The digest is "sha256:" and hex.
	FileName   string
	FileDigest string
	// LookedUpAt is when the lookup last succeeded. Zero means it never has.
	LookedUpAt time.Time
	// LastError is why the last refresh of this hostname failed, empty when it
	// succeeded.
	LastError string
	// Conflict names the credentials files that name this hostname when more
	// than one source names it. While it is set, nothing new is loaded.
	Conflict []string
}

// ready reports whether the tenant can serve a request: its lookup has
// succeeded at least once and its login client is loaded.
func (t Tenant) ready() bool { return !t.LookedUpAt.IsZero() && t.Upstream != nil }

// Lookup asks the Exchange which tenant a console hostname belongs to. It
// returns an error wrapping ErrNotFound when no tenant has the hostname.
type Lookup func(ctx context.Context, consoleHostname string) (consoleapi.Tenant, error)

// NewUpstream builds the login client for one file-sourced hostname. It runs
// the provider's discovery under ctx.
type NewUpstream func(ctx context.Context, clientID, clientSecret, redirectURL string) (Upstream, error)

// Config is what the map is built from.
type Config struct {
	// PublicOrigin is CONSOLE_PUBLIC_ORIGIN: the current tenant's origin.
	PublicOrigin string
	// Upstream and ClientID are the current tenant's configured login client.
	Upstream Upstream
	ClientID string
	// ExchangeURL is CONSOLE_EXCHANGE_URL. Its scheme, and its port, are used
	// for every tenant's Exchange address.
	ExchangeURL string
	// CredentialsDir is the directory of credentials files. Empty means the
	// current tenant only.
	CredentialsDir string
	// Interval is how often Run refreshes. Each hostname's refresh runs under
	// a deadline of half of it. Zero is DefaultInterval.
	Interval    time.Duration
	Lookup      Lookup
	NewUpstream NewUpstream
	Logger      *slog.Logger
	// Clk dates each successful lookup. Nil is the system clock.
	Clk clock.Clock
}

// entry is one known hostname. notFound is set when the last lookup answered
// that no tenant has the hostname.
type entry struct {
	tenant   Tenant
	notFound bool
}

// Map holds every known console hostname. Request handlers only read it, under
// a read lock; Refresh writes it.
type Map struct {
	cfg           Config
	exchange      *url.URL
	currentHost   string
	currentOrigin string

	mu      sync.RWMutex
	entries map[string]*entry
}

// New builds the map with the current tenant known and not looked up yet. It
// does not call the Exchange; Refresh does.
func New(cfg Config) (*Map, error) {
	switch {
	case cfg.Upstream == nil:
		return nil, errors.New("tenant: the configured login client is required")
	case cfg.Lookup == nil:
		return nil, errors.New("tenant: a lookup is required")
	case cfg.NewUpstream == nil:
		return nil, errors.New("tenant: a login client constructor is required")
	case cfg.Logger == nil:
		return nil, errors.New("tenant: a logger is required")
	}
	origin, host, err := parseOrigin(cfg.PublicOrigin)
	if err != nil {
		return nil, fmt.Errorf("tenant: the console's public origin: %w", err)
	}
	exchange, err := url.Parse(cfg.ExchangeURL)
	if err != nil || (exchange.Scheme != "http" && exchange.Scheme != "https") || exchange.Host == "" {
		return nil, fmt.Errorf("tenant: the Exchange URL %q is not an http or https URL", cfg.ExchangeURL)
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Clk == nil {
		cfg.Clk = clock.System{}
	}
	m := &Map{
		cfg: cfg, exchange: exchange, currentHost: host, currentOrigin: origin,
		entries: map[string]*entry{},
	}
	m.entries[host] = &entry{tenant: m.configured()}
	return m, nil
}

// configured is the current tenant before any lookup.
func (m *Map) configured() Tenant {
	return Tenant{
		ConsoleHostname: m.currentHost, ConsoleOrigin: m.currentOrigin,
		Source: SourceConfiguration, ClientID: m.cfg.ClientID, Upstream: m.cfg.Upstream,
	}
}

// Current returns the tenant for a request's Host: the hostname without the
// port, compared without case. It reports false for a hostname the console
// does not know, and for one whose last lookup found no tenant.
func (m *Map) Current(host string) (Tenant, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[sitedomain.HostKey(host)]
	if !ok || e.notFound {
		return Tenant{}, false
	}
	return e.tenant, true
}

// Tenants returns every known hostname, sorted by hostname, including those
// whose lookup found no tenant.
func (m *Map) Tenants() []Tenant {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Tenant, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e.tenant)
	}
	slices.SortFunc(out, func(a, b Tenant) int { return strings.Compare(a.ConsoleHostname, b.ConsoleHostname) })
	return out
}

type contextKey struct{}

// FromContext returns the tenant the middleware selected for the request.
func FromContext(ctx context.Context) (Tenant, bool) {
	t, ok := ctx.Value(contextKey{}).(Tenant)
	return t, ok
}

// NewContext returns ctx carrying t, the way the middleware passes the
// selected tenant to a request's handlers.
func NewContext(ctx context.Context, t Tenant) context.Context {
	return context.WithValue(ctx, contextKey{}, t)
}

// Middleware selects the tenant from the request's Host and puts it in the
// request context. A hostname the console does not know, or whose lookup found
// no tenant, is answered 404, and the answer names no other hostname. A known
// hostname whose lookup has never succeeded, or whose login client is not
// loaded, is answered 503.
func (m *Map) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t, ok := m.Current(r.Host)
		if !ok {
			reqctx.FromContext(r.Context()).InfoContext(r.Context(), "console.tenant_unknown_host", "host", r.Host)
			http.Error(w, "No console is served at this address.", http.StatusNotFound)
			return
		}
		if !t.ready() {
			reqctx.FromContext(r.Context()).WarnContext(r.Context(), "console.tenant_not_ready",
				"console_hostname", t.ConsoleHostname, "last_error", t.LastError)
			http.Error(w, "This console is not available yet. Please try again in a minute.",
				http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), t)))
	})
}

// parseOrigin checks that raw is an http or https origin -- a scheme, a host
// and an optional port, nothing else -- and returns it without a trailing
// slash, with its hostname as the map compares it.
func parseOrigin(raw string) (origin, host string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil:
		return "", "", fmt.Errorf("%q is not a URL", raw)
	case u.Scheme != "http" && u.Scheme != "https":
		return "", "", fmt.Errorf("%q is not an http or https origin", raw)
	case u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "":
		return "", "", fmt.Errorf("%q is not an origin: it must be a scheme, a host and an optional port", raw)
	}
	return u.Scheme + "://" + u.Host, sitedomain.HostKey(u.Host), nil
}

// exchangeURL is the address of a tenant's Exchange: the scheme of the
// configured Exchange URL, the lookup's Exchange hostname, and the configured
// port when the hostname carries none and the configured URL carries one.
func exchangeURL(configured *url.URL, exchangeHostname string) string {
	host := exchangeHostname
	if _, _, err := net.SplitHostPort(exchangeHostname); err != nil && configured.Port() != "" {
		host = net.JoinHostPort(exchangeHostname, configured.Port())
	}
	return configured.Scheme + "://" + host
}
