package runhttp_test

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
)

// An origin setting is refused for anything but an https origin, and the
// refusal names the setting, never the value.
func TestCheckHTTPSOriginSetting(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"https://exchange.example", "https://exchange.example:8443"} {
		if err := runhttp.CheckHTTPSOriginSetting("SETTING", value); err != nil {
			t.Errorf("%q refused: %v", value, err)
		}
	}
	for _, value := range []string{
		"http://exchange.example", "https://u:" + runhttptest.RefusedPassword + "@exchange.example",
		"https://exchange.example/path", "https://Exchange.example", "",
	} {
		runhttptest.AssertRefusedNamingOnly(
			t,
			runhttp.CheckHTTPSOriginSetting("SETTING", value),
			"SETTING",
			value,
			runhttptest.RefusedPassword,
		)
	}
}

// A URL setting gives its https origin; a URL that is not https, or that
// carries credentials, is refused, naming the setting and never the value.
func TestHTTPSOriginOfSetting(t *testing.T) {
	t.Parallel()
	got, err := runhttp.HTTPSOriginOfSetting("SETTING", "https://Broker.Example/.well-known/x")
	if err != nil || got != "https://broker.example" {
		t.Fatalf("HTTPSOriginOfSetting = %q, %v; want https://broker.example", got, err)
	}
	for _, value := range []string{
		"http://broker.example/.well-known/x", "https://u:" + runhttptest.RefusedPassword + "@broker.example/x", "%zz" + runhttptest.RefusedPassword,
	} {
		_, err := runhttp.HTTPSOriginOfSetting("SETTING", value)
		runhttptest.AssertRefusedNamingOnly(t, err, "SETTING", value, runhttptest.RefusedPassword)
	}
}

// An origin setting is read trimmed, whitespace alone reads as unset, and the
// fallback is used when it is unset. A refusal names the setting, and names
// the default too exactly when the default was used.
func TestEnvHTTPSOrigin(t *testing.T) {
	const fallback, fallbackName = "https://default.example", "FALLBACK"
	for value, want := range map[string]string{
		"":                       fallback,
		" \n":                    fallback,
		" https://set.example\n": "https://set.example",
	} {
		t.Setenv("SETTING", value)
		if got, err := runhttp.EnvHTTPSOrigin("SETTING", fallback, fallbackName); got != want || err != nil {
			t.Errorf("SETTING=%q: EnvHTTPSOrigin = %q, %v; want %q", value, got, err, want)
		}
	}
	for _, tc := range []struct{ value, fallback, named string }{
		{"https://u:" + runhttptest.RefusedPassword + "@set.example", fallback, "SETTING must"},
		{"", "https://u:" + runhttptest.RefusedPassword + "@Default.Example", "SETTING (default FALLBACK) must"},
		// The setting the default comes from is unset too.
		{"", "", "SETTING (default FALLBACK) must"},
	} {
		t.Setenv("SETTING", tc.value)
		_, err := runhttp.EnvHTTPSOrigin("SETTING", tc.fallback, fallbackName)
		runhttptest.AssertRefusedNamingOnly(t, err, tc.named, tc.value, runhttptest.RefusedPassword)
	}
	// With no default, an unset setting is refused by its own name.
	t.Setenv("SETTING", "")
	_, err := runhttp.EnvHTTPSOrigin("SETTING", "", "")
	runhttptest.AssertRefusedNamingOnly(t, err, "SETTING must", "")
}
