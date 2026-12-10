package exchangeclient

import (
	"context"
	"errors"
	"fmt"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// LookupTenant asks the Exchange which tenant serves the console hostname, at
// the configured base URL whatever tenant ctx carries. An answer that no tenant has the hostname is
// returned as an error wrapping tenant.ErrNotFound, so the caller can tell it
// from a failed call.
func (c *Client) LookupTenant(ctx context.Context, consoleHostname string) (consoleapi.Tenant, error) {
	var out consoleapi.Tenant
	err := c.post(ctx, c.base+consoleapi.PathTenantLookup,
		consoleapi.TenantLookupRequest{ConsoleHostname: consoleHostname}, &out)
	var xe *Error
	if errors.As(err, &xe) && xe.Kind == consoleapi.ErrorKindNotFound {
		return consoleapi.Tenant{}, fmt.Errorf("%w: %s", tenant.ErrNotFound, consoleHostname)
	}
	return out, err
}
