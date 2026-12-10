//go:build integration

package seatsetup_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	fwtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// The world a run checks from outside, built from stubs: one TLS server that
// answers for every public hostname as the proxy does, the console's status
// route, a resolver and a clock. The seat's own files in the seat directory are
// what the stubs serve, so a check passes only when the program wrote them.

const (
	publicAddr    = "203.0.113.10"
	issuer        = "https://login.example"
	currentDomain = "exchange.example"
	// currentClient is the client the console's own configuration names for
	// the current seat.
	currentClient = "fora-console"
)

// testClock is the wall clock moved forward by every wait: After advances it
// by the whole wait and fires a moment later, so a 60-second wait or a
// 30-second lock wait takes milliseconds.
type testClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

// advance moves the clock forward by d, as time passing between two runs.
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.offset += d
	c.mu.Unlock()
}

// elapsed is how far every wait so far has moved the clock.
func (c *testClock) elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.offset
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.offset += d
	c.mu.Unlock()
	return time.After(time.Millisecond)
}

// knobs are the stubs' behavior, changed by a test between runs.
type knobs struct {
	// domains and consoles map a seat's hostnames to its tenant id.
	domains  map[string]string
	consoles map[string]string
	// current is the current seat's tenant id: its console client is the
	// configured one, and it has no credentials file.
	current string
	// otherCA serves a certificate the client does not trust.
	otherCA bool
	// manifestDomain, when set, is the domain every manifest names.
	manifestDomain string
	// otherDirectoryKey, when set, is the only key every directory lists.
	otherDirectoryKey ed25519.PrivateKey
	// loginLocation, when set, is where every sign-in redirects.
	loginLocation string
	// statusDigest, when set, is the digest every file entry reports.
	statusDigest string
	// statusClosed answers the status route by closing the connection.
	statusClosed bool
	// statusUnderTrustedCA serves the status route under the CA every other
	// check trusts, in place of its own.
	statusUnderTrustedCA bool
	// staleStatus is how many more answers of the status route report a stale
	// digest, as a console that has not reread a new credentials file yet does.
	staleStatus int
	// hang makes the TLS server accept every request and never answer it.
	hang bool
	// dnsAnswers overrides a hostname's addresses; an empty list does not
	// resolve.
	dnsAnswers map[string][]string
	dnsHang    bool
}

type world struct {
	t       *testing.T
	ctx     context.Context
	env     seatsetup.Env
	pool    *pgxpool.Pool
	clock   *testClock
	client  *http.Client
	ca      *testCA
	otherCA *testCA

	mu sync.Mutex
	k  knobs
	// requestIDs are the X-Request-ID headers the stubs received, and stderr
	// is the last run's log lines.
	requestIDs []string
	stderr     string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	w := &world{
		t: t, ctx: ctx, pool: sharedb.OpenForTest(t, ctx, dsn), clock: &testClock{},
		ca: newTestCA(t), otherCA: newTestCA(t),
		k: knobs{domains: map[string]string{}, consoles: map[string]string{}},
	}
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(w.servePublic))
	tlsSrv.TLS = &tls.Config{GetCertificate: w.certificate, MinVersion: tls.VersionTLS12}
	tlsSrv.StartTLS()
	t.Cleanup(tlsSrv.Close)
	// The console's status route serves TLS under a CA of its own, which the
	// run trusts through CONSOLE_STATUS_CA_FILE alone.
	statusCA := newTestCA(t)
	statusSrv := httptest.NewUnstartedServer(http.HandlerFunc(w.serveStatus))
	statusSrv.TLS = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		if w.knobs().statusUnderTrustedCA {
			return w.ca.leaf(t, "localhost"), nil
		}
		return statusCA.leaf(t, "localhost"), nil
	}, MinVersion: tls.VersionTLS12}
	statusSrv.StartTLS()
	t.Cleanup(statusSrv.Close)
	statusCAFile := testfile.Write(t, "status-ca.pem", statusCA.pem())
	_, statusPort, _ := net.SplitHostPort(statusSrv.Listener.Addr().String())
	tlsAddr := tlsSrv.Listener.Addr().String()
	w.client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: w.ca.pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if _, port, _ := net.SplitHostPort(addr); port == "443" {
				addr = tlsAddr
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	w.env = seatsetup.Env{
		DSN: dsn, SeatDir: t.TempDir(), ExchangeDomain: currentDomain, OIDCIssuer: issuer,
		StatusURL: "https://localhost:" + statusPort + "/tenants", StatusCAFile: statusCAFile, LogLevel: "debug",
	}
	return w
}

// set changes the stubs' behavior.
func (w *world) set(fn func(k *knobs)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fn(&w.k)
}

func (w *world) knobs() knobs {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.k
}

// noteRequestID records the request's X-Request-ID header.
func (w *world) noteRequestID(req *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requestIDs = append(w.requestIDs, req.Header.Get("X-Request-ID"))
}

// receivedRequestIDs returns the X-Request-ID headers received since the last
// call, and forgets them.
func (w *world) receivedRequestIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := w.requestIDs
	w.requestIDs = nil
	return ids
}

// addSeat makes the stubs answer for a seat's hostnames.
func (w *world) addSeat(tenantID, domain, console string) {
	w.set(func(k *knobs) { k.domains[domain], k.consoles[console] = tenantID, tenantID })
}

// run runs the program and returns its result line and exit status.
func (w *world) run(args ...string) (seatsetup.Result, int) {
	w.t.Helper()
	var stdout, stderr bytes.Buffer
	code := seatsetup.Run(w.ctx, args, w.env, seatsetup.Deps{
		Resolver: resolver{w}, HTTP: w.client, Clock: w.clock, Stdout: &stdout, Stderr: &stderr,
	})
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	var res seatsetup.Result
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		w.t.Fatalf("the last stdout line is not the result: %v\n%s", err, stdout.String())
	}
	if res.Exit != code {
		w.t.Fatalf("the result says exit %d, the run returned %d", res.Exit, code)
	}
	w.mu.Lock()
	w.stderr = stderr.String()
	w.mu.Unlock()
	w.t.Logf("fora-seat %s: exit %d\n%s%s", strings.Join(args, " "), code, stderr.String(), stdout.String())
	return res, code
}

// prepareArgs are the flags of a prepare that sets up the seat.
func prepareArgs(tenantID, domain, console string, extra ...string) []string {
	return append([]string{
		"prepare", "--tenant", tenantID, "--domain", domain, "--console-hostname", console,
		"--public-address", publicAddr, "--public-address", "2001:db8::10",
	}, extra...)
}

// writeCredentials writes the seat's console credentials file, as the
// bootstrap's tenant mode does.
func (w *world) writeCredentials(tenantID, console, clientID string) {
	w.t.Helper()
	raw, _ := json.Marshal(map[string]string{
		"console_origin": "https://" + console, "client_id": clientID, "client_secret": "s3cret",
	})
	w.write(raw, "console", tenantID+".json")
}

// write writes raw to the file at rel in the seat directory, creating the
// directories on the way, and returns the file's path.
func (w *world) write(raw []byte, rel ...string) string {
	w.t.Helper()
	path := w.path(rel...)
	testfile.WriteAt(w.t, path, raw, testfile.Perm{Dir: 0o755, File: 0o644})
	return path
}

// path is the path of rel in the seat directory.
func (w *world) path(rel ...string) string {
	return filepath.Join(append([]string{w.env.SeatDir}, rel...)...)
}

func (w *world) read(rel ...string) []byte {
	w.t.Helper()
	raw, err := os.ReadFile(w.path(rel...))
	if err != nil {
		w.t.Fatal(err)
	}
	return raw
}

// registry is the Broker registry file's entries by id.
func (w *world) registry() map[string]map[string]any {
	w.t.Helper()
	var f struct {
		Exchanges []map[string]any `yaml:"exchanges"`
	}
	if err := yaml.Unmarshal(w.read("broker", "seats.yml"), &f); err != nil {
		w.t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, e := range f.Exchanges {
		out[e["id"].(string)] = e
	}
	return out
}

// seat is the seat as fora-seat status reports it: its result line, without
// the request id that differs on every run.
func (w *world) seat(tenantID string) seatsetup.Result {
	w.t.Helper()
	res, code := w.run("status", "--tenant", tenantID)
	if code != 0 || res.Seat == nil {
		w.t.Fatalf("status of %s: exit %d, result %+v", tenantID, code, res)
	}
	res.RequestID = ""
	return res
}

// provision creates a seat through the provisioning port the boot fixture
// uses, the way a deployment's current seat exists before the program runs.
func (w *world) provision(seat repo.NewSeat) {
	w.t.Helper()
	if err := sharedb.WithTx(w.ctx, w.pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(w.ctx, tx, seat)
		return err
	}); err != nil {
		w.t.Fatalf("provision %s: %v", seat.TenantID, err)
	}
}

// writeKey writes a key file into the seat's key folder.
func (w *world) writeKey(tenantID, ref string) {
	w.t.Helper()
	tenantkeystest.AddKey(w.t, w.tenantsDir(), tenantID, ref)
}

// tenantsDir is the seat directory's folder of seats, the root the Exchange
// reads each seat's key folder from.
func (w *world) tenantsDir() string { return w.path("tenants") }

// keyFolder is the key folder of the seat tenantID in the seat directory.
func (w *world) keyFolder(tenantID string) string {
	return tenantkeys.Folder(w.tenantsDir(), tenantID)
}

type resolver struct{ w *world }

func (r resolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	k := r.w.knobs()
	if k.dnsHang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	answers, ok := k.dnsAnswers[host]
	if !ok {
		answers = []string{publicAddr}
	}
	if len(answers) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, len(answers))
	for i, a := range answers {
		out[i] = net.IPAddr{IP: net.ParseIP(a)}
	}
	return out, nil
}

func (w *world) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if w.knobs().otherCA {
		return w.otherCA.leaf(w.t, hello.ServerName), nil
	}
	return w.ca.leaf(w.t, hello.ServerName), nil
}

// servePublic answers as the proxy does for every public hostname.
func (w *world) servePublic(rw http.ResponseWriter, req *http.Request) {
	w.noteRequestID(req)
	k := w.knobs()
	if k.hang {
		<-req.Context().Done()
		return
	}
	host := strings.ToLower(req.Host)
	if id, ok := k.domains[host]; ok {
		w.serveExchange(rw, req, k, id)
		return
	}
	if id, ok := k.consoles[host]; ok && req.URL.Path == "/login" {
		location := k.loginLocation
		if location == "" {
			location = issuer + "/oauth/v2/authorize?response_type=code&client_id=" + w.clientOf(k, id)
		}
		http.Redirect(rw, req, location, http.StatusFound)
		return
	}
	http.NotFound(rw, req)
}

// serveExchange answers the seat's manifest and its key directory, which
// lists and is signed by every key in the seat's key folder.
func (w *world) serveExchange(rw http.ResponseWriter, req *http.Request, k knobs, tenantID string) {
	switch req.URL.Path {
	case forawellknown.Path:
		name := strings.ToLower(req.Host)
		if k.manifestDomain != "" {
			name = k.manifestDomain
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(fwtestutil.ExchangeManifest(name, "https://"+strings.ToLower(req.Host)))
	case forawellknown.WBAPath:
		privs := w.folderKeys(tenantID)
		if k.otherDirectoryKey != nil {
			privs = []ed25519.PrivateKey{k.otherDirectoryKey}
		}
		keys := make([]*forawellknown.Key, len(privs))
		signers := make([]helpers.Signer, len(privs))
		now := w.clock.Now() // the run's clock, which a test moves forward
		for i, priv := range privs {
			keys[i] = forawellknown.NewKey(priv.Public().(ed25519.PublicKey), now.Add(-time.Hour), now.Add(48*time.Hour))
			signers[i] = fwtestutil.DirectorySigner(priv)
		}
		body := fwtestutil.MarshalWBA(fwtestutil.WBAFile(keys...))
		_ = server.WriteDirectory(rw, req, body, signers, server.NewSignatureCache(w.clock.Now, 0))
	default:
		http.NotFound(rw, req)
	}
}

func (w *world) folderKeys(tenantID string) []ed25519.PrivateKey {
	dir := w.keyFolder(tenantID)
	entries, _ := os.ReadDir(dir)
	var out []ed25519.PrivateKey
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if priv, err := pemkeys.ParseEd25519Private(raw); err == nil {
			out = append(out, priv)
		}
	}
	return out
}

// clientOf is the client the console signs in with for the seat: the
// configured one for the current seat, the credentials file's otherwise.
func (w *world) clientOf(k knobs, tenantID string) string {
	if tenantID == k.current {
		return currentClient
	}
	id, _ := w.credentials(tenantID)
	return id
}

// credentials is the seat's credentials file's client id and digest, empty
// when the file is missing.
func (w *world) credentials(tenantID string) (string, string) {
	raw, err := os.ReadFile(w.path("console", tenantID+".json"))
	if err != nil {
		return "", ""
	}
	var c struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(raw, &c)
	sum := sha256.Sum256(raw)
	return c.ClientID, "sha256:" + hex.EncodeToString(sum[:])
}

// serveStatus answers as the console's status route does: one entry per
// console hostname with a loaded client.
func (w *world) serveStatus(rw http.ResponseWriter, req *http.Request) {
	w.noteRequestID(req)
	k := w.knobs()
	if k.staleStatus > 0 {
		w.set(func(k *knobs) { k.staleStatus-- })
		k.statusDigest = "sha256:stale"
	}
	if k.statusClosed {
		if conn, _, err := rw.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	type entry struct {
		ConsoleHostname string `json:"console_hostname"`
		Source          string `json:"source"`
		Digest          string `json:"digest"`
		ClientID        string `json:"client_id"`
		LookedUpAt      string `json:"looked_up_at"`
	}
	out := []entry{}
	for host, id := range k.consoles {
		e := entry{ConsoleHostname: host, LookedUpAt: "2026-11-04T00:00:00Z"}
		if id == k.current {
			e.Source, e.ClientID = "configuration", currentClient
		} else {
			e.Source = "file"
			if e.ClientID, e.Digest = w.credentials(id); e.ClientID == "" {
				continue
			}
			if k.statusDigest != "" {
				e.Digest = k.statusDigest
			}
		}
		out = append(out, e)
	}
	_ = json.NewEncoder(rw).Encode(out)
}

// testCA issues a leaf certificate for any hostname a client asks for.
type testCA struct {
	cert  *x509.Certificate
	key   *ecdsa.PrivateKey
	pool  *x509.CertPool
	mu    sync.Mutex
	leafs map[string]*tls.Certificate
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "seat setup test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool, leafs: map[string]*tls.Certificate{}}
}

// pem is the CA's certificate, PEM-encoded, as a CA file holds it.
func (ca *testCA) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
}

func (ca *testCA) leaf(t *testing.T, host string) *tls.Certificate {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leafs[host]; ok {
		return c
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Error(err)
		return nil
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	ca.leafs[host] = c
	return c
}
