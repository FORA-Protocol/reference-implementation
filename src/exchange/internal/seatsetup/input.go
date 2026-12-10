package seatsetup

import (
	"encoding/json"
	"flag"
	"io"
	"net"
	"path/filepath"
	"strings"
)

// addrList is a repeatable flag of IP addresses.
type addrList []net.IP

func (a *addrList) String() string {
	parts := make([]string, len(*a))
	for i, ip := range *a {
		parts[i] = ip.String()
	}
	return strings.Join(parts, ",")
}

func (a *addrList) Set(v string) error {
	ip := net.ParseIP(strings.TrimSpace(v))
	if ip == nil {
		return inputError("%q is not an IP address", v)
	}
	*a = append(*a, ip)
	return nil
}

// newFlags is a flag set for subcommand name that reports to w and returns
// errors instead of exiting.
func newFlags(name string, w io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(w)
	return fs
}

// parseFlags parses args into fs, refusing positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return inputError("%s: %w", fs.Name(), err)
	}
	if fs.NArg() > 0 {
		return inputError("%s: unexpected argument %q", fs.Name(), fs.Arg(0))
	}
	return nil
}

// checkTenantID refuses a tenant id that cannot name the seat's files: it is a
// folder and file name in the seat directory.
func checkTenantID(id string) error {
	if id == "" {
		return inputError("--tenant is required")
	}
	if id != filepath.Base(id) || id == "." || id == ".." || strings.ContainsAny(id, ": \t\n\\") {
		return inputError("--tenant %q cannot name a seat: no path separator, colon or whitespace", id)
	}
	return nil
}

// checkHostname refuses a value that is not a bare hostname: no scheme, port,
// path, user or whitespace.
func checkHostname(flagName, h string) error {
	if h == "" {
		return inputError("%s is required", flagName)
	}
	if strings.ContainsAny(h, "/:@ \t\n?#[]") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return inputError("%s %q is not a bare hostname", flagName, h)
	}
	return nil
}

// checkCredits refuses default credits that are not one JSON object.
func checkCredits(raw string) error {
	var v map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return inputError("--default-credits is not a JSON object: %w", err)
	}
	return nil
}

// sameHost compares two hostnames without case.
func sameHost(a, b string) bool { return strings.EqualFold(a, b) }
