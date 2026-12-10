package main

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// revocationRoute is the route the Broker serves its revocation list at, spelled
// out so a test row names the exact address it varies.
const revocationRoute = "/.well-known/fora-key-revocations.json"

// derivedRevocationURL is what a Broker on the default origin advertises: with
// BROKER_DOMAIN and BROKER_PUBLIC_ORIGIN unset its origin is https://broker.local,
// and the URL is that origin followed by the revocation route.
const derivedRevocationURL = "https://broker.local" + revocationRoute

// TestBoot_RefusesARevocationURLThatIsNotTheDerivedOne drives the Broker's own
// main() with the retired BROKER_REVOCATION_URL set to values that differ from
// the URL the Broker derives from its origin and its revocation route. Each boot
// must stop before it connects to anything, with broker.exit naming the setting
// and never repeating the value, which may carry credentials. Before the setting
// was retired, each of these values would have been advertised as is and sent
// every verifier somewhere the Broker does not serve its list. The letter-case
// row shows the comparison is exact.
func TestBoot_RefusesARevocationURLThatIsNotTheDerivedOne(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"another host":   "https://other.example" + revocationRoute,
		"another port":   "https://broker.local:8443" + revocationRoute,
		"another path":   "https://broker.local/revocations.json",
		"another scheme": "http://broker.local" + revocationRoute,
		"a subdomain":    "https://lists.broker.local" + revocationRoute,
		"relative":       revocationRoute,
		"credentials":    "https://u:" + runhttptest.RefusedPassword + "@broker.local" + revocationRoute,
		"a query":        derivedRevocationURL + "?v=1",
		"a fragment":     derivedRevocationURL + "#f",
		"letter case":    "https://Broker.local" + revocationRoute,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testutil.AssertRefusedBeforeDatabase(t, brokerBoot,
				testutil.Refusal{Named: []string{"BROKER_REVOCATION_URL"}, Value: value},
				"BROKER_REVOCATION_URL="+value)
		})
	}
}

// TestBoot_AdvertisesTheDerivedRevocationURL drives main() with settings that
// get past the check, so each boot stops at the missing database. Every boot
// logs, once and at INFO, the revocation_url it derived from its origin: the
// address buildBrokerMux derives from the same origin and the key directory
// advertises. A boot that still sets the retired setting to that address also
// logs one warning naming the setting, at WARN, as a reminder.
//
// In the rows with a port, the origin and BROKER_DOMAIN differ, so a URL built
// from BROKER_DOMAIN instead of the origin, for the log or for the comparison
// with the retired setting, fails them. That is the mix-up the e2e stack would
// expose, where BROKER_DOMAIN carries the port the Broker listens on behind its
// TLS front. With no origin set, the origin's default, https://BROKER_DOMAIN,
// keeps that port.
func TestBoot_AdvertisesTheDerivedRevocationURL(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env []string
		// advertised is the revocation_url the boot must log, written out.
		advertised string
		// warned is whether the boot must warn about the retired setting.
		warned bool
	}{
		"setting unset":           {nil, derivedRevocationURL, false},
		"setting the derived URL": {[]string{"BROKER_REVOCATION_URL=" + derivedRevocationURL}, derivedRevocationURL, true},
		"ported domain, origin without a port": {
			[]string{
				"BROKER_DOMAIN=broker.local:8082",
				"BROKER_PUBLIC_ORIGIN=https://broker.example",
				"BROKER_REVOCATION_URL=https://broker.example" + revocationRoute,
			},
			"https://broker.example" + revocationRoute, true,
		},
		"origin with its own port": {
			[]string{"BROKER_PUBLIC_ORIGIN=https://broker.example:8443"},
			"https://broker.example:8443" + revocationRoute, false,
		},
		"ported domain, no origin": {
			[]string{"BROKER_DOMAIN=broker.local:8082"},
			"https://broker.local:8082" + revocationRoute, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := testutil.AssertStoppedAtDatabase(t, brokerBoot, tc.env...)
			assertRetiredSettingWarning(t, records, tc.warned)
			advertised := testutil.AssertRecordOnce(t, records, "broker.revocation.advertised", "INFO")
			if advertised["revocation_url"] != tc.advertised {
				t.Errorf("broker.revocation.advertised names %v, want %s", advertised["revocation_url"], tc.advertised)
			}
		})
	}
}

// assertRetiredSettingWarning fails t unless records hold exactly one
// broker.revocation.retired_setting warning, naming BROKER_REVOCATION_URL, when
// warned, and no such record otherwise.
func assertRetiredSettingWarning(t *testing.T, records []map[string]any, warned bool) {
	t.Helper()
	const event = "broker.revocation.retired_setting"
	if !warned {
		if got := testutil.RecordsWithMessage(records, event); len(got) != 0 {
			t.Errorf("%s records = %v, want none", event, got)
		}
		return
	}
	if rec := testutil.AssertRecordOnce(t, records, event, "WARN"); rec["setting"] != "BROKER_REVOCATION_URL" {
		t.Errorf("%s names setting %v, want BROKER_REVOCATION_URL", event, rec["setting"])
	}
}
