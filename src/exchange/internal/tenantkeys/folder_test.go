package tenantkeys_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
)

// These are parser tests of the key folder: what a folder's files become, and
// which folders are refused. What the Exchange does with a seat whose keys load
// or fail is tested through its public surface in the transport package.

var keysTenant = repo.Tenant{ID: "t_keys", Ed25519KeyRef: "current"}

func load(t *testing.T, root string, tenant repo.Tenant) (*tenantkeys.Set, error) {
	t.Helper()
	store := tenantkeys.NewStore(tenantkeys.FolderSource(root), time.Now)
	if err := store.Load(t.Context(), tenant); err != nil {
		return nil, err
	}
	return store.For(tenant.ID)
}

func TestFolder_EveryFileIsAKeyAndTheRowNamesTheSigningOne(t *testing.T) {
	root := t.TempDir()
	current, _ := tenantkeystest.AddKey(t, root, keysTenant.ID, "current")
	next, _ := tenantkeystest.AddKey(t, root, keysTenant.ID, "next")
	set, err := load(t, root, keysTenant)
	if err != nil {
		t.Fatal(err)
	}
	if !set.Signer().PublicKey().Equal(current.Public()) || set.SigningRef() != "current" {
		t.Fatalf("signing key = %q, want the key in the file %q", set.SigningRef(), "current")
	}
	pubs := set.PublicKeys()
	if len(pubs) != 2 || !pubs[0].Equal(current.Public()) || !pubs[1].Equal(next.Public()) {
		t.Fatalf("listed keys = %d, want both files' keys in ref order", len(pubs))
	}
}

func TestFolder_RefusedFolders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, root string)
		tenant  repo.Tenant
		want    string
	}{
		{"no folder", func(*testing.T, string) {}, keysTenant, "read key folder"},
		{"no file for the signing ref", func(t *testing.T, root string) { tenantkeystest.AddKey(t, root, keysTenant.ID, "other") }, keysTenant, "current"},
		{"a file that is not a key", func(t *testing.T, root string) {
			tenantkeystest.AddKey(t, root, keysTenant.ID, "current")
			tenantkeystest.Write(t, root, keysTenant.ID, "notes", []byte("not a key"))
		}, keysTenant, `"notes"`},
		{"a folder inside the key folder", func(t *testing.T, root string) {
			tenantkeystest.AddKey(t, root, keysTenant.ID, "current")
			if err := os.Mkdir(tenantkeystest.KeyFile(root, keysTenant.ID, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, keysTenant, `"sub"`},
		{"one key under two refs", func(t *testing.T, root string) {
			_, current := tenantkeystest.AddKey(t, root, keysTenant.ID, "current")
			raw, err := os.ReadFile(current)
			if err != nil {
				t.Fatal(err)
			}
			tenantkeystest.Write(t, root, keysTenant.ID, "copy", raw)
		}, keysTenant, "same key"},
		{
			"a tenant id that is a path", func(t *testing.T, root string) { tenantkeystest.AddKey(t, root, keysTenant.ID, "current") },
			repo.Tenant{ID: "../" + keysTenant.ID, Ed25519KeyRef: "current"},
			"cannot name a folder",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.arrange(t, root)
			_, err := load(t, root, tc.tenant)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load = %v, want an error naming %s", err, tc.want)
			}
		})
	}
}

// A refused read removes the keys the seat held, so nothing signs with a key
// that may be gone.
func TestStore_AFailedReadDropsTheTenantsKeys(t *testing.T) {
	root := t.TempDir()
	_, current := tenantkeystest.AddKey(t, root, keysTenant.ID, "current")
	store := tenantkeys.NewStore(tenantkeys.FolderSource(root), time.Now)
	if err := store.Load(t.Context(), keysTenant); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if err := store.Load(t.Context(), keysTenant); err == nil {
		t.Fatal("a folder without the signing key loaded")
	}
	if _, err := store.For(keysTenant.ID); err == nil {
		t.Fatal("the seat kept its keys after a failed read")
	}
}
