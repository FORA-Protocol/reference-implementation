// Package configuredfile reads a file whose path starts from the deployment's
// own configuration.
package configuredfile

import "os"

// Read returns the bytes of the file at path. Every caller builds path from a
// setting, a command-line flag or a command-line argument. Where a caller adds
// to that path, it adds constants, names listed in a configured directory, or
// values from rows of the service's own database.
//
// The error is os.ReadFile's: it names the path, never the content, and it
// does not name the setting that holds the path, so the caller names it.
func Read(path string) ([]byte, error) {
	return os.ReadFile(path) //nolint:gosec // path starts from the deployment's configuration, never from a request
}
