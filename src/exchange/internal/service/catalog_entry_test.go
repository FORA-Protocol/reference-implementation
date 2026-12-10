package service

import (
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
)

// TestEntryFromProto_URIMustNameTheDomain pins the host check entryFromProto
// runs on the catalog URI it joins from an entry's domain and path: the URI is
// stored only when it parses, carries no userinfo, and names exactly the pushed
// domain as its host. Each refused row breaks the conditions its name says, so
// removing any one of them — the parse, the userinfo check, the host
// comparison, or comparing Hostname instead of Host — turns at least one row
// red. The expected URIs are written out rather than built, so a change to how
// a page is named fails here instead of moving the expectation along with it.
func TestEntryFromProto_URIMustNameTheDomain(t *testing.T) {
	accepted := []struct{ name, domain, path, uri string }{
		{"a bare host", "publisher.example", "/premium/a.html", "https://publisher.example/premium/a.html"},
		{"a host with a port keeps the port", "edge:8787", "/x", "https://edge:8787/x"},
		{
			"a second slash only starts the path",
			"publisher.example",
			"//other.example/x",
			"https://publisher.example//other.example/x",
		},
		{
			"an at sign inside the path",
			"publisher.example",
			"/@other.example/x",
			"https://publisher.example/@other.example/x",
		},
		{"a valid percent escape", "publisher.example", "/news/caf%C3%A9", "https://publisher.example/news/caf%C3%A9"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			got, err := entryFromProto("tenant-x", &forav1.ResourceEntry{Domain: tc.domain, Path: tc.path})
			if err != nil {
				t.Fatalf("entryFromProto(%q, %q) refused: %v", tc.domain, tc.path, err)
			}
			if got.URI != tc.uri {
				t.Fatalf("URI = %q, want %q", got.URI, tc.uri)
			}
		})
	}

	refused := []struct{ name, domain, path string }{
		{"userinfo moves the host elsewhere", "demo.example", "@evil.attacker.example/pwned.txt"},
		{"userinfo naming the same host", "publisher.example", "@publisher.example/x"},
		{"a port the domain did not carry", "publisher.example", ":8443/x"},
		{"an extra label on the host", "publisher.example", ".evil.example/x"},
		{"a domain carrying a path", "publisher.example/x", "/y"},
		{"a domain carrying userinfo", "user@publisher.example", "/x"},
		{"a percent sign that starts no escape", "publisher.example", "/50%-off"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			entry := &forav1.ResourceEntry{Domain: tc.domain, Path: tc.path}
			if _, err := entryFromProto("tenant-x", entry); err == nil {
				t.Fatalf("entryFromProto(%q, %q) accepted an entry whose URI does not name the domain as its host",
					tc.domain, tc.path)
			}
		})
	}
}
