package service

import (
	"math/big"
	"strings"
	"testing"
)

// The seat's default_agent_credits column is a parser over operator-written
// money, which is the unit-test category the Testing Doctrine permits. The text
// form's cases run through the boot step in cmd/server; these cases pin that the
// object form is held to the same rules. What a seat's credit does at Register
// is covered through the RPC surface in the transport package.

var creditTestLedgers = []string{"EUR", "USD"}

func TestParseAgentCreditObject_Accepts(t *testing.T) {
	for raw, want := range map[string]map[string]string{
		`{"EUR": "100", "USD": "0.00000001"}`: {"EUR": "100", "USD": "0.00000001"},
		`{"USD": "999999999999.99999999"}`:    {"USD": "999999999999.99999999"},
		`{}`:                                  {},
	} {
		got, err := parseAgentCreditObject(tenantCreditsSetting, []byte(raw), creditTestLedgers)
		if err != nil {
			t.Fatalf("parse(%s): %v", raw, err)
		}
		if len(got) != len(want) {
			t.Fatalf("parse(%s) = %v, want %v", raw, got, want)
		}
		for currency, amount := range want {
			w, _ := new(big.Rat).SetString(amount)
			if got[currency] == nil || got[currency].Cmp(w) != 0 {
				t.Fatalf("parse(%s): %s = %v, want %s", raw, currency, got[currency], amount)
			}
		}
	}
}

func TestParseAgentCreditObject_RejectsWhatTheEnvironmentFormRejects(t *testing.T) {
	for name, raw := range map[string]string{
		"not an object":             `["EUR", "10"]`,
		"a JSON number amount":      `{"EUR": 10}`,
		"not a decimal":             `{"EUR": "ten"}`,
		"negative":                  `{"EUR": "-5"}`,
		"finer than scale 8":        `{"EUR": "0.000000001"}`,
		"exceeds 12 integer digits": `{"EUR": "1000000000000"}`,
		"exponent":                  `{"EUR": "1e9"}`,
		"currency not billed in":    `{"GBP": "10"}`,
		"lowercase currency":        `{"eur": "10"}`,
		"empty amount":              `{"EUR": ""}`,
		"a second entry smuggled":   `{"EUR": "5,USD=1000"}`,
	} {
		got, err := parseAgentCreditObject(tenantCreditsSetting, []byte(raw), creditTestLedgers)
		if err == nil {
			t.Errorf("%s (%s): parsed to %v, want an error", name, raw, got)
			continue
		}
		if !strings.Contains(err.Error(), tenantCreditsSetting) {
			t.Errorf("%s: error %q does not name the seat's column", name, err)
		}
	}
}
