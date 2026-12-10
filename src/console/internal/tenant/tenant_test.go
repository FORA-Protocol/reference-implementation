package tenant

import (
	"net/url"
	"slices"
	"testing"
)

// TestExchangeURL covers the address rule: the configured scheme, the
// lookup's hostname, and the configured port only when the hostname has none.
func TestExchangeURL(t *testing.T) {
	cases := []struct {
		configured, hostname, want string
	}{
		{"https://exchange.example", "exchange.publisher.example", "https://exchange.publisher.example"},
		{"http://exchange.example:8080", "exchange.publisher.example", "http://exchange.publisher.example:8080"},
		{"http://exchange.example:8080", "exchange.publisher.example:9090", "http://exchange.publisher.example:9090"},
		{"https://exchange.example", "exchange.publisher.example:9090", "https://exchange.publisher.example:9090"},
	}
	for _, c := range cases {
		u, err := url.Parse(c.configured)
		if err != nil {
			t.Fatal(err)
		}
		if got := exchangeURL(u, c.hostname); got != c.want {
			t.Errorf("exchangeURL(%q, %q) = %q, want %q", c.configured, c.hostname, got, c.want)
		}
	}
}

// TestParseOrigin accepts a scheme, a host and an optional port, and refuses
// anything else.
func TestParseOrigin(t *testing.T) {
	good := map[string]string{
		"https://Console.Publisher.example":      "console.publisher.example",
		"http://console.publisher.example:8085/": "console.publisher.example",
	}
	for raw, host := range good {
		if _, got, err := parseOrigin(raw); err != nil || got != host {
			t.Errorf("parseOrigin(%q) = %q, %v; want %q", raw, got, err, host)
		}
	}
	for _, raw := range []string{
		"", "console.publisher.example", "ftp://console.publisher.example",
		"https://console.publisher.example/path", "https://user@console.publisher.example",
		"https://console.publisher.example?q=1", "https:///",
	} {
		if _, _, err := parseOrigin(raw); err == nil {
			t.Errorf("parseOrigin(%q) accepted a value that is not an origin", raw)
		}
	}
}

// TestPlan covers the completeness and conflict rules.
func TestPlan(t *testing.T) {
	const current, origin = "console.example", "https://console.example"
	file := func(name, consoleOrigin string) credFile {
		return parseCredentials(name, []byte(`{"console_origin":"`+consoleOrigin+
			`","client_id":"c-`+name+`","client_secret":"s"}`))
	}
	broken := parseCredentials("broken.json", []byte(`{"console_origin":"https://b.example"}`))
	files := []credFile{
		file("a.json", "https://a.example"),
		file("b1.json", "https://b.example"), file("b2.json", "https://B.example:8443"),
		file("current.json", "https://console.example"),
		broken,
	}
	wants := plan(current, origin, files, map[string]string{"broken.json": "old.example"})

	if w := wants["a.example"]; w == nil || w.load == nil || w.load.name != "a.json" || w.conflict != nil {
		t.Errorf("a single usable file is not loaded: %+v", w)
	}
	if w := wants["b.example"]; w == nil || w.load != nil || !slices.Equal(w.conflict, []string{"b1.json", "b2.json"}) {
		t.Errorf("a hostname two files name is not a conflict: %+v", w)
	}
	if w := wants[current]; w == nil || w.load != nil || !slices.Equal(w.conflict, []string{"current.json"}) {
		t.Errorf("a file naming the current hostname is not a conflict: %+v", w)
	}
	if w := wants["old.example"]; w == nil || w.load != nil || w.problem == "" {
		t.Errorf("a hostname whose file broke is not kept with the reason: %+v", w)
	}
	if len(wants) != 4 {
		t.Errorf("known hostnames = %d, want 4", len(wants))
	}
}
