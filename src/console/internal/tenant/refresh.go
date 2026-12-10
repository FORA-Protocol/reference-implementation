package tenant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// Run refreshes the map at once and then every interval until ctx ends.
func (m *Map) Run(ctx context.Context) {
	ticker := time.NewTicker(m.cfg.Interval)
	defer ticker.Stop()
	// ponytail: the first refresh can reach the Exchange before the listener
	// is bound; the lookup then fails and the next tick, one interval later,
	// resolves it. Wait for the listener here if that window is ever seen.
	m.Refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Refresh(ctx)
		}
	}
}

// Refresh reads the credentials directory, applies the completeness and
// conflict rules, and then refreshes every known hostname concurrently: the
// tenant lookup, and the login client's discovery for a new or changed file.
// Each hostname runs under a deadline of half the interval and is published as
// soon as it is done, so a slow hostname never delays another. Any failure
// keeps the last good values.
func (m *Map) Refresh(ctx context.Context) {
	wants := m.reconcile(ctx)
	var wg sync.WaitGroup
	for host, w := range wants {
		wg.Go(func() { m.refreshHost(ctx, host, w) })
	}
	wg.Wait()
}

// reconcile works out what this refresh does with each hostname, then drops
// the hostnames no source names any more and adds the new ones, not looked up
// yet.
func (m *Map) reconcile(ctx context.Context) map[string]*want {
	var files []credFile
	if dir := m.cfg.CredentialsDir; dir != "" {
		var err error
		if files, err = readCredentials(dir); err != nil {
			m.cfg.Logger.ErrorContext(ctx, "console.tenant_credentials_unreadable", "dir", dir, "err", err)
			return m.keepAll()
		}
	}
	for _, f := range files {
		if f.err != nil {
			m.cfg.Logger.WarnContext(ctx, "console.tenant_file_skipped", "file", f.name, "reason", f.err.Error())
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := map[string]string{}
	for host, e := range m.entries {
		if e.tenant.FileName != "" {
			previous[e.tenant.FileName] = host
		}
	}
	wants := plan(m.currentHost, m.currentOrigin, files, previous)
	for host := range m.entries {
		if _, ok := wants[host]; !ok {
			delete(m.entries, host)
		}
	}
	for host, w := range wants {
		if len(w.conflict) > 0 {
			m.cfg.Logger.WarnContext(ctx, "console.tenant_conflict", "console_hostname", host, "files", w.conflict)
		}
		if _, ok := m.entries[host]; !ok {
			m.entries[host] = &entry{tenant: Tenant{ConsoleHostname: host, ConsoleOrigin: w.origin, Source: SourceFile}}
		}
		if e := m.entries[host]; w.load != nil && e.tenant.FileDigest == w.load.digest && e.tenant.Upstream != nil {
			w.load = nil
		}
	}
	return wants
}

// keepAll is the refresh of a directory that could not be read: every known
// hostname is looked up again and keeps its client.
func (m *Map) keepAll() map[string]*want {
	m.mu.RLock()
	defer m.mu.RUnlock()
	wants := map[string]*want{}
	for host, e := range m.entries {
		wants[host] = &want{origin: e.tenant.ConsoleOrigin, conflict: e.tenant.Conflict}
	}
	return wants
}

// refreshHost runs the lookup and, when a file is to be loaded, the login
// client's discovery for one hostname, then publishes the result.
func (m *Map) refreshHost(ctx context.Context, host string, w *want) {
	ctx, cancel := context.WithTimeout(ctx, m.cfg.Interval/2)
	defer cancel()
	answer, lookupErr := m.cfg.Lookup(ctx, host)
	var up Upstream
	var upErr error
	if w.load != nil {
		up, upErr = m.cfg.NewUpstream(ctx, w.load.creds.ClientID, w.load.creds.ClientSecret,
			w.load.origin+"/auth/callback")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[host]
	if !ok {
		return
	}
	t := &e.tenant
	var problems []string
	if w.problem != "" {
		problems = append(problems, w.problem)
	}
	t.Conflict = w.conflict
	switch {
	case lookupErr == nil:
		t.ExchangeDomain, t.Status, t.LookedUpAt = answer.ExchangeHostname, answer.Status, m.cfg.Clk.Now()
		t.ExchangeURL = exchangeURL(m.exchange, answer.ExchangeHostname)
		t.KeyDirectoryURL = answer.KeyDirectoryURL
		e.notFound = false
	case errors.Is(lookupErr, ErrNotFound):
		e.notFound = true
		problems = append(problems, "no tenant has this console hostname")
		m.cfg.Logger.WarnContext(ctx, "console.tenant_not_found", "console_hostname", host)
	default:
		problems = append(problems, "lookup: "+lookupErr.Error())
		m.cfg.Logger.WarnContext(ctx, "console.tenant_lookup_failed", "console_hostname", host, "err", lookupErr)
	}
	switch {
	case w.load == nil:
	case upErr != nil:
		problems = append(problems, "login client: "+upErr.Error())
		m.cfg.Logger.WarnContext(ctx, "console.tenant_client_failed",
			"console_hostname", host, "file", w.load.name, "err", upErr)
	default:
		t.ConsoleOrigin, t.Source, t.ClientID, t.Upstream = w.load.origin, SourceFile, w.load.creds.ClientID, up
		t.FileName, t.FileDigest = w.load.name, w.load.digest
		m.cfg.Logger.InfoContext(ctx, "console.tenant_client_loaded",
			"console_hostname", host, "file", w.load.name, "client_id", t.ClientID)
	}
	t.LastError = strings.Join(problems, "; ")
}
