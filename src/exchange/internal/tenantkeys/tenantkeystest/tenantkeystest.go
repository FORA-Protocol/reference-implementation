// Package tenantkeystest writes seats' key folders, the folders
// tenantkeys.FolderSource reads, for tests.
package tenantkeystest

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
)

// perm is the permission bits of every key folder and file this package
// writes.
var perm = testfile.Perm{Dir: 0o700, File: 0o600}

// MakeFolder creates the empty key folder of the seat tenantID under root and
// returns its path.
func MakeFolder(tb testing.TB, root, tenantID string) string {
	tb.Helper()
	dir := tenantkeys.Folder(root, tenantID)
	if err := os.MkdirAll(dir, perm.Dir); err != nil {
		tb.Fatal(err)
	}
	return dir
}

// KeyFile is the path of the file name in the key folder of the seat tenantID
// under root. A key file is named by its key ref.
func KeyFile(root, tenantID, name string) string {
	return filepath.Join(tenantkeys.Folder(root, tenantID), name)
}

// Write writes raw to the file name in the key folder of the seat tenantID
// under root, creating the folder, and returns the file's path.
func Write(tb testing.TB, root, tenantID, name string, raw []byte) string {
	tb.Helper()
	path := KeyFile(root, tenantID, name)
	testfile.WriteAt(tb, path, raw, perm)
	return path
}

// AddKey writes a new Ed25519 key file named ref into the key folder of the
// seat tenantID under root, as the seat setup and rotation commands do, and
// returns the key and the file's path.
func AddKey(tb testing.TB, root, tenantID, ref string) (ed25519.PrivateKey, string) {
	tb.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	raw, err := pemkeys.MarshalEd25519Private(priv)
	if err != nil {
		tb.Fatal(err)
	}
	return priv, Write(tb, root, tenantID, ref, raw)
}
