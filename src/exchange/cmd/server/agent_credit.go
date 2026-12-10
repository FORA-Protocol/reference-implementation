package main

import (
	"log/slog"
	"math/big"
	"sort"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/money"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// envDefaultAgentCredit is the welcome credit a newly registered agent receives
// at its first Register on a seat whose own default_agent_credits column is
// NULL. There is no admin RPC: the Exchange parses this variable once at boot
// and keeps the result in ExchangeConfig.DefaultAgentCredits, so unset (or
// empty) means no grant, and changing or removing the variable takes effect at
// the next restart.
//
// The value is a per-currency map, written as comma-separated CODE=AMOUNT pairs:
// "EUR=50,USD=50". A currency the deployment does not bill in fails boot, and a
// currency the deployment bills in but the map omits simply gets no grant.
const envDefaultAgentCredit = "EXCHANGE_DEFAULT_AGENT_CREDIT"

// loadDefaultAgentCredits reads and parses EXCHANGE_DEFAULT_AGENT_CREDIT and
// logs the result, so every boot states the welcome credit it will grant. A
// malformed value is returned as an error, which fails boot.
func loadDefaultAgentCredits(logger *slog.Logger, ledgerCurrencies []string) (map[string]*big.Rat, error) {
	credits, err := parseDefaultAgentCredits(runhttp.EnvOr(envDefaultAgentCredit, ""), ledgerCurrencies)
	if err != nil {
		return nil, err
	}
	logger.Info("default agent credits configured", "default_agent_credits", renderCredits(credits))
	return credits, nil
}

// parseDefaultAgentCredits parses EXCHANGE_DEFAULT_AGENT_CREDIT into a map of
// amounts by ISO 4217 alpha code. The rules are service.ParseAgentCredits',
// which a seat's own default_agent_credits is held to as well. An empty value is
// an empty map, which disables the grant.
func parseDefaultAgentCredits(raw string, ledgerCurrencies []string) (map[string]*big.Rat, error) {
	return service.ParseAgentCredits(envDefaultAgentCredit, raw, ledgerCurrencies)
}

// renderCredits formats a credits map for the boot log in a stable order, so
// two boots with the same configuration print the same line. An empty map
// renders as the empty string: no grant.
func renderCredits(credits map[string]*big.Rat) string {
	currencies := make([]string, 0, len(credits))
	for currency := range credits {
		currencies = append(currencies, currency)
	}
	sort.Strings(currencies)
	parts := make([]string, 0, len(currencies))
	for _, currency := range currencies {
		parts = append(parts, currency+"="+money.DecimalString(credits[currency]))
	}
	return strings.Join(parts, ",")
}
