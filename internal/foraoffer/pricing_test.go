package foraoffer_test

import (
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraoffer"
	"google.golang.org/protobuf/proto"
)

func TestPricingFromTerm(t *testing.T) {
	zero := "0"
	for _, tc := range []struct {
		name         string
		input        *forav1.Pricing
		rate, charge string
	}{
		{"free", &forav1.Pricing{Model: forav1.PricingModel_PRICING_MODEL_FREE}, "0", "0"},
		{"rate fallback", &forav1.Pricing{Rate: "0.05"}, "0.05", "0.05"},
		{"explicit free charge", &forav1.Pricing{Rate: "0.05", UnitCost: &zero}, "0.05", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := proto.Clone(tc.input)
			got, err := foraoffer.PricingFromTerm(&forav1.LicenseTerm{Pricing: tc.input}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got.Rate != tc.rate || got.UnitCost == nil || got.GetUnitCost() != tc.charge || got.Unit == nil ||
				got.GetUnit() != "" ||
				got.Metering != nil {
				t.Fatalf("unexpected offer pricing: %v", got)
			}
			if !proto.Equal(before, tc.input) {
				t.Fatal("input pricing changed")
			}
		})
	}
	for _, p := range []*forav1.Pricing{nil, {Rate: "invalid"}, {Rate: "0.05", UnitCost: proto.String("invalid")}} {
		if _, err := foraoffer.PricingFromTerm(&forav1.LicenseTerm{Pricing: p}, 0); err == nil {
			t.Fatalf("accepted invalid pricing: %v", p)
		}
	}
}

func TestPricingFromTermPreservesMeteringAndQuantity(t *testing.T) {
	input := &forav1.Pricing{
		Model: forav1.PricingModel_PRICING_MODEL_PER_UNIT, Rate: "0.05", Currency: "EUR",
		Unit: proto.String("article"), EstimatedQuantity: proto.Int32(3),
		Metering: forav1.PricingMetering_PRICING_METERING_NONE.Enum(),
	}
	got, err := foraoffer.PricingFromTerm(&forav1.LicenseTerm{Pricing: input}, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := proto.Clone(input).(*forav1.Pricing)
	want.UnitCost = proto.String("0.05")
	if !proto.Equal(got, want) {
		t.Fatalf("pricing = %v, want %v", got, want)
	}
	*got.Unit = "changed"
	*got.EstimatedQuantity = 4
	*got.Metering = forav1.PricingMetering_PRICING_METERING_ONLINE
	if input.GetUnit() != "article" || input.GetEstimatedQuantity() != 3 ||
		input.GetMetering() != forav1.PricingMetering_PRICING_METERING_NONE {
		t.Fatal("output aliases the term's pricing")
	}
}

// TestPricingFromTermCarriesTheEstimateTheOfferRuleNames pins which estimate an
// offer carries under the pinned protocol's Offer.pricing rule: the term's own
// when it is positive; else, for a metered (PER_UNIT) term, the resource's when
// it is positive; else none. The resource's estimate never reaches a FLAT or
// FREE offer, and no estimate of zero or less is ever carried. The term's own
// estimate is the publisher's statement and is carried whatever the model.
func TestPricingFromTermCarriesTheEstimateTheOfferRuleNames(t *testing.T) {
	perUnit := forav1.PricingModel_PRICING_MODEL_PER_UNIT
	flat := forav1.PricingModel_PRICING_MODEL_FLAT
	free := forav1.PricingModel_PRICING_MODEL_FREE
	for _, tc := range []struct {
		name     string
		model    forav1.PricingModel
		term     *int32 // the term's own estimate; nil states none
		resource int32
		want     int32 // 0: the offer states no estimate
	}{
		{"metered, the resource states one", perUnit, nil, 7, 7},
		{"metered, the term's own wins", perUnit, proto.Int32(3), 7, 3},
		{"metered, a zero term estimate falls back", perUnit, proto.Int32(0), 7, 7},
		{"metered, a negative term estimate falls back", perUnit, proto.Int32(-2), 7, 7},
		{"metered, a zero resource estimate states none", perUnit, nil, 0, 0},
		{"metered, a negative resource estimate states none", perUnit, nil, -1, 0},
		{"metered, neither states one", perUnit, proto.Int32(0), 0, 0},
		{"flat, the resource's is not carried", flat, nil, 7, 0},
		{"flat, the term's own is carried", flat, proto.Int32(3), 7, 3},
		{"free, the resource's is not carried", free, nil, 7, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &forav1.Pricing{Model: tc.model, Rate: "0.25", EstimatedQuantity: tc.term}
			switch tc.model {
			case perUnit:
				p.Unit = proto.String("accesses")
			case free:
				p.Rate = "0"
			}
			got, err := foraoffer.PricingFromTerm(&forav1.LicenseTerm{Pricing: p}, tc.resource)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if got.EstimatedQuantity != nil {
					t.Fatalf("the offer states an estimate of %d, want none", got.GetEstimatedQuantity())
				}
				return
			}
			if got.EstimatedQuantity == nil || got.GetEstimatedQuantity() != tc.want {
				t.Fatalf("offer estimate = %v, want %d", got.EstimatedQuantity, tc.want)
			}
		})
	}
}
