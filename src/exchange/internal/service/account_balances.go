package service

import (
	"context"
	"errors"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/money"
)

// accountBalances builds GetAccountStatusResponse.balances: the available
// balance in every currency this deployment bills in, in configured order.
//
// An empty list means "not reported", never zero, so an error must never
// shrink the list silently. The rules are:
//   - an adapter that keeps no balance (the free tier) reports nothing;
//   - a currency in which this account has no ledger account (a currency added
//     after the agent registered) is left out with a warning, and the others
//     are still reported;
//   - any other error fails the whole RPC, so an outage is never reported as
//     an empty or partial list.
func (s *ExchangeService) accountBalances(
	ctx context.Context, seat billing.Seat, billingRef string,
) ([]*forav1.Cost, error) {
	out := make([]*forav1.Cost, 0, len(s.cfg.LedgerCurrencies))
	for _, currency := range s.cfg.LedgerCurrencies {
		amt, err := s.billing.AvailableBalance(ctx, seat, billingRef, currency)
		switch {
		case errors.Is(err, billing.ErrBalanceNotReported):
			return nil, nil
		case errors.Is(err, billing.ErrNoLedgerAccount):
			reqctx.FromContext(ctx).WarnContext(ctx, "account has no ledger account in a billed currency",
				"billing_ref", billingRef, "currency", currency)
			continue
		case err != nil:
			return nil, exchange.Wrap(billingErrorKind(err), err, "read available balance in "+currency)
		}
		wire, err := wireAmount(amt)
		if err != nil {
			return nil, exchange.Wrap(exchange.KindInternal, err, "render available balance in "+currency)
		}
		out = append(out, &forav1.Cost{Amount: wire, Currency: amt.Currency})
	}
	return out, nil
}

// wireAmount renders an amount as the canonical wire decimal, exactly. It goes
// through money.MinorUnits, which rejects a value finer than the asset scale,
// because rendering the rational directly would round it.
func wireAmount(amt billing.Amount) (string, error) {
	minor, err := money.MinorUnits(amt.Value)
	if err != nil {
		return "", err
	}
	return money.WireString(minor)
}

// GetAccountStatus reports the calling agent's account state (ADR-021). It
// resolves identity from the verified request signature the same way Register
// does, reads the agent's registration on the seat the request selected, and
// returns {billing_ref, active, terms_digest, balances}. An identity with no
// registration on this seat is not registered for paid content here and
// surfaces NotFound; an account that
// exists but is switched off is active=false, never NotFound.
//
// terms_digest is the read side of the acceptance this Exchange recorded at
// registration. The protocol requires an Exchange holding one to return it, and
// gives absence exactly one meaning: no acceptance is recorded. Two situations
// produce that — this Exchange publishes no digest, so nothing was ever accepted,
// or the account predates the one it publishes now. Withholding a digest we hold
// would make the field say something untrue, so the stored column is returned
// whatever it holds and nothing is ever synthesised into it.
//
// The value is what was ACCEPTED, never what is published now. The two diverge
// the moment the operator revises its terms, and that divergence is the point: an
// agent compares this against a freshly fetched manifest digest to discover the
// terms moved under an account it already holds. A repeat Register will not tell
// it — a repeat is answered from the stored record and runs no gate.
//
// The contract also carries a message rule joining the digest to the account
// handle it hangs on: terms_digest may be present only when billing_ref is. This
// method satisfies it structurally rather than by a branch — the empty-ref case
// above has already returned NotFound, so every response that reaches the return
// below carries a billing_ref. The same holds for balances, which the contract
// also allows only beside a billing_ref. An inactive account still reports its
// balances: switching an account off does not change what it holds.
func (s *ExchangeService) GetAccountStatus(
	ctx context.Context,
	_ *forav1.GetAccountStatusRequest,
) (*forav1.GetAccountStatusResponse, error) {
	agent, err := s.resolveAccountAgent(ctx, "read its own account status")
	if err != nil {
		return nil, err
	}
	reg := agent.Registration
	if reg == nil {
		// No registration on this seat means the identity was never registered
		// for paid content here, whatever it holds on another seat. That is
		// NotFound, distinct from a registered-but-inactive account (handled
		// below), which is a real account reporting active=false.
		return nil, exchange.Newf(exchange.KindNotFound,
			"agent has no account on this exchange: not registered for paid content yet")
	}
	active, err := s.sor.IsActive(ctx, reg.BillingRef)
	if err != nil {
		// sorErrorKind maps sor.ErrAccountNotFound → KindNotFound defensively: once
		// the seat holds a registration the SoR should know the account, so a
		// not-found here can only be a store inconsistency, never a normal inactive
		// account. Surfacing NotFound (not a panic or a false "inactive") keeps the
		// two states honestly distinct.
		return nil, exchange.Wrap(sorErrorKind(err), err, "read account status")
	}
	tenant, serr := selectedTenant(ctx)
	if serr != nil {
		return nil, serr
	}
	seat, serr := ledgerSeat(tenant)
	if serr != nil {
		return nil, serr
	}
	balances, err := s.accountBalances(ctx, seat, reg.BillingRef)
	if err != nil {
		return nil, err
	}
	return &forav1.GetAccountStatusResponse{
		Ver:         helpers.ProtocolVersion,
		BillingRef:  reg.BillingRef,
		Active:      active,
		TermsDigest: reg.AcceptedTermsDigest,
		Balances:    balances,
	}, nil
}
