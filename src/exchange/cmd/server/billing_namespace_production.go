//go:build !e2e

package main

import (
	"fmt"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
)

// billingIDNamespace in a production build: ids carry no process prefix, so
// each id is the seat's ledger namespace and then the business id. A set
// EXCHANGE_BILLING_TB_ID_NAMESPACE is refused, not ignored. An operator who sets
// it expects that prefix in front of every seat namespace, and a production
// Exchange that silently left it out would share its platform and revenue
// accounts with any other Exchange on the same cluster whose seats share a
// namespace.
func billingIDNamespace() (string, error) {
	if runhttp.EnvOr(billingIDNamespaceEnv, "") != "" {
		return "", fmt.Errorf("billing: %s is read only by e2e builds; a production Exchange "+
			"derives unsalted ledger ids, so unset it", billingIDNamespaceEnv)
	}
	return "", nil
}
