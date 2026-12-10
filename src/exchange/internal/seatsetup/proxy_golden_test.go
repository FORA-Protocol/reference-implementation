package seatsetup

import (
	"os"
	"path/filepath"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TestProxySiteMatchesTheProxyTestFiles compares the seat's site file, in both
// of its shapes, with the files under testdata/proxy. The proxy container test
// in deploy/terraform/scripts/tests loads those same files into a real Caddy,
// so a change of the shape here fails this test until the files are updated,
// and the updated files then go through Caddy.
func TestProxySiteMatchesTheProxyTestFiles(t *testing.T) {
	ownTerms := "https://own.exchange.example/terms"
	cases := []struct {
		name, file, legalPath string
		tenant                repo.Tenant
	}{
		{
			name: "shared terms", file: "shared-terms.caddy", legalPath: "/legal",
			tenant: repo.Tenant{Domain: "shared.exchange.example", ConsoleHostname: "console-shared.example"},
		},
		{
			name: "own terms", file: "own-terms.caddy", legalPath: "/legal",
			tenant: repo.Tenant{Domain: "own.exchange.example", ConsoleHostname: "console-own.example", TermsURI: &ownTerms},
		},
		{
			name: "no shared terms", file: "own-terms.caddy", legalPath: "",
			tenant: repo.Tenant{Domain: "own.exchange.example", ConsoleHostname: "console-own.example"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", "proxy", c.file))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(proxySite(c.tenant, c.legalPath)); got != string(want) {
				t.Errorf("proxySite differs from testdata/proxy/%s:\n--- got\n%s\n--- want\n%s", c.file, got, want)
			}
		})
	}
}
