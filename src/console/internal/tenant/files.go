package tenant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
)

// credentials is one credentials file: the console origin of one tenant and
// the login client the console signs people in with there.
type credentials struct {
	ConsoleOrigin string `json:"console_origin"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
}

// credFile is one file read from the credentials directory. err is set when
// the file cannot be used. host and origin are set whenever console_origin
// parses, even when err is set, so the hostname stays known and answers 503
// until a complete file loads.
type credFile struct {
	name   string
	digest string
	origin string
	host   string
	creds  credentials
	err    error
}

// readCredentials reads every "*.json" file in dir, sorted by name. Other
// names are not credentials files: the writer creates a file under another
// name and renames it over the old one, so a reader never sees a partial file.
func readCredentials(dir string) ([]credFile, error) {
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []credFile
	for _, de := range list {
		name := de.Name()
		if !de.Type().IsRegular() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		raw, err := configuredfile.Read(filepath.Join(dir, name))
		if err != nil {
			out = append(out, credFile{name: name, err: err})
			continue
		}
		out = append(out, parseCredentials(name, raw))
	}
	return out, nil
}

// parseCredentials checks one file: the three fields must be present and
// console_origin must be an http or https origin.
func parseCredentials(name string, raw []byte) credFile {
	sum := sha256.Sum256(raw)
	f := credFile{name: name, digest: "sha256:" + hex.EncodeToString(sum[:])}
	if err := json.Unmarshal(raw, &f.creds); err != nil {
		f.err = errors.New("the file is not a JSON object with the three fields")
		return f
	}
	c := f.creds
	if c.ConsoleOrigin != "" {
		origin, host, err := parseOrigin(c.ConsoleOrigin)
		if err != nil {
			f.err = err
			return f
		}
		f.origin, f.host = origin, host
	}
	if c.ConsoleOrigin == "" || c.ClientID == "" || c.ClientSecret == "" {
		f.err = errors.New("console_origin, client_id and client_secret are all required")
	}
	return f
}

// sameScheme refuses a usable file whose origin's scheme differs from the
// current tenant's. Every hostname shares one cookie setting, so an http
// tenant under an https console could never get its sign-in cookie back.
func sameScheme(currentOrigin string, files []credFile) {
	scheme := func(origin string) string { s, _, _ := strings.Cut(origin, "://"); return s }
	for i := range files {
		if f := &files[i]; f.err == nil && scheme(f.origin) != scheme(currentOrigin) {
			f.err = errors.New("console_origin must use the scheme of the console's public origin")
		}
	}
}

// want is what one refresh does with one hostname. load is the file to load
// the login client from, nil when nothing new is loaded. A hostname that is
// not loaded keeps whatever client it had.
type want struct {
	origin   string
	load     *credFile
	conflict []string
	// problem is why a file that last served this hostname could not be used.
	problem string
}

// plan applies the completeness and conflict rules to the files read.
//
// The known hostnames are the current host and the host of every usable file.
// A hostname named by two files, or by a file and the public origin, loads
// nothing new and keeps what it had. A file that cannot be used keeps the
// hostname it last served known, with its last good client. previous maps a
// file name to the hostname that file last served.
func plan(currentHost, currentOrigin string, files []credFile, previous map[string]string) map[string]*want {
	sameScheme(currentOrigin, files)
	out := map[string]*want{currentHost: {origin: currentOrigin}}
	named := map[string][]*credFile{}
	for i := range files {
		f := &files[i]
		if f.err == nil {
			named[f.host] = append(named[f.host], f)
		}
	}
	for host, fs := range named {
		w, ok := out[host]
		if !ok {
			w = &want{origin: fs[0].origin}
			out[host] = w
		}
		if host == currentHost || len(fs) > 1 {
			for _, f := range fs {
				w.conflict = append(w.conflict, f.name)
			}
			slices.Sort(w.conflict)
			continue
		}
		w.origin, w.load = fs[0].origin, fs[0]
	}
	reportUnusable(out, files, previous)
	return out
}

// reportUnusable records why each unusable file cannot be used, on the
// hostname it last served. A file that never served a hostname keeps the
// hostname it names known, without a client, so it answers 503 and is
// reported. A file whose console_origin does not parse names no hostname.
func reportUnusable(out map[string]*want, files []credFile, previous map[string]string) {
	for _, f := range files {
		if f.err == nil {
			continue
		}
		host, ok := previous[f.name]
		if !ok {
			host, ok = f.host, f.host != ""
		}
		if !ok {
			continue
		}
		if _, named := out[host]; !named {
			out[host] = &want{origin: f.origin}
		}
		out[host].problem = "file " + f.name + ": " + f.err.Error()
	}
}
