//go:build integration

package main

import (
	"crypto/ed25519"
	"net/http"
	"os"
	"testing"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// With EXCHANGE_TENANT_DIR set, the Exchange reads each seat's keys from the
// seat's key folder, and only reads it. These tests start the real Exchange
// with run() and read the keys back through the seat's key directory.

// tenantDir returns a new tenant directory, set as EXCHANGE_TENANT_DIR.
func tenantDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("EXCHANGE_TENANT_DIR", root)
	return root
}

// directoryThumbprints returns the thumbprints of the keys the seat's key
// directory lists, as served at addr.
func directoryThumbprints(t *testing.T, addr string) []string {
	t.Helper()
	status, body := getAs(t, addr, stepTenantDomain, forawellknown.WBAPath)
	if status != http.StatusOK {
		t.Fatalf("key directory = %d %q, want 200", status, body)
	}
	f, err := forawellknown.ParseWBA([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(f.GetKeys()))
	for _, k := range f.GetKeys() {
		tp, err := forawellknown.Thumbprint(k)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tp)
	}
	return out
}

func TestTenantKeys_TheTenantsKeyFileSignsAndSurvivesARestart(t *testing.T) {
	dsn, _ := stepDatabase(t)
	addr := stepEnv(t, dsn)
	priv, keyFile := tenantkeystest.AddKey(t, tenantDir(t), stepTenantID, stepKeyRef)
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	want, err := helpers.Thumbprint(priv.Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatal(err)
	}

	startExchange(t, addr)
	// The folder's key is published, and the environment's key is not.
	if got := directoryThumbprints(t, addr); len(got) != 1 || got[0] != want {
		t.Fatalf("directory lists %v, want only the key file's %s", got, want)
	}

	t.Setenv("EXCHANGE_ADDR", freeAddr(t))
	t.Setenv("ADMIN_ADDR", freeAddr(t))
	startExchange(t, os.Getenv("EXCHANGE_ADDR"))
	if got := directoryThumbprints(t, os.Getenv("EXCHANGE_ADDR")); len(got) != 1 || got[0] != want {
		t.Fatalf("after a restart the directory lists %v, want %s", got, want)
	}
	if after, err := os.ReadFile(keyFile); err != nil || string(after) != string(raw) {
		t.Fatalf("the key file changed across two starts: %v", err)
	}
}

func TestTenantKeys_ATenantWithNoKeyFileIsUnavailableAndNoKeyIsCreated(t *testing.T) {
	dsn, _ := stepDatabase(t)
	addr := stepEnv(t, dsn)
	dir := tenantkeystest.MakeFolder(t, tenantDir(t), stepTenantID)

	startExchange(t, addr)
	if status, _ := getAs(t, addr, stepTenantDomain, forawellknown.WBAPath); status != http.StatusServiceUnavailable {
		t.Fatalf("key directory of a seat with no key file = %d, want 503", status)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the key folder holds %d files after the start (err %v), want none", len(entries), err)
	}
}
