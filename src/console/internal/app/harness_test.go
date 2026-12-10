//go:build integration

package app_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/app"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup/setuptest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/wizard"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// The deployment every test runs as. The console generates documents naming
// these, and the Exchange refuses documents that do not, so the two are
// configured from the same constants.
const (
	testExchangeDomain = "exchange.example"
	testContributor    = "catalog-contributor.exchange.example"
	// testIssuer is the login provider the console trusts.
	testIssuer = "https://login.example"
	// testClientID is the current tenant's configured login client.
	testClientID = "console-current"
	// The second tenant: its Exchange hostname, its console hostname and its
	// login client.
	secondExchangeDomain = "exchange.second.example"
	secondConsoleHost    = "console.second.example"
	secondClientID       = "console-second"
	// testRefresh is the tenant map's refresh interval. Each hostname's
	// refresh runs under half of it, so a held lookup fails after a second.
	testRefresh = 2 * time.Second
)

// fakeUpstream is the login provider. Only the port is faked; everything the
// console does with the claims is the real code.
type fakeUpstream struct {
	claims oidcup.Claims
	// authorizeBase is where the browser is sent. The test's client follows it
	// to the stub's own endpoint, which redirects straight back to the console
	// with a code, the way a provider does once a person has signed in.
	authorizeBase string
	// endSessionBase is the stub's logout address, empty for a provider that
	// advertises none.
	endSessionBase string
	// issuer is the provider's issuer, the only one a session may carry.
	issuer string
	// clientID is the login client this provider answers for. Every token it
	// issues names it as its azp, the way a provider names the client it
	// issued a token to; empty issues tokens with no azp.
	clientID string
	// exchanged counts the codes this provider was asked to exchange, so a
	// test can show that a refused callback never reached the provider.
	exchanged atomic.Int32
}

func (f *fakeUpstream) AuthCodeURL(state, _, _ string) string {
	return f.authorizeBase + "?state=" + url.QueryEscape(state)
}

func (f *fakeUpstream) Issuer() string { return f.issuer }

func (f *fakeUpstream) LogoutURL(returnTo string) string {
	if f.endSessionBase == "" {
		return ""
	}
	return f.endSessionBase + "?post_logout_redirect_uri=" + url.QueryEscape(returnTo)
}

func (f *fakeUpstream) Exchange(_ context.Context, code, _, _ string) (oidcup.Claims, error) {
	f.exchanged.Add(1)
	if code == "" {
		return oidcup.Claims{}, oidcup.ErrExchange
	}
	claims := f.claims
	claims.AuthorizedParty = f.clientID
	return claims, nil
}

// consoleFixture is the console under test and the real Exchange it talks to.
//
// Both run over one database, each in its own schema. The console signs every
// call with its own key, the Exchange resolves that key from a directory
// publishing it, and the Exchange's answers come from the production service
// and repositories. The only fakes are the login provider, DNS, and what a
// publisher's site serves -- all hosts a test does not own.
type consoleFixture struct {
	server   *httptest.Server
	client   *http.Client
	exchange *exchangetest.Exchange
	// xclient is the client the console itself signs with. Tests read the
	// Exchange's state back through it: the same client, the same public
	// route, the same signature the console uses on every page.
	xclient  *exchangeclient.Client
	upstream *fakeUpstream
	// claims is the person this fixture's browser signs in as.
	claims oidcup.Claims
	// publisherID is the payee the Exchange lists for this person once the
	// wizard's business step has registered it.
	publisherID string
	// config is what the console was built from, for a test that starts a
	// second console beside it.
	config app.Config
	// tenants is the console's tenant map, and tenantLogs what it logged.
	tenants    *tenant.Map
	tenantLogs *testutil.LogCapture
	// credentials is the console's credentials directory, empty when it has
	// none.
	credentials string
	// gate is the transport in front of the Exchange that can hold one
	// hostname's tenant lookup.
	gate *lookupGate
	// providers is the login provider of every file-sourced client, one per
	// client id.
	providers *fakeProviders
}

// option tunes the fixture for one test.
type option func(*app.Config, *exchangetest.Exchange)

// withDetector installs the lookup the wizard's domain step uses.
func withDetector(d wizard.Detector) option {
	return func(c *app.Config, _ *exchangetest.Exchange) { c.Detector = d }
}

// withPages installs the reader the lookup takes response headers from.
func withPages(p app.SiteReader) option {
	return func(c *app.Config, _ *exchangetest.Exchange) { c.Pages = p }
}

// withEdgePackages makes the console a deployment that ships edge packages, so
// a domain's files include the package its network installs rather than the
// settings file a deployment without packages hands over.
func withEdgePackages(t *testing.T) option {
	dir := setuptest.ReleaseDir(t)
	return func(c *app.Config, _ *exchangetest.Exchange) { c.Deployment.EdgePackageDir = dir }
}

// startConsole brings the console up over a real database, in front of a real
// Exchange over the same database.
func startConsole(t *testing.T, claims oidcup.Claims, opts ...option) *consoleFixture {
	t.Helper()
	return startConsoleOver(t, claims, func(*exchangetest.Options) {}, opts...)
}

// startConsoleOver is startConsole in front of an Exchange whose deployment the
// test adjusts first: its denomination, or a seat its operator never seeded.
func startConsoleOver(
	t *testing.T, claims oidcup.Claims, deployment func(*exchangetest.Options), opts ...option,
) *consoleFixture {
	t.Helper()
	return launch(t, claims, deployment, launchSettings{}, opts...)
}

// startTenantsConsole is startConsole with a credentials directory the test
// writes files into (writeCredentials), for a test about more than the
// current tenant.
func startTenantsConsole(t *testing.T, claims oidcup.Claims) *consoleFixture {
	t.Helper()
	return launch(t, claims, func(*exchangetest.Options) {}, launchSettings{credentials: true})
}

// launchSettings is how a fixture's tenant map starts.
type launchSettings struct {
	// credentials gives the console a credentials directory.
	credentials bool
	// beforeLookup leaves the first refresh to the test, so the console starts
	// as it does when the Exchange cannot be reached at boot.
	beforeLookup bool
}

// launch brings the console up in front of a real Exchange over one database.
// The Exchange's seat gets the test console's hostname as its console
// hostname, so the current tenant resolves through the lookup as it does in
// production.
func launch(
	t *testing.T, claims oidcup.Claims, deployment func(*exchangetest.Options),
	settings launchSettings, opts ...option,
) *consoleFixture {
	t.Helper()
	pool := acquireTestDB(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("console ed25519 gen: %v", err)
	}
	ex, client, gate := startExchange(t, pool, priv, deployment)
	// The provider every fixture signs people in through: the issuer of
	// verifiedClaims.
	upstream := &fakeUpstream{claims: claims, issuer: testIssuer, clientID: testClientID}
	cfg := consoleConfig(t, pool, upstream, client, priv)
	// The listener comes first: the console names its own address to the
	// provider when a person signs out, so it is built knowing it, and so is an
	// option that sets up a provider client redirecting back to it.
	server := httptest.NewUnstartedServer(nil)
	cfg.PublicOrigin = "http://" + server.Listener.Addr().String()
	for _, opt := range opts {
		opt(&cfg, ex)
	}
	f := &consoleFixture{
		server: server, client: newBrowserTo(t, server.Listener.Addr().String()), exchange: ex,
		xclient: client, upstream: upstream, claims: claims, gate: gate,
		providers: &fakeProviders{t: t, claims: claims, byClient: map[string]*fakeUpstream{}},
	}
	f.buildTenants(t, &cfg, ex.URL, settings.credentials)
	handler, err := app.Build(cfg)
	if err != nil {
		t.Fatalf("build console: %v", err)
	}
	server.Config.Handler = handler
	server.Start()
	t.Cleanup(server.Close)
	f.config = cfg

	// The provider stub redirects back to the console's callback with a code,
	// which is what a real one does once a person has signed in, and back to
	// the post-logout address it is given, which is what one does once it has
	// ended the person's session there.
	stub := startProviderStub(t, server.URL)
	upstream.authorizeBase, upstream.endSessionBase = stub+"/authorize", stub+"/end_session"
	if ex.SeatID != "" {
		ex.SetConsoleHostname(t, ex.SeatID, f.currentHost())
	}
	if !settings.beforeLookup {
		f.refresh(t)
	}
	return f
}

// startExchange starts the real Exchange and the client the console signs
// with. The client's transport passes through gate, which can hold the tenant
// lookup for one hostname.
func startExchange(
	t *testing.T, pool *pgxpool.Pool, priv ed25519.PrivateKey, deployment func(*exchangetest.Options),
) (*exchangetest.Exchange, *exchangeclient.Client, *lookupGate) {
	t.Helper()
	// The console serves its own directory too, and a test below covers it. The
	// Exchange needs the address before the console exists, though, so the
	// same public key is published from a directory of its own here.
	directory := exchangetest.StartDirectory(t, priv)
	exOpts := exchangetest.Options{
		DirectoryURL:    directory,
		ExchangeDomain:  testExchangeDomain,
		ContributorHost: testContributor,
	}
	deployment(&exOpts)
	ex := exchangetest.Start(t, pool, exOpts)
	gate := &lookupGate{next: ex.Server.Client().Transport, held: map[string]chan struct{}{}}
	client, err := exchangeclient.New(exchangeclient.Config{
		BaseURL: ex.URL, Base: gate, Directory: directory, SigningKey: priv,
	})
	if err != nil {
		t.Fatalf("exchange client: %v", err)
	}
	return ex, client, gate
}

// consoleConfig is the console's composition for one test.
func consoleConfig(
	t *testing.T, pool *pgxpool.Pool, upstream *fakeUpstream,
	client *exchangeclient.Client, priv ed25519.PrivateKey,
) app.Config {
	t.Helper()
	key := make([]byte, session.KeyLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("session key: %v", err)
	}
	return app.Config{
		Logger:     testutil.DiscardLogger(),
		Accounts:   repo.NewAccountRepo(sqlc.New(pool)),
		Upstream:   upstream,
		SessionKey: key,
		Exchange:   client,
		SigningKey: priv,
		Deployment: setup.Deployment{
			ContributorHost:   testContributor,
			SupportedProfiles: []string{"fora-news-v1"},
			SupportEmail:      "help@exchange.example",
		},
		// Detection decides whether the wizard goes on at all, so a fixture
		// without one would dead-end every test at the domain step. A test
		// about detection installs its own.
		Detector: newStubDetector(cdn.ProviderCloudflare),
	}
}

// newBrowser is a client that keeps cookies, the way a browser does.
func newBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	return &http.Client{Jar: jar}
}

// startProviderStub stands in for the provider's hosted pages. Its authorize
// address redirects back to the console with a code and the state it was
// given, the way a provider does after a person signs in. Its end-session
// address redirects to the post-logout address it is given, the way a
// provider does after it ends the person's session there.
func startProviderStub(t *testing.T, consoleURL string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/end_session" {
			http.Redirect(w, r, r.URL.Query().Get("post_logout_redirect_uri"), http.StatusFound)
			return
		}
		state := r.URL.Query().Get("state")
		http.Redirect(w, r, consoleURL+"/auth/callback?code=test-code&state="+url.QueryEscape(state),
			http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// signIn drives a full sign-in as the fixture's person and leaves the session
// in the fixture's jar.
func (f *consoleFixture) signIn(t *testing.T) {
	t.Helper()
	f.upstream.claims = f.claims
	resp := f.do(t, http.MethodGet, "/login", nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("sign-in ended at %s with status %d", resp.Request.URL.Path, resp.StatusCode)
	}
}

// otherPerson is a second browser on the same console and the same Exchange,
// signed in as somebody else. It is how a test puts a domain in another
// publisher's hands through the same surfaces the first publisher uses.
func (f *consoleFixture) otherPerson(t *testing.T, claims oidcup.Claims) *consoleFixture {
	t.Helper()
	other := &consoleFixture{
		server: f.server, client: newBrowserTo(t, f.server.Listener.Addr().String()),
		exchange: f.exchange, xclient: f.xclient, upstream: f.upstream, claims: claims,
		tenants: f.tenants, tenantLogs: f.tenantLogs, credentials: f.credentials,
		gate: f.gate, providers: f.providers,
	}
	other.signIn(t)
	// The provider answers for whoever signs in next; leave it answering for
	// the fixture's own person.
	f.upstream.claims = f.claims
	return other
}

// do sends one request to the console with the test's context.
func (f *consoleFixture) do(t *testing.T, method, path string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, body)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// get fetches one page and returns its status and body.
func (f *consoleFixture) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp := f.do(t, http.MethodGet, path, nil)
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, readAll(t, resp)
}

// get2 fetches a page and returns its body, failing the test on anything but a
// 200. Tests that are about a later step use it so their own body states only
// what they are testing.
func (f *consoleFixture) get2(t *testing.T, path string) string {
	t.Helper()
	status, body := f.get(t, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d", path, status)
	}
	return body
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", resp.Request.URL.Path, err)
	}
	return string(raw)
}

// reBoot finds the wizard's starting state, which the page carries as an
// escaped attribute. The browser reads the same attribute through dataset,
// which un-escapes it the way html.UnescapeString does here.
var reBoot = regexp.MustCompile(`data-boot="([^"]*)"`)

// wizardBoot is the part of that block these tests read back.
type wizardBoot struct {
	// Registered is the business step's: whether the account has named its
	// business.
	Registered   bool   `json:"registered"`
	SupportEmail string `json:"support_email"`
	Currency     string `json:"currency"`
	Unit         string `json:"unit"`
	Steps        []struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	} `json:"steps"`
	// Terms is what the licensing step opens on, in the shape its Next sends
	// back.
	Terms map[string]any `json:"terms"`
	// Resume is the saved domain the page reopens, on the setup page only.
	Resume *struct {
		Domain                    string `json:"domain"`
		CDN                       string `json:"cdn"`
		NetworkLabel              string `json:"network_label"`
		Paths                     string `json:"content_paths"`
		TermsSet                  bool   `json:"terms_set"`
		ImportReplacesManualTerms bool   `json:"import_replaces_manual_terms"`
		Step                      string `json:"step"`
	} `json:"resume"`
	// Paths.Home is where the page's Finish later leads.
	Paths struct {
		Home string `json:"home"`
	} `json:"paths"`
}

// openWizard loads the add-a-domain page and reads what it starts with.
func (f *consoleFixture) openWizard(t *testing.T) wizardBoot {
	t.Helper()
	return f.bootOn(t, "/domains/new")
}

// bootOn loads a page that draws the wizard and reads what it starts with.
func (f *consoleFixture) bootOn(t *testing.T, path string) wizardBoot {
	t.Helper()
	return bootIn(t, f.get2(t, path))
}

// bootIn reads what the wizard starts with out of a page that draws it.
func bootIn(t *testing.T, page string) wizardBoot {
	t.Helper()
	return bootAs[wizardBoot](t, page)
}

// bootFields reads the same block field by field, under the names the page
// carries them by: for a test about a field the block must not carry, which a
// struct would read back as empty either way.
func bootFields(t *testing.T, page string) map[string]any {
	t.Helper()
	return bootAs[map[string]any](t, page)
}

// bootAs decodes the wizard's starting state out of a page that draws it.
func bootAs[T any](t *testing.T, page string) T {
	t.Helper()
	m := reBoot.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no wizard state in the page: %s", head(page))
	}
	var boot T
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &boot); err != nil {
		t.Fatalf("wizard state is not JSON: %v", err)
	}
	return boot
}

// api makes one of the wizard's calls and returns the status and the decoded
// answer. It is the surface these tests drive, because it is the surface the
// page drives.
func (f *consoleFixture) api(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s body: %v", path, err)
	}
	resp := f.do(t, http.MethodPost, path, strings.NewReader(string(raw)))
	defer func() { _ = resp.Body.Close() }()
	text := readAll(t, resp)
	out := map[string]any{}
	if text != "" {
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("POST %s answered %d with %s", path, resp.StatusCode, head(text))
		}
	}
	return resp.StatusCode, out
}

// ok makes one call and fails the test unless it succeeded. A test about a
// later step uses it so its own body states only what it is testing.
func (f *consoleFixture) ok(t *testing.T, path string, body any) map[string]any {
	t.Helper()
	status, out := f.api(t, path, body)
	if status != http.StatusOK {
		t.Fatalf("POST %s = %d: %v", path, status, out["error"])
	}
	return out
}

// head shortens a page for a failure message.
func head(s string) string {
	if len(s) > 400 {
		return s[:400]
	}
	return s
}

// claimsFor is a person the provider the console trusts signed in, with an
// address it checked. Every person a fixture signs in is built here, because
// the console refuses claims from any other issuer.
func claimsFor(subject, email, name string) oidcup.Claims {
	return oidcup.Claims{Issuer: testIssuer, Subject: subject, Email: email, EmailVerified: true, Name: name}
}

// verifiedClaims is the ordinary case: a provider that checked the address.
func verifiedClaims() oidcup.Claims {
	return claimsFor("sub-1", "editor@publisher.example", "Ada")
}

// buildTenants builds the console's tenant map into cfg: the current tenant
// from the console's public origin and its configured client, a credentials
// directory when withDir is set, the lookup through the fixture's own signed
// client, and one fake provider per file-sourced client id. The lookup uses
// the fixture's client even when an option replaced cfg.Exchange, so a test
// about a broken Exchange client still has a tenant to serve.
func (f *consoleFixture) buildTenants(t *testing.T, cfg *app.Config, exchangeURL string, withDir bool) {
	t.Helper()
	logs, logger := testutil.NewLogCapture()
	if withDir {
		f.credentials = t.TempDir()
	}
	m, err := tenant.New(tenant.Config{
		PublicOrigin:   cfg.PublicOrigin,
		Upstream:       cfg.Upstream,
		ClientID:       testClientID,
		ExchangeURL:    exchangeURL,
		CredentialsDir: f.credentials,
		Interval:       testRefresh,
		Lookup:         f.xclient.LookupTenant,
		NewUpstream:    f.providers.newUpstream,
		Logger:         logger,
	})
	if err != nil {
		t.Fatalf("tenant map: %v", err)
	}
	cfg.Tenants, f.tenants, f.tenantLogs = m, m, logs
}

// currentHost is the current tenant's console hostname: the test listener's.
func (f *consoleFixture) currentHost() string {
	host, _, err := net.SplitHostPort(f.server.Listener.Addr().String())
	if err != nil {
		panic(err)
	}
	return host
}

// refresh runs one refresh of the tenant map, the one Run does on every tick.
func (f *consoleFixture) refresh(t *testing.T) {
	t.Helper()
	f.tenants.Refresh(t.Context())
}

// addSecondTenant adds the second tenant to the Exchange: its own Exchange
// hostname and console hostname, active. It returns its tenant id.
func (f *consoleFixture) addSecondTenant(t *testing.T) string {
	t.Helper()
	return f.exchange.AddSeat(t, exchangetest.Seat{Domain: secondExchangeDomain, ConsoleHostname: secondConsoleHost})
}

// credentialsFile is one credentials file as the operator writes it. An empty
// field is left out of the file.
type credentialsFile struct {
	ConsoleOrigin string `json:"console_origin,omitempty"`
	ClientID      string `json:"client_id,omitempty"`
	ClientSecret  string `json:"client_secret,omitempty"`
}

// secondCredentials is the second tenant's file, naming clientID.
func (f *consoleFixture) secondCredentials(clientID, secret string) credentialsFile {
	return credentialsFile{ConsoleOrigin: f.originOn(secondConsoleHost), ClientID: clientID, ClientSecret: secret}
}

// writeCredentials writes one file into the credentials directory the way the
// operator's tooling does: under another name first, then renamed over.
func (f *consoleFixture) writeCredentials(t *testing.T, name string, c credentialsFile) {
	t.Helper()
	f.writeCredentialsRaw(t, name, mustJSON(t, c))
}

// writeCredentialsRaw is writeCredentials with the file's bytes as given.
func (f *consoleFixture) writeCredentialsRaw(t *testing.T, name string, raw []byte) {
	t.Helper()
	if f.credentials == "" {
		t.Fatal("this console has no credentials directory; start it with startTenantsConsole")
	}
	tmp := filepath.Join(f.credentials, name+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	if err := os.Rename(tmp, filepath.Join(f.credentials, name)); err != nil {
		t.Fatalf("rename %s: %v", name, err)
	}
}

// removeCredentials deletes one file from the credentials directory.
func (f *consoleFixture) removeCredentials(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.credentials, name)); err != nil {
		t.Fatalf("remove %s: %v", name, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return raw
}

// originOn is the console's origin under the hostname host, on the test
// listener's port. The fixture's browsers reach the listener under any
// hostname, so f.client can browse it with redirects and cookies kept per
// hostname.
func (f *consoleFixture) originOn(host string) string {
	_, port, err := net.SplitHostPort(f.server.Listener.Addr().String())
	if err != nil {
		panic(err)
	}
	return "http://" + net.JoinHostPort(host, port)
}

// doOn sends one request to the console with host as its Host header, exactly
// as given (any case, any port), and origin as its Origin header when origin
// is not empty. It keeps the browser's cookies and follows no redirect.
func (f *consoleFixture) doOn(t *testing.T, host, origin, method, path string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.originOn(hostOnly(host))+path, body)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{
		Jar: f.client.Jar, Transport: f.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s on %s: %v", method, path, host, err)
	}
	return resp
}

// statusOn is the status of a GET of path under host.
func (f *consoleFixture) statusOn(t *testing.T, host, path string) int {
	t.Helper()
	resp := f.doOn(t, host, "", http.MethodGet, path, nil)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// hostOnly is host without its port.
func hostOnly(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// newBrowserTo is newBrowser whose connections all go to the console listener
// at addr whatever hostname a request names, the way DNS sends every console
// hostname to one process. An IP address dials as usual, so the provider
// stubs are reached directly.
func newBrowserTo(t *testing.T, addr string) *http.Client {
	t.Helper()
	b := newBrowser(t)
	var d net.Dialer
	tr := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, _, err := net.SplitHostPort(address); err == nil && net.ParseIP(host) == nil {
			address = addr
		}
		return d.DialContext(ctx, network, address)
	}}
	t.Cleanup(tr.CloseIdleConnections)
	b.Transport = tr
	return b
}
