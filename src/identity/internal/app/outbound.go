package app

import (
	"fmt"
	"net/http"

	"github.com/FORA-Protocol/protocol/sdk/go/connect"
	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/dirready"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/exchpolicy"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/exchreg"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/signup"
)

// outboundPosture is what every leg this service dials shares: the one guarded
// client, the one endpoint resolver, the deployment's Exchange policy, and the
// registration-requirements reader built from the guarded client and that policy.
type outboundPosture struct {
	guarded   *http.Client
	endpoints connect.EndpointResolver
	allow     *exchpolicy.Allowlist
	// requirements reads what one Exchange asks of a registration.
	requirements *exchreg.Reader
}

// buildOutboundPosture assembles what this service's outbound legs share, and
// fails the boot on a policy it cannot parse.
func buildOutboundPosture(cfg Config, clk clock.Clock) (outboundPosture, error) {
	guarded := resolvers.NewGuardedClientFromEnv()
	guarded.Transport = reqctx.Transport(guarded.Transport)

	// The deployment's Exchange policy. Parsed here so a malformed entry stops the
	// boot.
	allow, err := exchpolicy.New(cfg.MCP.ExchangeAllowlist)
	if err != nil {
		return outboundPosture{}, fmt.Errorf("app: %w", err)
	}
	cfg.Logger.Info("identity.mcp.exchange_policy",
		"allowlist", allow.Domains(), "permits_any", allow.Empty())

	endpoints := exchpolicy.NewPermittedEndpoints(allow,
		resolvers.NewWellKnownEndpointResolver(resolvers.WellKnownOptions{
			HTTP: guarded,
			Now:  clk.Now,
		}))
	requirements, err := exchreg.New(exchreg.Config{
		Fetch:   guarded,
		Timeout: cfg.MCP.CallTimeout,
		Allow:   allow.Permits,
	})
	if err != nil {
		return outboundPosture{}, fmt.Errorf("app: exchange registration requirements: %w", err)
	}
	return outboundPosture{
		guarded:      guarded,
		endpoints:    endpoints,
		allow:        allow,
		requirements: requirements,
	}, nil
}

// The address check satisfies sign-up's port.
var _ signup.AddressAwaiter = (*dirready.Checker)(nil)

// buildAddressCheck builds sign-up's address check (dirready) over the shared
// guarded client.
func buildAddressCheck(posture outboundPosture, clk clock.Clock) (*dirready.Checker, error) {
	check, err := dirready.New(dirready.Config{Client: posture.guarded, Clock: clk})
	if err != nil {
		return nil, fmt.Errorf("app: agent address check: %w", err)
	}
	return check, nil
}
