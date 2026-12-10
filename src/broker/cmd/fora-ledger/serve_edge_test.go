// The public page with its edge delivery leg: the edge's record is read through
// the AWSRunner seam, the same one the CLI's sweep tests use. CloudWatch is the
// external API here, so the seam is where it is replaced; the Exchange admin
// plane is the same httptest stand-in the other page tests use.
package main

import (
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func edgePageServer(t *testing.T, adminURL string, aws AWSRunner) *httptest.Server {
	t.Helper()
	cfg := Config{
		AdminURL: adminURL, Timeout: 10 * time.Second, AWS: aws,
		EdgeLogGroups: []string{"/aws/lambda/us-east-1.site-edge", "/aws/lambda/us-east-1.music-edge"},
		EdgeRegions:   []string{"us-east-1"},
	}
	ts := httptest.NewServer(newServer(cfg, noBroker(), slog.New(slog.DiscardHandler)).routes())
	t.Cleanup(ts.Close)
	return ts
}

// With log groups configured, the page reads the edge's record: the delivery
// check holds, the rows show the delivery without the serving region, and the
// "not read" notice is gone.
// The record is in the second site's group, as a music purchase's would be.
func TestServe_edgeLegShowsTheDelivery(t *testing.T) {
	t.Parallel()
	f := pageFixture(t)
	aws := &fakeAWS{
		byRegion:  map[string]string{"us-east-1": strings.ReplaceAll(lambdaLine, digestA, f.URLDigest)},
		onlyGroup: "/aws/lambda/us-east-1.music-edge",
	}
	admin := adminStub(t, serveEvidence(t, f))
	status, page := fetchPage(t, http.MethodGet, pageFor(edgePageServer(t, admin.URL, aws).URL, pageTx))
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, page)
	}
	want := `badge-held">Holds</span>` + "\n" + `<span class="assertion-name">Delivered URL`
	if !strings.Contains(page, want) {
		t.Error("the delivery check does not hold on the page")
	}
	if !strings.Contains(page, "authorized delivery") {
		t.Error("the page lacks the delivery row")
	}
	// The region tells roughly where the buyer was; only the operator sees it.
	checkNoLeak(t, page, "served from", "us-east-1")
	for _, gone := range []string{html.EscapeString(deliveryNotice), html.EscapeString(pageDeliveryAbsence)} {
		if strings.Contains(page, gone) {
			t.Errorf("the page still says %q", gone)
		}
	}
	checkNoLeak(t, page, admin.URL)
}

// A delivery record never changes once written, so the page keeps a found one:
// a second visit for the same transaction reads nothing from CloudWatch.
func TestServe_aFoundDeliveryIsReadOnce(t *testing.T) {
	t.Parallel()
	f := pageFixture(t)
	aws := &fakeAWS{byRegion: map[string]string{"us-east-1": strings.ReplaceAll(lambdaLine, digestA, f.URLDigest)}}
	admin := adminStub(t, serveEvidence(t, f))
	ts := edgePageServer(t, admin.URL, aws)
	asked := make([]int, 0, 2)
	for range 2 {
		if status, page := fetchPage(t, http.MethodGet, pageFor(ts.URL, pageTx)); status != http.StatusOK {
			t.Fatalf("status %d:\n%s", status, page)
		}
		asked = append(asked, len(aws.asked))
	}
	if asked[0] == 0 || asked[1] != asked[0] {
		t.Errorf("CloudWatch calls after each visit = %v, want the second visit to add none", asked)
	}
}

// An AWS error can name the account and the role. The page shows a fixed
// sentence instead and keeps the rest of the chain; the operator reads the
// error in the server's log.
func TestServe_edgeReadFailureShowsNoAWSDetail(t *testing.T) {
	t.Parallel()
	f := pageFixture(t)
	const detail = "AccessDeniedException: User: arn:aws:sts::123456789012:assumed-role/demo-ledger/i-0abc"
	aws := &fakeAWS{errors: map[string]error{"us-east-1": errors.New(detail)}}
	admin := adminStub(t, serveEvidence(t, f))
	status, page := fetchPage(t, http.MethodGet, pageFor(edgePageServer(t, admin.URL, aws).URL, pageTx))
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, page)
	}
	if !strings.Contains(page, html.EscapeString(edgeReadFailed)) {
		t.Errorf("the page lacks %q", edgeReadFailed)
	}
	checkNoLeak(t, page, "arn:aws", "123456789012", "AccessDenied", "demo-ledger")
}
