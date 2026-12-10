// Command capture-proxy records every request the e2e stack's services send the
// Broker, the Exchanges and the other parties the stack names, with its bytes, and
// forwards each one unchanged (ADR-028 D8 H12).
//
// Several obligations are about what one party sends another: the fan-out query
// the Broker sends each Exchange, the sub-request it relays a purchase in, the
// Register the identity service sends an Exchange as the agent. None of that is
// in any answer a test can read, so the stack records it on the way.
//
// How a request reaches it. The services resolve those parties' names to the
// stack's TLS endpoint, the tls-front service, through their hosts file (compose
// extra_hosts) or the wildcard-DNS sidecar. The front is a Caddy that terminates
// TLS under certificates issued over ACME, as a deployment's Caddy does, and
// forwards each request here over plain http, on the listener for the port the
// party serves on, with the Host the client sent. It names the client's scheme
// and address in X-Forwarded-Proto and X-Forwarded-For, as in front of a
// deployment. This proxy resolves the Host through the network's own DNS, which
// still names the real service, and forwards the request there on the port it
// arrived on. No service is configured with a different address and none knows
// the proxy exists: the request a service sends, the URL its signature covers
// and the Host it names are the ones it would send without the proxy.
//
// CAPTURE_ZONES names the service behind each wildcard zone, because the
// network's DNS cannot. CAPTURE_FRONT_ADDRESS is the front's address: the
// forwarding headers are taken from it alone, and a request from any other
// address is refused, so a record never names a scheme or a caller the front did
// not report.
//
// What it changes. Nothing a party reads: the method, the request target, the
// Host, every end-to-end header (the front's forwarding headers included) and the
// body bytes reach the service exactly as they arrived, and the answer goes back
// exactly as the service gave it. Two things differ at the HTTP framing level, as
// at any HTTP intermediary: the hop-by-hop headers (RFC 9110 section 7.6.1)
// belong to each connection, and a chunked request body goes on with a
// Content-Length instead, because the proxy reads the body whole to record it.
// When the service cannot be reached, the front's connection is closed with no
// answer, so the client gets what the front answers for a party that is down,
// never an answer this proxy made up.
//
// One thing a test can change: while it holds a fault armed on the control
// listener (faults.go), a request the fault names is recorded and then dropped
// the same way, as if its party could not be reached. A fault can instead hold
// one of the requests it names: the Nth is kept for a set time, closed without
// an answer if its caller gives up first, and forwarded once the time is up, as
// to a party that answers late. A fault names one party, one kind of request
// and one header value, and the test disarms it when its block ends.
//
// What it records, for each request: the scheme the client used, the Host it was
// sent to, the client's address and the names the network's DNS gives that
// address, the method, the request target, every header, the body bytes, for a
// FORA RPC the request message decoded from those bytes, and whether a fault
// dropped or held it. The harness reads the record on the control listener (see
// control.go). The record lives in this process's memory, bounded, oldest first
// out.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
)

const (
	controlAddrEnv     = "CAPTURE_CONTROL_ADDR"
	defaultControlAddr = ":9090"
	portsEnv           = "CAPTURE_PORTS"
	// The TLS front's address, the one caller whose forwarding headers are
	// taken, and the zone table described in routes.go.
	frontEnv = "CAPTURE_FRONT_ADDRESS"
	zonesEnv = "CAPTURE_ZONES"
)

func main() {
	runhttp.MaybeHealthcheck(controlAddrEnv, defaultControlAddr)
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	specs, err := build(clock.System{}, logger, settingsFromEnv(), listenOnPort)
	if err != nil {
		logger.Error("capture-proxy.exit", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = runhttp.ServeGroup(ctx, logger, specs...)
	stop() // explicit (not deferred) so it runs before a non-zero os.Exit
	if err != nil {
		logger.Error("capture-proxy.exit", "err", err)
		os.Exit(1)
	}
}

// settings is the proxy's configuration, read from the environment once.
type settings struct {
	ports       string
	controlAddr string
	front       string
	zones       string
}

func settingsFromEnv() settings {
	return settings{
		ports:       os.Getenv(portsEnv),
		controlAddr: runhttp.EnvOr(controlAddrEnv, defaultControlAddr),
		front:       os.Getenv(frontEnv),
		zones:       os.Getenv(zonesEnv),
	}
}

// listenFunc binds the forwarding listener for one port. main binds the port
// itself (listenOnPort); a test passes one that binds a port the system picks.
type listenFunc func(port string) (net.Listener, error)

func listenOnPort(port string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+port)
}

// build assembles the control listener and one forwarding listener per port,
// each bound through listen once the configuration has been read whole.
func build(clk clock.Clock, logger *slog.Logger, cfg settings, listen listenFunc) ([]runhttp.ServerSpec, error) {
	ports, err := parsePorts(cfg.ports)
	if err != nil {
		return nil, err
	}
	table, err := parseRoutes(cfg.zones)
	if err != nil {
		return nil, err
	}
	front, err := parseFront(cfg.front)
	if err != nil {
		return nil, err
	}
	self, err := ownAddresses()
	if err != nil {
		return nil, err
	}
	book := newStore(clk, maxRecords, maxRecordBytes)
	armed := newFaults()
	deps := shared{
		logger: logger, routes: table, front: front, book: book, faults: armed,
		callers: newCallerNames(clk), parties: upstreamTransport(self),
	}
	specs := []runhttp.ServerSpec{{
		Name: "capture-control", Addr: cfg.controlAddr, Handler: controlHandler(book, armed),
	}}
	for _, port := range ports {
		ln, err := listen(port)
		if err != nil {
			closeAll(specs)
			return nil, fmt.Errorf("listen on %s: %w", port, err)
		}
		specs = append(specs, runhttp.ServerSpec{
			Name:     "capture-" + port,
			Addr:     ":" + port,
			Handler:  newForwarder(port, deps),
			Listener: ln,
		})
	}
	return specs, nil
}

// closeAll releases the listeners already bound when a later one fails.
func closeAll(specs []runhttp.ServerSpec) {
	for _, spec := range specs {
		if spec.Listener != nil {
			_ = spec.Listener.Close()
		}
	}
}

// parseFront reads the TLS front's address: the one caller whose requests are
// forwarded and whose forwarding headers are taken. The shared trusted-peer rule
// compares a caller's address with it as text after removing the text "::ffff:"
// (peerAddress), so a front written any other way than its canonical form, or
// one starting with that text (a mapped or an IPv4-translated address), or one
// with a zone, could match no caller. It is refused at start, as the edges and
// the sites service refuse it.
func parseFront(raw string) (string, error) {
	front := strings.TrimSpace(raw)
	ip, err := netip.ParseAddr(front)
	if err != nil {
		return "", fmt.Errorf("%s: %q is not an address: the TLS front's is required", frontEnv, raw)
	}
	if strings.HasPrefix(front, "::ffff:") || ip.Zone() != "" || ip.String() != front {
		return "", fmt.Errorf("%s: %q would match no caller: write its canonical, unmapped address", frontEnv, raw)
	}
	return front, nil
}

// parsePorts reads the comma-separated list of ports the parties listen on.
func parsePorts(list string) ([]string, error) {
	var ports []string
	for _, raw := range strings.Split(list, ",") {
		port := strings.TrimSpace(raw)
		if port == "" {
			continue
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%s: %q is not a port", portsEnv, port)
		}
		ports = append(ports, port)
	}
	if len(ports) == 0 {
		return nil, errors.New(portsEnv + " names no port to forward")
	}
	return ports, nil
}
