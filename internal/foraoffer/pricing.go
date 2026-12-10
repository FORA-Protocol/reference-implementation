package foraoffer

import (
	"fmt"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
)

// PricingFromTerm projects the sold term's price onto discovery and preview
// offers. Missing unit_cost falls back to rate; empty money means zero.
// Optional metering stays absent unless the term explicitly declares it.
//
// The estimate follows the pinned protocol's Offer.pricing rule: an estimate
// the publisher states, on the term's own pricing or once for the resource on
// ResourceEntry.estimated_quantity, is carried onto the offer, the term's own
// taking precedence. resourceEstimate is that resource-level value, passed by
// value so the offer never aliases the caller's copy. The resource's estimate
// reaches only a metered (PER_UNIT) offer, the case the rule describes: the
// purchase charge multiplies by whatever estimate an offer states, so putting
// it on a FLAT or FREE offer would change that offer's charge. An estimate of
// zero or less is never carried, from either source: a metered offer that
// states one must state it positive (offer.metered.estimate_positive), so such
// a value states none.
func PricingFromTerm(term *forav1.LicenseTerm, resourceEstimate int32) (*forav1.Pricing, error) {
	p := term.GetPricing()
	if p == nil {
		return nil, fmt.Errorf("term carries no pricing")
	}
	rate, err := normalizeMoney(p.GetRate())
	if err != nil {
		return nil, fmt.Errorf("rate: %w", err)
	}
	unitCost := rate
	if p.UnitCost != nil {
		unitCost, err = normalizeMoney(p.GetUnitCost())
		if err != nil {
			return nil, fmt.Errorf("unit_cost: %w", err)
		}
	}
	unit := p.GetUnit()
	pricing := &forav1.Pricing{
		Model: p.GetModel(), Rate: rate, Currency: p.GetCurrency(),
		UnitCost: &unitCost, Unit: &unit,
	}
	if qty := offerEstimate(p, resourceEstimate); qty > 0 {
		pricing.EstimatedQuantity = &qty
	}
	if p.Metering != nil {
		pricing.Metering = p.GetMetering().Enum()
	}
	return pricing, nil
}

// offerEstimate picks the estimate an offer for this price carries: the term's
// own when it is positive, else, for a metered price only, the resource's.
// The caller carries the result only when it is positive.
func offerEstimate(p *forav1.Pricing, resourceEstimate int32) int32 {
	if own := p.GetEstimatedQuantity(); own > 0 {
		return own
	}
	if p.GetModel() == forav1.PricingModel_PRICING_MODEL_PER_UNIT {
		return resourceEstimate
	}
	return 0
}

func normalizeMoney(raw string) (string, error) {
	if raw == "" {
		return "0", nil
	}
	value, err := helpers.ParseMoney(raw)
	if err != nil {
		return "", err
	}
	return helpers.FormatMoney(value)
}
