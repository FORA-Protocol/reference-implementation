package main

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/agentid"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/bootfixture"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/denomination"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// bootSettings are what run() resolves from the environment before anything
// connects. The Exchange server's environment reads belong in this file; a
// forbidigo rule in .golangci.yml refuses them in the rest of this package,
// except in the files its exclusion list still names.
type bootSettings struct {
	registration registrationConfig
	// fixture is nil when EXCHANGE_BOOT_FIXTURE_FILE is unset.
	fixture *service.BootPlan
	// seatAddress is the seat EXCHANGE_DOMAIN names and the origin it is served
	// from.
	seatAddress seatAddress
	// seat is what every one-time step resolves the current seat from.
	seat service.CurrentTenantSettings
	// consoleOrigin is the https origin of the console's key directory; "" when
	// the deployment runs no console.
	consoleOrigin string
	// broker is the Broker's key directory.
	broker brokerDirectory
}

// seatAddress is the seat EXCHANGE_DOMAIN names and the origin it advertises
// as its RPC endpoint, EXCHANGE_PUBLIC_ORIGIN (default https://<domain>).
type seatAddress struct {
	domain, origin string
}

// brokerDirectory is the Broker's key directory: the https origin of
// EXCHANGE_BROKER_WELLKNOWN_URL, which a relayed signature's Signature-Agent
// names, and its canonical host, which the service compares a relay against.
// Both come from the one setting, so the Broker whose revocation list the
// transport trusts and the Broker whose relays the service authorizes are one
// party.
type brokerDirectory struct {
	origin, host string
}

// errBrokerWellKnownURLRequired refuses a boot with no
// EXCHANGE_BROKER_WELLKNOWN_URL. Without a revocation authority ahead of the
// per-agent path, a key the Broker revoked would keep verifying for as long as
// some later delegate still resolves it.
var errBrokerWellKnownURLRequired = errors.New("EXCHANGE_BROKER_WELLKNOWN_URL is required: refusing to boot " +
	"without a revocation authority ahead of the per-agent well-known path " +
	"(a revoked key would otherwise keep verifying)")

func loadBootSettings(logger *slog.Logger) (bootSettings, error) {
	registration, err := loadRegistrationConfig(logger)
	if err != nil {
		return bootSettings{}, err
	}
	fixture, err := loadBootFixture(logger)
	if err != nil {
		return bootSettings{}, err
	}
	address, err := seatAddressFromEnv()
	if err != nil {
		return bootSettings{}, err
	}
	consoleOrigin, err := consoleDirectoryOrigin()
	if err != nil {
		return bootSettings{}, err
	}
	broker, err := brokerDirectoryFromEnv()
	if err != nil {
		return bootSettings{}, err
	}
	seat, err := currentTenantSettings(address.domain, consoleOrigin)
	if err != nil {
		return bootSettings{}, err
	}
	return bootSettings{
		registration:  registration,
		fixture:       fixture,
		seatAddress:   address,
		seat:          seat,
		consoleOrigin: consoleOrigin,
		broker:        broker,
	}, nil
}

// loadBootFixture reads and plans the boot fixture EXCHANGE_BOOT_FIXTURE_FILE
// names (ADR-029). Unset, there is no fixture, and a deployment that creates
// its rows another way boots as before. A fixture that cannot be read, or that
// registration's rules refuse, stops the boot.
func loadBootFixture(logger *slog.Logger) (*service.BootPlan, error) {
	path := runhttp.EnvTrimmed("EXCHANGE_BOOT_FIXTURE_FILE")
	if path == "" {
		logger.Info("boot fixture: none configured")
		return nil, nil
	}
	f, err := bootfixture.Load(path)
	if err != nil {
		return nil, fmt.Errorf("EXCHANGE_BOOT_FIXTURE_FILE %s: %w", path, err)
	}
	plan, err := service.PlanBootFixture(f, denomination.FromEnv())
	if err != nil {
		return nil, fmt.Errorf("EXCHANGE_BOOT_FIXTURE_FILE %s: %w", path, err)
	}
	logger.Info("boot fixture loaded",
		"path", path, "sha256", plan.SHA256, "seats", len(plan.Seats), "publishers", len(plan.Publishers))
	return &plan, nil
}

// seatAddressFromEnv reads EXCHANGE_DOMAIN (default exchange.fora.local) and
// EXCHANGE_PUBLIC_ORIGIN (default https://<EXCHANGE_DOMAIN>). The origin, as
// set or as defaulted, is refused unless it is an https origin: a Broker's
// health pass refuses any other health endpoint this Exchange would publish.
func seatAddressFromEnv() (seatAddress, error) {
	domain := cmp.Or(runhttp.EnvTrimmed("EXCHANGE_DOMAIN"), "exchange.fora.local")
	origin, err := runhttp.EnvHTTPSOrigin("EXCHANGE_PUBLIC_ORIGIN", "https://"+domain, "https://EXCHANGE_DOMAIN")
	if err != nil {
		return seatAddress{}, err
	}
	return seatAddress{domain: domain, origin: origin}, nil
}

// consoleDirectoryOrigin is the https origin of the console's key directory,
// from EXCHANGE_CONSOLE_WELLKNOWN_URL; "" with no error when the setting is
// unset. A URL that is not https, carries credentials or names no origin could
// match no console signature, and is refused by name, never by value.
func consoleDirectoryOrigin() (string, error) {
	raw := runhttp.EnvTrimmed("EXCHANGE_CONSOLE_WELLKNOWN_URL")
	if raw == "" {
		return "", nil
	}
	return runhttp.HTTPSOriginOfSetting("EXCHANGE_CONSOLE_WELLKNOWN_URL", raw)
}

// brokerDirectoryFromEnv reads EXCHANGE_BROKER_WELLKNOWN_URL, which is
// required (errBrokerWellKnownURLRequired). A URL that is not https, carries
// credentials or names no host is refused by name, never by value: a Broker
// named by an http URL could never match a Signature-Agent member, which the
// profile admits only as an https origin.
func brokerDirectoryFromEnv() (brokerDirectory, error) {
	raw := runhttp.EnvTrimmed("EXCHANGE_BROKER_WELLKNOWN_URL")
	if raw == "" {
		return brokerDirectory{}, errBrokerWellKnownURLRequired
	}
	origin, err := runhttp.HTTPSOriginOfSetting("EXCHANGE_BROKER_WELLKNOWN_URL", raw)
	if err != nil {
		return brokerDirectory{}, err
	}
	host, err := originHost("EXCHANGE_BROKER_WELLKNOWN_URL", origin)
	if err != nil {
		return brokerDirectory{}, err
	}
	return brokerDirectory{origin: origin, host: host}, nil
}

// currentTenantSettings are the settings every one-time step resolves the
// current seat from. The console hostname is the host of consoleOrigin, the
// console directory's origin; empty when there is none.
func currentTenantSettings(domain, consoleOrigin string) (service.CurrentTenantSettings, error) {
	settings := service.CurrentTenantSettings{
		ExchangeDomain: domain,
		DefaultTenant:  runhttp.EnvTrimmed("EXCHANGE_DEFAULT_TENANT"),
	}
	if consoleOrigin == "" {
		return settings, nil
	}
	host, err := originHost("EXCHANGE_CONSOLE_WELLKNOWN_URL", consoleOrigin)
	if err != nil {
		return service.CurrentTenantSettings{}, err
	}
	settings.ConsoleHostname = host
	return settings, nil
}

// originHost is the canonical host of a checked https origin read from the
// setting named setting (agentid.FromDirectory), refused by the setting's name.
func originHost(setting, origin string) (string, error) {
	host, err := agentid.FromDirectory(origin)
	if err != nil {
		return "", fmt.Errorf("%s does not name a host", setting)
	}
	return host, nil
}
