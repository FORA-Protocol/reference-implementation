package service

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/money"
)

// The welcome credit has two sources: the Exchange's environment setting, as
// comma-separated CODE=AMOUNT text, and a seat's own default_agent_credits
// column, as a JSON object of the same pairs with each amount a decimal string.
// Both forms are held to one set of rules, written once below, so a seat cannot
// configure a credit the environment setting would refuse.

// creditMaxIntegerDigits is the integer-digit capacity a welcome-credit amount
// is held to: 20 total digits minus money.AssetScale (8) fraction digits, the
// NUMERIC(20,8) width every money column in this schema has. A credit wider than
// that could not be recorded anywhere else money is stored.
const creditMaxIntegerDigits = 12

// decimalCreditPattern pins the accepted amount shape to a plain decimal —
// digits with an optional fraction. big.Rat.SetString alone would also accept
// exponents ("1e9"), fractions ("5/2"), hex floats ("0x10p2") and digit
// separators ("1_000"); none of those belong in a money setting, so the shape
// is checked before parsing. The pattern admits no sign, so no amount is
// negative.
var decimalCreditPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// currencyCodePattern is the accepted key shape: an ISO 4217 alpha code.
var currencyCodePattern = regexp.MustCompile(`^[A-Z]{3}$`)

// ParseAgentCredits parses the text form, comma-separated CODE=AMOUNT pairs
// such as "EUR=50,USD=50", into amounts by ISO 4217 alpha code. setting names
// the source in every error. An empty value is an empty map, which disables the
// grant.
//
// There is no safe interpretation of a malformed money setting, so every
// failure is an error naming the offending text. In particular a BARE NUMBER —
// the format this setting carried while the Exchange was single-currency — is
// refused rather than guessed at: the Exchange can no longer tell which
// currency the operator meant.
func ParseAgentCredits(setting, raw string, ledgerCurrencies []string) (map[string]*big.Rat, error) {
	credits := map[string]*big.Rat{}
	if strings.TrimSpace(raw) == "" {
		return credits, nil
	}
	for _, field := range strings.Split(raw, ",") {
		currency, amountText, found := strings.Cut(strings.TrimSpace(field), "=")
		if !found {
			return nil, fmt.Errorf(
				"%s %q is not a currency=amount map (expected e.g. \"EUR=50,USD=50\")", setting, raw)
		}
		if err := addCredit(credits, creditEntry{
			setting: setting, currency: strings.TrimSpace(currency), amount: strings.TrimSpace(amountText),
		}, ledgerCurrencies); err != nil {
			return nil, err
		}
	}
	return credits, nil
}

// parseAgentCreditObject parses the JSON form a seat's default_agent_credits
// column holds: {"EUR": "50.00"}. Amounts are strings, never JSON numbers,
// because a JSON number is a float and would round a money amount. An empty
// object is an empty map, which disables the grant.
func parseAgentCreditObject(setting string, raw []byte, ledgerCurrencies []string) (map[string]*big.Rat, error) {
	var amounts map[string]string
	if err := json.Unmarshal(raw, &amounts); err != nil {
		return nil, fmt.Errorf("%s is not an object of currency codes to decimal strings: %w", setting, err)
	}
	// Walked in a fixed order, so the same bad value always reports the same
	// entry.
	currencies := make([]string, 0, len(amounts))
	for currency := range amounts {
		currencies = append(currencies, currency)
	}
	sort.Strings(currencies)
	credits := map[string]*big.Rat{}
	for _, currency := range currencies {
		if err := addCredit(credits, creditEntry{
			setting: setting, currency: currency, amount: amounts[currency],
		}, ledgerCurrencies); err != nil {
			return nil, err
		}
	}
	return credits, nil
}

// creditEntry is one currency and its amount as written, with the setting it
// came from for the error text.
type creditEntry struct {
	setting, currency, amount string
}

// addCredit validates one entry and adds it to credits: an ISO 4217 code this
// deployment bills in, listed once, with a plain decimal amount the ledger can
// post exactly.
func addCredit(credits map[string]*big.Rat, e creditEntry, ledgerCurrencies []string) error {
	if !currencyCodePattern.MatchString(e.currency) {
		return fmt.Errorf("%s: %q is not an ISO 4217 alpha currency code", e.setting, e.currency)
	}
	if !decimalCreditPattern.MatchString(e.amount) {
		return fmt.Errorf("%s: amount %q for %s is not a plain decimal (digits with an optional fraction)",
			e.setting, e.amount, e.currency)
	}
	amount, ok := new(big.Rat).SetString(e.amount)
	if !ok {
		return fmt.Errorf("%s: amount %q for %s is not a decimal", e.setting, e.amount, e.currency)
	}
	if err := checkCreditBounds(e, amount); err != nil {
		return err
	}
	if !slices.Contains(ledgerCurrencies, e.currency) {
		return fmt.Errorf("%s grants %s, which this deployment does not bill in (EXCHANGE_BILLING_LEDGER gives %s)",
			e.setting, e.currency, strings.Join(ledgerCurrencies, ","))
	}
	if _, dup := credits[e.currency]; dup {
		return fmt.Errorf("%s lists %s more than once", e.setting, e.currency)
	}
	credits[e.currency] = amount
	return nil
}

// checkCreditBounds refuses an amount the ledger cannot post exactly: one that
// is not a whole number of minor units at ledger asset scale 8 (the exactness
// rule is money.MinorUnits, the same conversion the billing adapter posts
// with), or one wider than the 12 integer digits every money column allows.
func checkCreditBounds(e creditEntry, amount *big.Rat) error {
	if _, err := money.MinorUnits(amount); err != nil {
		return fmt.Errorf("%s: amount %q for %s is finer than asset scale %d",
			e.setting, e.amount, e.currency, money.AssetScale)
	}
	limit := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(creditMaxIntegerDigits), nil))
	if amount.Cmp(limit) >= 0 {
		return fmt.Errorf("%s: amount %q for %s exceeds %d integer digits",
			e.setting, e.amount, e.currency, creditMaxIntegerDigits)
	}
	return nil
}
