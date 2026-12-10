package setup_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pagefetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/termspreset"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup/setuptest"
)

// TestCurrentTenantFilesAreUnchanged holds the files of a deployment's
// current tenant to the bytes the console produced when the Exchange was
// configured on the deployment rather than read from the tenant. The files
// under testdata/current-tenant were written by that earlier code, for the
// deployment exchange.example with its key directory at the well-known path.
// testTenant is what the tenant lookup now gives the same deployment, so a
// publisher of the current tenant downloads the same bytes as before.
func TestCurrentTenantFilesAreUnchanged(t *testing.T) {
	t.Parallel()
	pages := stubPages{site: pagefetch.Site{Page: pagefetch.Page{
		CanonicalURL: "https://" + testSiteDomain + "/articles/on-rivers", Title: "On rivers",
	}}}
	withPackages := testDeployment()
	withPackages.EdgePackageDir = setuptest.ReleaseDir(t)
	for _, c := range []struct {
		dir, cdn   string
		deployment setup.Deployment
	}{
		{"settings", "cloudflare", testDeployment()},
		{"cloudflare", "cloudflare", withPackages},
		{"cloudfront", "cloudfront", withPackages},
	} {
		site := testSite()
		site.CDN = c.cdn
		bundle, err := setup.NewBuilder(c.deployment, pages, termspreset.Defaults{Currency: "EUR"}).
			Build(testCtx(), site)
		if err != nil || bundle.Sample == nil {
			t.Fatalf("%s: Build: %v, sample %v", c.dir, err, bundle.Sample)
		}
		files := slices.Concat(bundle.Files, []setup.File{*bundle.Sample})
		want, err := os.ReadDir(filepath.Join("testdata", "current-tenant", c.dir))
		if err != nil || len(want) != len(files) {
			t.Fatalf("%s: %d files, want %d (%v)", c.dir, len(files), len(want), err)
		}
		for _, f := range files {
			golden, err := os.ReadFile(filepath.Join("testdata", "current-tenant", c.dir, f.Name))
			if err != nil {
				t.Fatalf("%s: %v", c.dir, err)
			}
			if !bytes.Equal(f.Body, golden) {
				t.Fatalf("%s/%s changed:\n got: %s\nwant: %s", c.dir, f.Name, f.Body, golden)
			}
		}
	}
}

// TestFilesNeedATenant: the files name the Exchange of the request's tenant,
// so a request without one gets no files rather than files naming no Exchange.
func TestFilesNeedATenant(t *testing.T) {
	t.Parallel()
	b := setup.NewBuilder(testDeployment(), nil, termspreset.Defaults{Currency: "EUR"})
	if _, err := b.Build(context.Background(), testSite()); err == nil {
		t.Fatal("files were built for a request that carries no tenant")
	}
	if _, err := setup.Manifest(context.Background(), testDeployment(), testSite()); err == nil {
		t.Fatal("a manifest was built for a request that carries no tenant")
	}
}
