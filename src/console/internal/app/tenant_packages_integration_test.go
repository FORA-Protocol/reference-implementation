//go:build integration

package app_test

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
)

// TestTenants_EachHostnamesEdgePackageNamesItsOwnKeyDirectory downloads, from
// a site's page on each hostname, the package its publisher installs at the
// edge: the Worker package behind Cloudflare and the Lambda@Edge package behind
// CloudFront. Self-service setup offers no Fastly package, so there is none to
// download. The edge verifies a delivered URL against the key directory the
// package names, so each must name its own tenant's directory and nothing of
// the other tenant's Exchange. "Nothing" means no address of it: the README
// in each package also gives the deployment's one support address, which may
// share the other Exchange's domain without naming that Exchange.
func TestTenants_EachHostnamesEdgePackageNamesItsOwnKeyDirectory(t *testing.T) {
	for _, c := range []struct {
		provider cdn.Provider
		file     string
	}{
		{cdn.ProviderCloudflare, setup.FileCloudflarePackage},
		{cdn.ProviderCloudFront, setup.FileLambdaPackage},
	} {
		t.Run(string(c.provider), func(t *testing.T) {
			f, _ := startTwoTenants(t, withDetector(newStubDetector(c.provider)), withEdgePackages(t))
			b := f.onSecond(t, harmoniaClaims())
			b.addSecondSite(t)
			for _, h := range []struct {
				browser          *consoleFixture
				site, own, other string
			}{
				{b, secondTenantSite, secondExchangeDomain, testExchangeDomain},
				{f, "stoa.example", testExchangeDomain, secondExchangeDomain},
			} {
				what := c.file + " of " + h.site
				text := packageText(t, what, h.browser.get2(t, web.DomainPrefix+h.site+"/files/"+c.file))
				mustContain(t, what, text, "https://"+h.own+forawellknown.WBAPath)
				mustNotContain(t, what, text, "//"+h.other)
			}
		})
	}
}

// packageText is every entry of a downloaded package, one after another.
func packageText(t *testing.T, what, body string) string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatalf("%s is not a zip: %v", what, err)
	}
	var text strings.Builder
	for _, entry := range archive.File {
		rc, err := entry.Open()
		if err != nil {
			t.Fatalf("%s: open %s: %v", what, entry.Name, err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("%s: read %s: %v", what, entry.Name, err)
		}
		text.Write(raw)
	}
	return text.String()
}
