package seatsetup

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/guardedfetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/tlstrust"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// checkTimeout bounds each HTTP or HTTPS check. refreshDeadline is how long
// the services take at most to reread a seat's row and files, and pollInterval
// is how often the checks are repeated while they wait for that.
const (
	checkTimeout    = 10 * time.Second
	refreshDeadline = 60 * time.Second
	pollInterval    = 2 * time.Second
)

// sourceConfiguration is the console status entry's source for the client its
// own configuration names: the current seat's.
const sourceConfiguration = "configuration"

// statusEntry is one entry of the console's status route.
type statusEntry struct {
	ConsoleHostname string `json:"console_hostname"`
	Source          string `json:"source"`
	Digest          string `json:"digest"`
	ClientID        string `json:"client_id"`
	LookedUpAt      string `json:"looked_up_at"`
}

// credentialsPath is the seat's console credentials file.
func (r *runner) credentialsPath(tenantID string) string {
	return r.seatPath("console", tenantID+".json")
}

// client is the run's HTTP client under the checks' policy: see clientOver.
func (r *runner) client() *http.Client {
	return r.clientOver(r.deps.HTTP.Transport)
}

// statusClient is client for the console's status route: the same policy, over
// a transport that trusts roots alone.
func (r *runner) statusClient(roots tlstrust.CARoots) *http.Client {
	return r.clientOver(tlstrust.TransportTrusting(roots))
}

// clientOver is a copy of the run's HTTP client that sends its requests through
// base, returns a redirect as the answer and sends the context's request id.
func (r *runner) clientOver(base http.RoundTripper) *http.Client {
	c := *r.deps.HTTP
	c.CheckRedirect = guardedfetch.KeepRedirect
	c.Transport = reqctx.Transport(base)
	return &c
}

// bounded runs one outside check under checkTimeout.
func bounded(ctx context.Context, fn func(ctx context.Context) error) error {
	return within(ctx, checkTimeout, fn)
}

// within runs fn under the deadline d. A call its deadline stopped is an
// expired deadline, whatever error the library reported.
func within(ctx context.Context, d time.Duration, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	err := fn(ctx)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Kind: KindDeadline, Err: fmt.Errorf("%w (the %s deadline expired)", err, d)}
	}
	return err
}

// answer is one response, its body read.
type answer struct {
	status int
	header http.Header
	body   []byte
}

// get sends one GET and returns the response with its body read.
func (r *runner) get(ctx context.Context, rawURL string) (answer, error) {
	return r.getWith(ctx, r.client(), rawURL)
}

// getWith is get through client.
func (r *runner) getWith(ctx context.Context, client *http.Client, rawURL string) (answer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return answer{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return answer{status: resp.StatusCode, header: resp.Header, body: body}, err
}

// check is one named outside check of step 7.
type check struct {
	name string
	fn   func() (outcome, error)
}

// checked is what one check reported.
type checked struct {
	name string
	out  outcome
	err  error
}

// runOnce runs the checks in order, up to and including the first that fails.
func runOnce(checks []check) []checked {
	var got []checked
	for _, c := range checks {
		out, err := c.fn()
		got = append(got, checked{c.name, out, err})
		if err != nil {
			break
		}
	}
	return got
}

// lastErr is the error of the check that failed, or nil when every check passed.
func lastErr(got []checked) error {
	if len(got) == 0 {
		return nil
	}
	return got[len(got)-1].err
}

// pollChecks runs the checks until every one passes, or until refreshDeadline
// has passed since the newest of the seat's status change and its files: by then
// the Exchange, the proxy, the console and the Broker have all read what this
// seat's setup wrote. It returns the wait's outcome and the last round of checks.
// A failure that waiting cannot change (see retriable) ends the wait at once.
// After the deadline the checks run once more, so a check that still fails
// reports exactly what one run of the checks reports.
func (r *runner) pollChecks(ctx context.Context, t repo.Tenant, checks []check) (outcome, []checked, error) {
	newest := t.StatusChangedAt
	for _, p := range []string{r.proxyPath(t.ID), r.credentialsPath(t.ID), r.registryPath()} {
		if m := modTime(p); m.After(newest) {
			newest = m
		}
	}
	deadline := newest.Add(refreshDeadline)
	start := r.deps.Clock.Now()
	if !start.Before(deadline) {
		return skipped("the seat last changed more than %s ago", refreshDeadline), runOnce(checks), nil
	}
	for round := 1; ; round++ {
		got := runOnce(checks)
		err := lastErr(got)
		waited := r.deps.Clock.Now().Sub(start).Round(time.Second)
		switch {
		case err == nil && round == 1:
			return kept("every check passed at once"), got, nil
		case err == nil:
			return done("waited %s until every check passed", waited), got, nil
		case !retriable(err):
			return done("stopped waiting after %s: waiting cannot change the failed check", waited), got, nil
		case !r.deps.Clock.Now().Before(deadline):
			return done("waited %s for the services to reread the seat", waited), got, nil
		}
		select {
		case <-ctx.Done():
			return outcome{}, nil, ctx.Err()
		case <-r.deps.Clock.After(min(pollInterval, deadline.Sub(r.deps.Clock.Now()))):
		}
	}
}

// checkCertificate checks that host presents a certificate the client trusts.
// Any HTTP answer will do: the TLS handshake is the check.
func (r *runner) checkCertificate(ctx context.Context, host string) (outcome, error) {
	err := bounded(ctx, func(ctx context.Context) error {
		_, err := r.get(ctx, "https://"+host+"/")
		return err
	})
	if err != nil {
		return outcome{}, failure("https://%s/ did not answer with a valid certificate: %w", host, err)
	}
	return kept("%s presents a valid certificate", host), nil
}

// checkManifest checks that the seat's manifest names its domain.
func (r *runner) checkManifest(ctx context.Context, t repo.Tenant) (outcome, error) {
	var got string
	err := bounded(ctx, func(ctx context.Context) error {
		m, err := forawellknown.Fetch(ctx, t.Domain, forawellknown.FetchOptions{
			Client: r.client(), Timeout: checkTimeout, ExpectRole: forawellknown.RoleExchange,
		})
		got = m.GetDomain()
		return err
	})
	if err != nil {
		return outcome{}, failure("the manifest of %s: %w", t.Domain, err)
	}
	if !sameHost(got, t.Domain) {
		return outcome{}, failure("the manifest of %s names the domain %q", t.Domain, got)
	}
	return kept("the manifest names %s", t.Domain), nil
}

// checkKeyDirectory checks that the seat's key directory verifies and lists the
// public half of the key the seat's row names.
func (r *runner) checkKeyDirectory(ctx context.Context, t repo.Tenant) (outcome, error) {
	if t.Ed25519KeyRef == "" {
		return outcome{}, diskFailure("the seat names no signing key: run prepare first")
	}
	priv, err := readSeatKey(r.keyDir(t.ID), t.Ed25519KeyRef)
	if err != nil {
		return outcome{}, diskFailure("the seat's signing key: %w", err)
	}
	want, _ := priv.Public().(ed25519.PublicKey)
	var file *forawellknown.WBAFile
	err = bounded(ctx, func(ctx context.Context) error {
		file, err = forawellknown.NewDirectoryFetcher(r.client(), r.deps.Clock, checkTimeout)(ctx, t.Domain)
		return err
	})
	if err != nil {
		return outcome{}, failure("the key directory of %s: %w", t.Domain, err)
	}
	for _, k := range file.GetKeys() {
		if pub, err := forawellknown.PublicKey(k); err == nil && pub.Equal(want) {
			return kept("the key directory lists and is signed by %s", t.Ed25519KeyRef), nil
		}
	}
	return outcome{}, failure("the key directory of %s does not list the key %s", t.Domain, t.Ed25519KeyRef)
}

// checkConsoleStatus checks that the console has loaded the client the seat
// is expected to have, after a completed lookup, and returns that client's id.
// A seat with a credentials file expects the client id and digest of the file
// on disk. The current seat has none and expects the client the console's own
// configuration names. It reads the status route through status.
func (r *runner) checkConsoleStatus(ctx context.Context, t repo.Tenant, status *http.Client) (string, outcome, error) {
	var fileClient, fileDigest string
	if !r.isCurrent(t.Domain) {
		raw, err := configuredfile.Read(r.credentialsPath(t.ID))
		if err != nil {
			return "", outcome{}, diskFailure("the seat's credentials file: %w", err)
		}
		var creds struct {
			ClientID string `json:"client_id"`
		}
		if err := json.Unmarshal(raw, &creds); err != nil || creds.ClientID == "" {
			return "", outcome{}, diskFailure("the seat's credentials file names no client_id")
		}
		sum := sha256.Sum256(raw)
		fileClient, fileDigest = creds.ClientID, "sha256:"+hex.EncodeToString(sum[:])
	}
	e, err := r.statusEntry(ctx, status, t.ConsoleHostname)
	if err != nil {
		return "", outcome{}, err
	}
	switch {
	case e.LookedUpAt == "":
		return "", outcome{}, failure("the console has not completed the seat lookup for %s", t.ConsoleHostname)
	case fileClient == "" && (e.Source != sourceConfiguration || e.ClientID == ""):
		return "", outcome{}, failure("the console has no configured client for %s", t.ConsoleHostname)
	case fileClient != "" && (e.ClientID != fileClient || e.Digest != fileDigest):
		return "", outcome{}, failure("the console loaded client %q from %s, the file on disk is client %q, %s",
			e.ClientID, e.Digest, fileClient, fileDigest)
	}
	return e.ClientID, kept("the console loaded the client %s for %s", e.ClientID, t.ConsoleHostname), nil
}

// statusEntry reads the console's status route through status and returns the
// entry for hostname.
func (r *runner) statusEntry(ctx context.Context, status *http.Client, hostname string) (statusEntry, error) {
	var entries []statusEntry
	err := bounded(ctx, func(ctx context.Context) error {
		a, err := r.getWith(ctx, status, r.env.StatusURL)
		if err != nil {
			return err
		}
		if a.status != http.StatusOK {
			return fmt.Errorf("status %d", a.status)
		}
		return json.Unmarshal(a.body, &entries)
	})
	if err != nil {
		return statusEntry{}, failure("the console status route %s: %w", r.env.StatusURL, err)
	}
	for _, e := range entries {
		if sameHost(e.ConsoleHostname, hostname) {
			return e, nil
		}
	}
	return statusEntry{}, failure("the console status route has no entry for %s", hostname)
}

// checkSignIn checks that a sign-in started on the console hostname redirects
// to an authorize endpoint under the publishers' issuer with clientID.
func (r *runner) checkSignIn(ctx context.Context, t repo.Tenant, clientID string) (outcome, error) {
	var location string
	err := bounded(ctx, func(ctx context.Context) error {
		a, err := r.get(ctx, "https://"+t.ConsoleHostname+"/login")
		if err != nil {
			return err
		}
		if a.status < 300 || a.status > 399 {
			return fmt.Errorf("status %d, want a redirect", a.status)
		}
		location = a.header.Get("Location")
		return nil
	})
	if err != nil {
		return outcome{}, failure("the sign-in on %s: %w", t.ConsoleHostname, err)
	}
	if !underIssuer(location, r.env.OIDCIssuer) {
		return outcome{}, failure("the sign-in on %s redirects to %q, outside the issuer %s",
			t.ConsoleHostname, location, r.env.OIDCIssuer)
	}
	if got := queryValue(location, "client_id"); got != clientID {
		return outcome{}, failure("the sign-in on %s names the client %q, want %q", t.ConsoleHostname, got, clientID)
	}
	return kept("the sign-in redirects into the issuer with the client %s", clientID), nil
}

// underIssuer reports whether location is a URL under issuer: the same scheme
// and host, and a path below the issuer's.
func underIssuer(location, issuer string) bool {
	loc, err := url.Parse(location)
	if err != nil {
		return false
	}
	iss, err := url.Parse(issuer)
	if err != nil || iss.Host == "" {
		return false
	}
	return loc.Scheme == iss.Scheme && sameHost(loc.Host, iss.Host) &&
		strings.HasPrefix(loc.Path, strings.TrimSuffix(iss.Path, "/")+"/")
}

func queryValue(rawURL, key string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Query().Get(key)
}
