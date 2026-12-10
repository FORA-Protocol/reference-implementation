package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"path/filepath"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// TestBoot_RefusesASigningOriginThatIsNotAnHTTPSOrigin drives the Broker's own
// main() with BROKER_PUBLIC_ORIGIN set to values no verifier accepts as a
// Signature-Agent member — the http scheme, a path, a bare host, credentials —
// and with no
// BROKER_PUBLIC_ORIGIN over a BROKER_DOMAIN that cannot form one. Each boot
// must stop with the broker.exit record naming the setting, before it connects
// to anything: no BROKER_DSN is set, so a boot that got past the check would
// stop on the database instead and not name BROKER_PUBLIC_ORIGIN.
func TestBoot_RefusesASigningOriginThatIsNotAnHTTPSOrigin(t *testing.T) {
	t.Parallel()
	const set = "BROKER_PUBLIC_ORIGIN must"
	for name, tc := range map[string]struct {
		env string
		// named is what the refusal must name: the setting, and the setting the
		// default came from when BROKER_PUBLIC_ORIGIN is unset.
		named string
		// hidden is the refused BROKER_PUBLIC_ORIGIN value the log must not carry;
		// "" when the origin is derived from BROKER_DOMAIN instead.
		hidden string
	}{
		"http scheme":    {"BROKER_PUBLIC_ORIGIN=http://broker", set, "http://broker"},
		"path":           {"BROKER_PUBLIC_ORIGIN=https://broker/relay", set, "https://broker/relay"},
		"bare host":      {"BROKER_PUBLIC_ORIGIN=broker", set, ""},
		"credentials":    {"BROKER_PUBLIC_ORIGIN=https://u:" + runhttptest.RefusedPassword + "@broker", set, "https://u:" + runhttptest.RefusedPassword + "@broker"},
		"derived, upper": {"BROKER_DOMAIN=Broker.Example", "BROKER_PUBLIC_ORIGIN (default https://BROKER_DOMAIN) must", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testutil.AssertRefusedBeforeDatabase(t, brokerBoot,
				testutil.Refusal{Named: []string{tc.named}, Value: tc.hidden}, tc.env)
		})
	}
}

// testIdentitySeed is a Broker identity key for a boot that must get past the
// key check: 32 zero bytes, base64url. It signs nothing; each boot stops later.
const testIdentitySeed = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// TestBoot_RefusesToStartWithoutAnIdentityKey drives the Broker's own main()
// with neither BROKER_ED25519_SEED nor BROKER_ED25519_KEY_FILE set. The key is
// the identity the Broker publishes, so the boot must stop with broker.exit
// naming both settings, before it connects to anything: no BROKER_DSN is set,
// so a boot that got past the key would stop on the database instead. With a
// seed the same boot gets past the key and stops on the database, which shows
// the refusal is the key's.
func TestBoot_RefusesToStartWithoutAnIdentityKey(t *testing.T) {
	t.Parallel()
	testutil.AssertRefusedBeforeDatabase(t, brokerBoot,
		testutil.Refusal{Named: []string{"BROKER_ED25519_SEED", "BROKER_ED25519_KEY_FILE"}},
		"BROKER_ED25519_SEED=")

	testutil.AssertStoppedAtDatabase(t, brokerBoot)
}

// TestBoot_RefusesAnIdentityKeyItCannotUse drives the Broker's own main() with
// an identity key that is set but cannot be used: a seed that is not base64url
// or holds the wrong number of bytes, a key file that cannot be read, and a key
// file with no PEM block. Each boot must stop before the database with
// broker.exit naming the setting once, in front of the reason, and never
// repeating the seed. A key file that holds a key gets past the check and stops
// on the database, which shows the file path loads the key.
func TestBoot_RefusesAnIdentityKeyItCannotUse(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing.pem")
	notPEM := testfile.Write(t, "identity.txt", []byte("not a key\n"))
	for name, tc := range map[string]struct {
		named string
		value string
		env   []string
	}{
		"seed not base64url":     {"BROKER_ED25519_SEED: decode: ", "not*base64", []string{"BROKER_ED25519_SEED=not*base64"}},
		"seed of the wrong size": {"BROKER_ED25519_SEED: must decode to 32 bytes", "AAAA", []string{"BROKER_ED25519_SEED=AAAA"}},
		"key file unreadable": {
			"BROKER_ED25519_KEY_FILE: open " + missing + ": no such file or directory", "",
			[]string{"BROKER_ED25519_SEED=", "BROKER_ED25519_KEY_FILE=" + missing},
		},
		"key file with no PEM block": {
			"BROKER_ED25519_KEY_FILE: no PEM block", "",
			[]string{"BROKER_ED25519_SEED=", "BROKER_ED25519_KEY_FILE=" + notPEM},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testutil.AssertRefusedBeforeDatabase(t, brokerBoot,
				testutil.Refusal{Named: []string{tc.named}, Value: tc.value}, tc.env...)
		})
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := testfile.Write(t, "identity.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}))
	testutil.AssertStoppedAtDatabase(t, brokerBoot, "BROKER_ED25519_SEED=", "BROKER_ED25519_KEY_FILE="+keyFile)
}
