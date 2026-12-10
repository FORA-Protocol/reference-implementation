package main

import (
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
)

// EXCHANGE_CONSOLE_WELLKNOWN_URL unset means no console; set, it gives the
// directory's lowercase https origin, or is refused.
func TestConsoleWellKnownURLRefusalNeverRepeatsTheValue(t *testing.T) {
	t.Setenv("EXCHANGE_CONSOLE_WELLKNOWN_URL", "")
	if got, err := consoleDirectoryOrigin(); got != "" || err != nil {
		t.Fatalf("unset: consoleDirectoryOrigin() = %q, %v; want no console", got, err)
	}
	t.Setenv("EXCHANGE_CONSOLE_WELLKNOWN_URL", "https://Console.Example/.well-known/http-message-signatures-directory")
	if got, err := consoleDirectoryOrigin(); got != "https://console.example" || err != nil {
		t.Fatalf("https: consoleDirectoryOrigin() = %q, %v; want https://console.example", got, err)
	}
	for _, raw := range []string{
		"http://console.example/.well-known/http-message-signatures-directory",
		"https://u:" + runhttptest.RefusedPassword + "@console.example/.well-known/http-message-signatures-directory",
		"https://u:" + runhttptest.RefusedPassword + "@console.example/%zz",
	} {
		t.Setenv("EXCHANGE_CONSOLE_WELLKNOWN_URL", raw)
		_, err := consoleDirectoryOrigin()
		runhttptest.AssertRefusedNamingOnly(t, err, "EXCHANGE_CONSOLE_WELLKNOWN_URL", raw, runhttptest.RefusedPassword)
	}
}

// EXCHANGE_BROKER_WELLKNOWN_URL gives the Broker directory's origin and host,
// or is refused: a URL that is not https, names no host, or carries
// credentials could match no Signature-Agent member.
func TestBrokerWellKnownURLRefusalNeverRepeatsTheValue(t *testing.T) {
	t.Setenv("EXCHANGE_BROKER_WELLKNOWN_URL", "https://Broker.Example/.well-known/http-message-signatures-directory")
	got, err := brokerDirectoryFromEnv()
	if err != nil || got != (brokerDirectory{origin: "https://broker.example", host: "broker.example"}) {
		t.Fatalf("https: brokerDirectoryFromEnv() = %+v, %v", got, err)
	}
	for _, raw := range []string{
		"http://broker.example/.well-known/http-message-signatures-directory",
		"broker.example",
		"https:///.well-known/http-message-signatures-directory",
		"https://u:" + runhttptest.RefusedPassword + "@broker.example/%zz",
		"https://u:" + runhttptest.RefusedPassword + "@broker.example/.well-known/http-message-signatures-directory",
	} {
		t.Setenv("EXCHANGE_BROKER_WELLKNOWN_URL", raw)
		_, err := brokerDirectoryFromEnv()
		runhttptest.AssertRefusedNamingOnly(t, err, "EXCHANGE_BROKER_WELLKNOWN_URL", raw, runhttptest.RefusedPassword)
	}
}

// requiredBrokerURL is an EXCHANGE_BROKER_WELLKNOWN_URL the boot accepts, for a
// test whose boot must get past that required setting.
const requiredBrokerURL = "https://broker.example/.well-known/http-message-signatures-directory"

// Each boot setting is decided before the database: run() runs with no
// EXCHANGE_DSN, so a boot that got past the settings stops on the DSN. A
// refused value, and an unset EXCHANGE_BROKER_WELLKNOWN_URL, stop it on the
// setting instead, named and never repeated. The other three settings may be
// unset, so unset they get the boot to the DSN.
func TestRun_DecidesEachBootSettingBeforeTheDatabase(t *testing.T) {
	const stopsOnTheDSN = "EXCHANGE_DSN is required"
	for _, tc := range []struct {
		setting, value string
		// refused is the setting the boot must stop on; "" when it must get
		// past every setting and stop on the DSN.
		refused string
	}{
		{"EXCHANGE_CONSOLE_WELLKNOWN_URL", "http://console.example/.well-known/http-message-signatures-directory", "EXCHANGE_CONSOLE_WELLKNOWN_URL"},
		{"EXCHANGE_CONSOLE_WELLKNOWN_URL", "", ""},
		{"EXCHANGE_BROKER_WELLKNOWN_URL", "http://broker.example/.well-known/http-message-signatures-directory", "EXCHANGE_BROKER_WELLKNOWN_URL"},
		{"EXCHANGE_BROKER_WELLKNOWN_URL", "", "EXCHANGE_BROKER_WELLKNOWN_URL"},
		{"EXCHANGE_PUBLIC_ORIGIN", "http://exchange.example", "EXCHANGE_PUBLIC_ORIGIN"},
		{"EXCHANGE_PUBLIC_ORIGIN", "", ""},
		{"EXCHANGE_DOMAIN", "Exchange.Example", "EXCHANGE_DOMAIN"},
		{"EXCHANGE_DOMAIN", "", ""},
	} {
		t.Run(tc.setting+"="+tc.value, func(t *testing.T) {
			t.Setenv("EXCHANGE_DSN", "")
			t.Setenv("EXCHANGE_CONSOLE_WELLKNOWN_URL", "")
			t.Setenv("EXCHANGE_BROKER_WELLKNOWN_URL", requiredBrokerURL)
			t.Setenv("EXCHANGE_PUBLIC_ORIGIN", "")
			t.Setenv("EXCHANGE_DOMAIN", "")
			t.Setenv(tc.setting, tc.value)
			err := run(t.Context(), discardLogger())
			if tc.refused == "" {
				if err == nil || !strings.Contains(err.Error(), stopsOnTheDSN) {
					t.Fatalf("run() = %v, want the boot past %s, stopped on the DSN", err, tc.setting)
				}
				return
			}
			runhttptest.AssertRefusedNamingOnly(t, err, tc.refused, tc.value)
		})
	}
}
