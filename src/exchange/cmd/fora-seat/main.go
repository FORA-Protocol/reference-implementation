// Command fora-seat sets up one seat of the deployment: it creates the seat,
// configures the shared deployment for it, checks it from outside and
// activates it. The host's seat setup script runs it as root with the seat
// directory mounted at SEAT_DIR. The run itself is seatsetup.Run, which
// documents the subcommands, their steps, the result line and the exit
// statuses.
//
//	fora-seat prepare --tenant <id> --domain <host> --console-hostname <host>
//	          --public-address <ip> [--public-address <ip>] [--broker-exchange-id <id>]
//	          [--allow-broker-relay] [--activate-new-agents]
//	          [--terms-uri <uri>] [--terms-digest <digest>] [--default-credits <json>]
//	fora-seat activate --tenant <id>
//	fora-seat suspend --tenant <id> --reason <text>
//	fora-seat resume --tenant <id> --reason <text>
//	fora-seat rotate --tenant <id> [--publish-only | --switch | --retire | --revoke <ref>]
//	fora-seat status --tenant <id>
//
// Configuration is environment only, read once at start:
//
//	EXCHANGE_DSN         Exchange database (the same value the server uses)
//	EXCHANGE_LOG_LEVEL   as for the server
//	SEAT_DIR             the seat directory (default /seats)
//	EXCHANGE_DOMAIN      the current seat's domain (the same value the server uses)
//	CONSOLE_OIDC_ISSUER  the publishers' issuer (the same value the console uses)
//	SEAT_LEGAL_PATH      the deployment's legal document path, set only when it serves shared terms
//	CONSOLE_STATUS_URL   the console's status route, https only (default https://console:8086/tenants)
//	CONSOLE_STATUS_CA_FILE the CA the status route's certificate chains to
//
// Every other check trusts the system's certificate roots, and SSL_CERT_FILE
// as Go reads it. The status route trusts CONSOLE_STATUS_CA_FILE alone.
package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/logging"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
)

func envFromOS() seatsetup.Env {
	return seatsetup.Env{
		DSN:            runhttp.EnvOr("EXCHANGE_DSN", ""),
		LogLevel:       runhttp.EnvTrimmed("EXCHANGE_LOG_LEVEL"),
		SeatDir:        runhttp.EnvOr("SEAT_DIR", "/seats"),
		ExchangeDomain: runhttp.EnvTrimmed("EXCHANGE_DOMAIN"),
		OIDCIssuer:     runhttp.EnvTrimmed("CONSOLE_OIDC_ISSUER"),
		LegalPath:      runhttp.EnvTrimmed("SEAT_LEGAL_PATH"),
		StatusURL:      runhttp.EnvOr("CONSOLE_STATUS_URL", "https://console:8086/tenants"),
		StatusCAFile:   runhttp.EnvTrimmed("CONSOLE_STATUS_CA_FILE"),
	}
}

func main() {
	env := envFromOS()
	// The process default logger, for the libraries that log through it. A
	// bad level is refused by the run itself, through its result line.
	_, _ = logging.Setup(os.Stderr, "EXCHANGE_LOG_LEVEL", env.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := seatsetup.Run(ctx, os.Args[1:], env, seatsetup.Deps{
		Resolver: net.DefaultResolver,
		HTTP:     &http.Client{},
		Clock:    clock.System{},
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
	})
	stop()
	os.Exit(code)
}
