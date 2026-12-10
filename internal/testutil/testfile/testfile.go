// Package testfile writes the files a test hands a setting that names a file,
// and the files a test places in a directory tree of its own.
// It imports only the standard library, so any test helper can build on it,
// httptesttls among them, without an import cycle.
package testfile

import (
	"os"
	"path/filepath"
	"testing"
)

// Write writes data to a file called name in a directory tb removes at the end
// of the test, and returns the file's path.
func Write(tb testing.TB, name string, data []byte) string {
	tb.Helper()
	return filepath.Join(Dir(tb, map[string][]byte{name: data}), name)
}

// Dir writes each of files, by name, to one directory tb removes at the end of
// the test, and returns the directory's path. It is for a test whose files
// must sit side by side, as a file that names another by a relative path needs.
func Dir(tb testing.TB, files map[string][]byte) string {
	tb.Helper()
	dir := tb.TempDir()
	for name, data := range files {
		WriteAt(tb, filepath.Join(dir, name), data, Perm{Dir: 0o700, File: 0o600})
	}
	return dir
}

// Perm is the permission bits WriteAt gives the directories it creates and the
// file it writes.
type Perm struct{ Dir, File os.FileMode }

// WriteAt writes data to the file at path, creating the directories on the way
// with perm.Dir and the file with perm.File. Unlike Write and Dir, it writes
// into a tree the caller already has; it does not remove what it writes.
func WriteAt(tb testing.TB, path string, data []byte, perm Perm) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), perm.Dir); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, data, perm.File); err != nil {
		tb.Fatal(err)
	}
}
