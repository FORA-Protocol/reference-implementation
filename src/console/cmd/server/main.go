// Command server runs the publisher console: the operator-side web application
// a publisher signs in to, registers their business and sites through, and
// downloads their setup files from.
//
// The browser talks only to this service. Everything it decides is decided by
// the Exchange, which this service calls server-side over a signed connection:
// the console says which person is acting, the Exchange says what that person
// may do. Nothing a publisher owns is stored here.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/logging"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pagefetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/app"
	consoledb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// defaultAddr is where the console listens when none is configured.
const defaultAddr = ":8085"

// defaultStatusAddr is where the status listener listens when
// CONSOLE_STATUS_ADDR is unset. An empty CONSOLE_STATUS_ADDR disables it.
const defaultStatusAddr = ":8086"

func main() {
	// `console healthcheck` probes the local health route and exits. The
	// runtime image carries no shell and no curl, so the container's probe is
	// this binary, the shape every service here uses.
	runhttp.MaybeHealthcheck("CONSOLE_ADDR", defaultAddr)
	// A CONSOLE_LOG_LEVEL that is not a level stops the boot here, before
	// anything connects, through the same console.exit record as every other
	// start-up failure.
	const levelVar = "CONSOLE_LOG_LEVEL"
	logger, err := logging.Setup(os.Stdout, levelVar, runhttp.EnvTrimmed(levelVar))
	if err == nil {
		err = run(context.Background(), logger)
	}
	if err != nil {
		logger.Error("console.exit", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	boot, err := loadBootSettings()
	if err != nil {
		return err
	}
	cfg, err := loadConfig(ctx, logger)
	if err != nil {
		return err
	}
	handler, err := app.Build(cfg)
	if err != nil {
		return fmt.Errorf("build console: %w", err)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Run starts with a refresh while the listeners open. It cannot run
	// before them: the Exchange verifies the tenant lookup by fetching this
	// console's key directory. Until a hostname's first lookup succeeds it
	// answers 503, and a failure never stops the boot.
	go cfg.Tenants.Run(ctx)
	specs := []runhttp.ServerSpec{{Name: "console", Addr: runhttp.EnvOr("CONSOLE_ADDR", defaultAddr), Handler: handler}}
	status, err := statusListener(ctx, boot)
	if err != nil {
		return err
	}
	if status != nil {
		// The status listener names every tenant's hostname and login client,
		// so it is a listener of its own that the proxy does not forward.
		specs = append(specs, runhttp.ServerSpec{
			Name: "console-status", Addr: status.Addr().String(), Listener: status,
			Handler: app.StatusHandler(logger, cfg.Tenants),
		})
	}
	return runhttp.ServeGroup(ctx, logger, specs...)
}

// bootSettings are the settings run reads before the database, so a boot
// that lacks one stops before it connects to anything.
type bootSettings struct {
	// statusAddr is where the status listener listens, empty when it is off.
	statusAddr string
	// statusCert is the certificate the status listener serves.
	statusCert tls.Certificate
}

// loadBootSettings reads CONSOLE_STATUS_ADDR (default :8086) and, unless it is
// set to an empty value, which turns the status listener off, the certificate
// and key the files CONSOLE_STATUS_TLS_CERT_FILE and
// CONSOLE_STATUS_TLS_KEY_FILE hold: the listener serves TLS only.
func loadBootSettings() (bootSettings, error) {
	addr, set := os.LookupEnv("CONSOLE_STATUS_ADDR")
	if !set {
		addr = defaultStatusAddr
	}
	if addr = strings.TrimSpace(addr); addr == "" {
		return bootSettings{}, nil
	}
	cert, err := runhttp.EnvTLSCertificate("CONSOLE_STATUS_TLS_CERT_FILE", "CONSOLE_STATUS_TLS_KEY_FILE")
	if err != nil {
		return bootSettings{}, err
	}
	return bootSettings{statusAddr: addr, statusCert: cert}, nil
}

// statusListener binds the status listener of boot, serving TLS only. It is
// nil when the listener is off.
func statusListener(ctx context.Context, boot bootSettings) (net.Listener, error) {
	if boot.statusAddr == "" {
		return nil, nil
	}
	ln, err := runhttp.ListenTLS(ctx, boot.statusAddr, boot.statusCert)
	if err != nil {
		return nil, fmt.Errorf("console-status: %w", err)
	}
	return ln, nil
}

// loadConfig reads the deployment's settings and refuses a configuration that
// could not serve a publisher.
//
// Every refusal here is one a person would otherwise meet as a broken page: an
// unset signing key means no call to the Exchange can be verified, an unset
// session key means every sign-in is lost on the next restart. Stopping the
// boot costs a restart; the alternative costs a publisher's afternoon.
func loadConfig(ctx context.Context, logger *slog.Logger) (app.Config, error) {
	pool, err := db.Setup(ctx, db.SetupOptions{
		DSN:             runhttp.EnvOr("CONSOLE_DSN", ""),
		Migrations:      consoledb.Migrations,
		MigrationsDir:   consoledb.MigrationsDir,
		MigrationsTable: consoledb.MigrationsTable,
	}, logger)
	if err != nil {
		return app.Config{}, fmt.Errorf("db setup: %w", err)
	}
	if pool == nil {
		return app.Config{}, errors.New("CONSOLE_DSN is required")
	}
	exchangeURL, err := exchangeURLFromEnv()
	if err != nil {
		return app.Config{}, err
	}
	sessionKey, err := sessionKeyFromEnv()
	if err != nil {
		return app.Config{}, err
	}
	oidcCfg, err := oidcFromEnv()
	if err != nil {
		return app.Config{}, err
	}
	upstream, err := oidcup.New(ctx, oidcCfg)
	if err != nil {
		return app.Config{}, err
	}
	signingKey, err := signingKeyFromEnv()
	if err != nil {
		return app.Config{}, err
	}
	exchange, err := exchangeFromEnv(signingKey, exchangeURL)
	if err != nil {
		return app.Config{}, err
	}
	publicOrigin := publicOriginFromEnv()
	if publicOrigin == "" {
		// A sign-out is sent back here by the login provider, which needs the
		// absolute address; without it nobody could sign out.
		return app.Config{}, errors.New("CONSOLE_PUBLIC_ORIGIN is required")
	}
	// One SSRF-guarded client backs every outbound read of a publisher's own
	// site. The guard is SDK-owned; it is built once, here, and injected, so
	// this is the one place to look to see what posture the console reaches
	// the internet under.
	fetcher, err := pagefetch.New(
		pagefetch.NewClient(pagefetch.ClientOptions{
			Timeout: runhttp.EnvDuration("CONSOLE_FETCH_TIMEOUT", 10*time.Second),
		}),
		pagefetch.Limits{},
	)
	if err != nil {
		return app.Config{}, fmt.Errorf("page fetcher: %w", err)
	}
	detector, err := cdn.NewDetector(net.DefaultResolver,
		runhttp.EnvDuration("CONSOLE_DNS_TIMEOUT", 3*time.Second))
	if err != nil {
		return app.Config{}, fmt.Errorf("cdn detector: %w", err)
	}
	tenants, err := tenantsFromEnv(logger, oidcCfg, upstream, exchange, exchangeURL)
	if err != nil {
		return app.Config{}, err
	}
	return app.Config{
		Tenants:       tenants,
		Logger:        logger,
		Accounts:      repo.NewAccountRepo(sqlc.New(pool)),
		Upstream:      upstream,
		SessionKey:    sessionKey,
		SecureCookies: strings.HasPrefix(publicOrigin, "https://"),
		PublicOrigin:  publicOrigin,
		Exchange:      exchange,
		SigningKey:    signingKey,
		Deployment:    deploymentFromEnv(),
		Pages:         fetcher,
		Detector:      detectorAdapter{detector},
		DefaultRate:   runhttp.EnvOr("CONSOLE_DEFAULT_RATE", ""),
	}, nil
}

// sessionKeyFromEnv reads the 32-byte key the cookies are sealed under.
//
// Unlike the identity registry, there is no ephemeral fallback. That service's
// sealed cookies live for the length of one sign-up; these carry a working
// day's session, and generating a key per process would sign every publisher
// out on each deploy and on each replica they happened to reach.
func sessionKeyFromEnv() ([]byte, error) {
	raw := runhttp.EnvTrimmed("CONSOLE_SESSION_KEY")
	if raw == "" {
		return nil, errors.New("CONSOLE_SESSION_KEY is required: " +
			"a generated-per-process key would sign every publisher out on each restart " +
			"and on each replica they reached")
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("CONSOLE_SESSION_KEY is not base64: %w", err)
	}
	if len(key) != session.KeyLen {
		return nil, fmt.Errorf("CONSOLE_SESSION_KEY must decode to %d bytes, got %d",
			session.KeyLen, len(key))
	}
	return key, nil
}

// oidcFromEnv reads the current tenant's login-provider client settings.
func oidcFromEnv() (oidcup.Config, error) {
	clientID, err := runhttp.EnvOrFile("CONSOLE_OIDC_CLIENT_ID")
	if err != nil {
		return oidcup.Config{}, err
	}
	clientSecret, err := runhttp.EnvOrFile("CONSOLE_OIDC_CLIENT_SECRET")
	if err != nil {
		return oidcup.Config{}, err
	}
	issuer := runhttp.EnvTrimmed("CONSOLE_OIDC_ISSUER")
	redirect := runhttp.EnvTrimmed("CONSOLE_OIDC_REDIRECT_URL")
	switch {
	case issuer == "":
		return oidcup.Config{}, errors.New("CONSOLE_OIDC_ISSUER is required")
	case clientID == "":
		return oidcup.Config{}, errors.New("CONSOLE_OIDC_CLIENT_ID is required")
	case clientSecret == "":
		return oidcup.Config{}, errors.New("CONSOLE_OIDC_CLIENT_SECRET is required")
	case redirect == "":
		return oidcup.Config{}, errors.New("CONSOLE_OIDC_REDIRECT_URL is required")
	}
	return oidcup.Config{
		Issuer:       issuer,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirect,
		Scopes:       strings.Fields(runhttp.EnvOr("CONSOLE_OIDC_SCOPES", "openid profile email")),
	}, nil
}

// tenantsFromEnv builds the map of console hostnames: the current tenant from
// CONSOLE_PUBLIC_ORIGIN and its configured login client, and one tenant per
// file in CONSOLE_TENANT_CREDENTIALS_DIR (unset means the current tenant
// only). CONSOLE_TENANT_REFRESH is how often the map is refreshed. Every
// file-sourced client uses the configured issuer and scopes.
func tenantsFromEnv(
	logger *slog.Logger, oidcCfg oidcup.Config, upstream *oidcup.Zitadel, exchange *exchangeclient.Client,
	exchangeURL string,
) (*tenant.Map, error) {
	return tenant.New(tenant.Config{
		PublicOrigin:   publicOriginFromEnv(),
		Upstream:       upstream,
		ClientID:       oidcCfg.ClientID,
		ExchangeURL:    exchangeURL,
		CredentialsDir: runhttp.EnvTrimmed("CONSOLE_TENANT_CREDENTIALS_DIR"),
		Interval:       runhttp.EnvDuration("CONSOLE_TENANT_REFRESH", tenant.DefaultInterval),
		Lookup:         exchange.LookupTenant,
		NewUpstream: func(ctx context.Context, clientID, clientSecret, redirectURL string) (tenant.Upstream, error) {
			c := oidcCfg
			c.ClientID, c.ClientSecret, c.RedirectURL = clientID, clientSecret, redirectURL
			up, err := oidcup.New(ctx, c)
			if err != nil {
				return nil, err
			}
			return up, nil
		},
		Logger: logger,
	})
}

// signingKeyFromEnv reads the console's own Ed25519 key.
//
// One key, read once, used for two things that have to agree: signing every
// call to the Exchange, and publishing the public half at this console's key
// directory. Reading it twice, or configuring the two halves separately, is how
// a deployment ends up signing with a key its directory does not carry.
func signingKeyFromEnv() (ed25519.PrivateKey, error) {
	raw, err := runhttp.EnvFile("CONSOLE_SIGNING_KEY_FILE")
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("CONSOLE_SIGNING_KEY_FILE: is required: " +
			"every call to the Exchange is signed, and the Exchange verifies it against " +
			"the key this console publishes")
	}
	priv, err := pemkeys.ParseEd25519Private(raw)
	if err != nil {
		return nil, fmt.Errorf("CONSOLE_SIGNING_KEY_FILE: %w", err)
	}
	return priv, nil
}

// exchangeFromEnv builds the signed client the console calls the Exchange with.
func exchangeFromEnv(priv ed25519.PrivateKey, exchangeURL string) (*exchangeclient.Client, error) {
	directory, err := directoryOriginFromEnv()
	if err != nil {
		return nil, err
	}
	return exchangeclient.New(exchangeclient.Config{
		BaseURL:    exchangeURL,
		Directory:  directory,
		SigningKey: priv,
		Timeout:    runhttp.EnvDuration("CONSOLE_EXCHANGE_TIMEOUT", 15*time.Second),
	})
}

// exchangeURLFromEnv reads CONSOLE_EXCHANGE_URL, the Exchange the console signs
// its registration and read calls to, and refuses the boot unless it is an https
// origin (runhttp.EnvHTTPSOrigin). The console's client to the Exchange carries no
// address guard of its own, so an http value would send every signed call, with
// the publisher's details in it, in plaintext. A tenant's Exchange address takes
// its scheme and port from this origin, so it is https too.
func exchangeURLFromEnv() (string, error) {
	origin, err := runhttp.EnvHTTPSOrigin("CONSOLE_EXCHANGE_URL", "", "")
	if err != nil {
		return "", fmt.Errorf("%w: the console signs every call to the Exchange, "+
			"and they are never sent in plaintext", err)
	}
	return origin, nil
}

// publicOriginFromEnv is CONSOLE_PUBLIC_ORIGIN, the address a browser reaches
// this console at, and the one read of it: the sign-out address, the tenants'
// origin and the directory origin's default all take it from here.
func publicOriginFromEnv() string {
	return runhttp.EnvTrimmed("CONSOLE_PUBLIC_ORIGIN")
}

// directoryOriginFromEnv is the https origin the console names as its own key
// directory in every signature it sends: CONSOLE_DIRECTORY_ORIGIN, or
// CONSOLE_PUBLIC_ORIGIN when that is unset. The console serves its directory
// itself, so the origin must reach this console. The boot is refused when the
// value is not an https origin (runhttp.EnvHTTPSOrigin), because the Exchange
// refuses every signature that names anything else.
//
// It is a setting of its own, defaulting to the public origin, because the two
// can differ: the public origin is also the address a browser uses, which a
// deployment may serve over plain http on an internal network while the
// Exchange reaches the console's directory through a TLS proxy.
func directoryOriginFromEnv() (string, error) {
	return runhttp.EnvHTTPSOrigin("CONSOLE_DIRECTORY_ORIGIN", publicOriginFromEnv(), "CONSOLE_PUBLIC_ORIGIN")
}

// deploymentFromEnv reads what every generated file carries from this side.
// Which Exchange a file names is the request's tenant's, from the tenant
// lookup.
func deploymentFromEnv() setup.Deployment {
	return setup.Deployment{
		ContributorHost: runhttp.EnvOr("CONSOLE_CONTRIBUTOR_HOST", ""),
		SupportedProfiles: strings.Fields(runhttp.EnvOr(
			"CONSOLE_SUPPORTED_PROFILES", strings.Join(forawellknown.ExchangeProfiles(), " "))),
		EdgeReleaseRef: runhttp.EnvOr("CONSOLE_EDGE_RELEASE_REF", ""),
		EdgePackageDir: runhttp.EnvOr("CONSOLE_EDGE_PACKAGE_DIR", ""),
		SupportEmail:   runhttp.EnvTrimmed("CONSOLE_SUPPORT_EMAIL"),
	}
}

// detectorAdapter gives the detector the error-returning shape the pages
// depend on.
//
// The detector itself cannot fail: a lookup that answers nothing is a site
// behind no network it recognises, which is an answer. The port takes an error
// anyway, so that a deployment which resolves a site some other way -- a
// lookup service, a cached answer -- can report a failure rather than report
// "no network" and have a publisher told their CDN is unsupported.
type detectorAdapter struct{ inner *cdn.Detector }

func (d detectorAdapter) Detect(
	ctx context.Context, host string, hdr http.Header,
) (cdn.Detection, error) {
	return d.inner.Detect(ctx, host, hdr), nil
}
