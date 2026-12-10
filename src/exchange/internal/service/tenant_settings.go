package service

import (
	"context"
	"math/big"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TenantSettings resolves the terms and the welcome credit each seat publishes
// and enforces. Its fields are the Exchange's environment settings. A seat's
// own column wins; a NULL column takes the environment setting, and NULL is the
// only case that does. A seat's value that fails validation is never replaced
// by the environment's: Check reports it, and the seat map then makes that seat
// answer unavailable.
//
// The manifest and the Register gate both read a seat's terms here, so the
// terms a seat publishes and the terms it enforces cannot differ.
type TenantSettings struct {
	TermsURI    string
	TermsDigest string
	// AgentCredits is the environment's welcome credit, already parsed and
	// validated at boot.
	AgentCredits map[string]*big.Rat
	// LedgerCurrencies are the currencies this deployment bills in. A seat's
	// credit in any other currency is refused, as the environment's is.
	LedgerCurrencies []string
}

// tenantCreditsSetting names a seat's credit column in errors.
const tenantCreditsSetting = "the seat's default_agent_credits"

// Terms returns the terms document and digest seat t publishes and holds a
// registration to. Each column is resolved on its own; the resolved pair is
// validated where the seat's manifest is built.
func (s TenantSettings) Terms(t repo.Tenant) (uri, digest string) {
	uri, digest = s.TermsURI, s.TermsDigest
	if t.TermsURI != nil {
		uri = *t.TermsURI
	}
	if t.TermsDigest != nil {
		digest = *t.TermsDigest
	}
	return uri, digest
}

// Credits returns the welcome credit seat t grants at a first Register.
func (s TenantSettings) Credits(t repo.Tenant) (map[string]*big.Rat, error) {
	if t.DefaultAgentCredits == nil {
		return s.AgentCredits, nil
	}
	return parseAgentCreditObject(tenantCreditsSetting, t.DefaultAgentCredits, s.LedgerCurrencies)
}

// Check reports why seat t's own welcome credit cannot be used, or nil. It has
// the shape of a seat-map check. A seat's terms are checked where they are
// published: the seat map also builds the seat's manifest from the resolved
// pair, with the protocol's validation.
func (s TenantSettings) Check(_ context.Context, t repo.Tenant) error {
	_, err := s.Credits(t)
	return err
}

// tenantSettings is the service's view of TenantSettings: the environment
// values its configuration carries. The service publishes no terms document,
// so the URI is not needed here.
func (s *ExchangeService) tenantSettings() TenantSettings {
	return TenantSettings{
		TermsDigest:      s.cfg.TermsDigest,
		AgentCredits:     s.cfg.DefaultAgentCredits,
		LedgerCurrencies: s.cfg.LedgerCurrencies,
	}
}
