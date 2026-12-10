package seatsetup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// exchangeGID is the group the Exchange runs as. A key folder and a key file
// belong to root and this group, so the Exchange reads them and cannot write
// them.
const exchangeGID = 65532

// The modes of what the program creates in the seat directory.
const (
	keyDirMode     = 0o750
	keyFileMode    = 0o640
	publicFileMode = 0o644
	publicDirMode  = 0o755
)

// keyRefLayout is the UTC time in a new key's ref: ed25519-YYYYMMDDTHHMMSSZ.
const keyRefLayout = "20060102T150405Z"

// seatPath is a path in the seat directory.
func (r *runner) seatPath(elem ...string) string {
	return filepath.Join(append([]string{r.env.SeatDir}, elem...)...)
}

// keyDir is the seat's key folder.
func (r *runner) keyDir(tenantID string) string { return r.seatPath("tenants", tenantID, "keys") }

// readSeatKey reads and parses the key file ref in dir.
func readSeatKey(dir, ref string) (ed25519.PrivateKey, error) {
	raw, err := configuredfile.Read(filepath.Join(dir, ref))
	if err != nil {
		return nil, fmt.Errorf("read the key file %q: %w", ref, err)
	}
	priv, err := pemkeys.ParseEd25519Private(raw)
	if err != nil {
		return nil, fmt.Errorf("the key file %q is not a PKCS#8 PEM Ed25519 private key", ref)
	}
	return priv, nil
}

// keyFile is step 2. A seat whose row names a key must have that key file. A
// seat whose row names none gets the one key file its folder holds, or a new
// one, and its row names it. A key file is never replaced.
func (r *runner) keyFile(ctx context.Context, t *repo.Tenant) (outcome, error) {
	dir := r.keyDir(t.ID)
	if t.Ed25519KeyRef != "" {
		if _, err := readSeatKey(dir, t.Ed25519KeyRef); err != nil {
			return outcome{}, failure("the seat's signing key cannot be used: %w", err)
		}
		return kept("the seat signs with %s", t.Ed25519KeyRef), nil
	}
	ref, created, err := r.ensureKeyFile(t.ID)
	if err != nil {
		return outcome{}, err
	}
	if err := r.inTx(ctx, func(tx pgx.Tx) error {
		_, err := r.seats().SetTenantEd25519KeyRef(ctx, tx, t.ID, ref)
		return err
	}); err != nil {
		return outcome{}, failure("name the key %s on the seat: %w", ref, err)
	}
	t.Ed25519KeyRef = ref
	if created {
		return done("created the key file %s", ref), nil
	}
	return done("named the key file %s the folder already held", ref), nil
}

// ensureKeyFile returns the ref of the one key file the seat's folder holds,
// or creates the folder and a new key file in it.
func (r *runner) ensureKeyFile(tenantID string) (string, bool, error) {
	dir := r.keyDir(tenantID)
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		for _, d := range []string{filepath.Dir(dir), dir} {
			if err := makeDir(d, keyDirMode, exchangeGID); err != nil {
				return "", false, failure("create the key folder: %w", err)
			}
		}
	case err != nil:
		return "", false, failure("read the key folder: %w", err)
	case len(entries) == 1:
		if _, err := readSeatKey(dir, entries[0].Name()); err != nil {
			return "", false, failure("the seat's one key file cannot be used: %w", err)
		}
		return entries[0].Name(), false, nil
	case len(entries) > 1:
		return "", false, failure("the key folder holds %d files and the seat names none of them", len(entries))
	}
	ref := "ed25519-" + r.deps.Clock.Now().UTC().Format(keyRefLayout)
	if err := createKeyFile(dir, ref); err != nil {
		return "", false, failure("create the key file %s: %w", ref, err)
	}
	return ref, true, nil
}

// createKeyFile writes a new key under ref. The key is written to a file
// beside the folder and linked into it, so the folder never holds a partial
// key file, and the link fails rather than replace a file that exists.
func createKeyFile(dir, ref string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	raw, err := pemkeys.MarshalEd25519Private(priv)
	if err != nil {
		return err
	}
	tmp, err := writeTemp(filepath.Dir(dir), ".key-"+ref, raw, keyFileMode, exchangeGID)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	return os.Link(tmp, filepath.Join(dir, ref))
}

// makeDir creates dir if it is missing, and gives it mode and, when the
// program runs as root, the owner root:gid. gid -1 keeps the group.
func makeDir(dir string, mode os.FileMode, gid int) error {
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	if err := os.Chmod(dir, mode); err != nil { //nolint:gosec // the modes are the seat directory's layout
		return err
	}
	return setOwner(dir, gid)
}

// setOwner gives path the owner root:gid when the program runs as root, as it
// does on the host. A test runs as another user, who cannot give a file away.
func setOwner(path string, gid int) error {
	if gid < 0 || os.Geteuid() != 0 {
		return nil
	}
	return os.Lchown(path, 0, gid)
}

// writeTemp writes raw to a new file in dir named from prefix, with mode and
// owner, and returns its path.
func writeTemp(dir, prefix string, raw []byte, mode os.FileMode, gid int) (string, error) {
	f, err := os.CreateTemp(dir, prefix+".*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	_, err = f.Write(raw)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err == nil {
		err = setOwner(name, gid)
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// replaceFile makes path hold raw with mode: unchanged when it already holds
// raw, otherwise written beside it and renamed over it, so a reader sees the
// old file or the new one and never a partial one. It reports whether it wrote.
func replaceFile(path string, raw []byte, mode os.FileMode) (bool, error) {
	old, err := configuredfile.Read(path)
	if err == nil && bytes.Equal(old, raw) {
		return false, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, publicDirMode); err != nil {
		return false, err
	}
	tmp, err := writeTemp(dir, "."+filepath.Base(path), raw, mode, -1)
	if err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

// modTime is the file's modification time, zero when it is missing.
func modTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}
