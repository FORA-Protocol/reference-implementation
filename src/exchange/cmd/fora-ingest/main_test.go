package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/catalogfeed"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// sampleFeedPath resolves the committed reference sample JSON-L fixture
// relative to this test file (deploy/fixtures/publisher/sample.jsonl at the
// repo root).
func sampleFeedPath() string {
	return filepath.Join("..", "..", "..", "..", "deploy", "fixtures", "publisher", "sample.jsonl")
}

// TestRun_MissingKeyFlagErrors asserts the ingester refuses to run when --key is
// absent: there is no committed default key any more, so the only safe behavior
// is a clear non-nil error naming the missing flag. This is the no-private-key-in-git invariant
// — the ingester cannot fall back to a tracked private key.
func TestRun_MissingKeyFlagErrors(t *testing.T) {
	// All other required flags are supplied so the only failure cause is --key.
	err := run([]string{
		"-exchange-url", "http://exchange:8081",
		"-tenant", "publisher.example",
	}, io.Discard)
	if err == nil {
		t.Fatal("run with no --key returned nil error; want a missing-key error")
	}
	// The error must be the explicit required-flag rejection, NOT a downstream
	// read error from a fallback default path — there is no committed default
	// key any more. The sentinel phrase proves validation fired before
	// any file access.
	if !strings.Contains(err.Error(), "--key is required") {
		t.Fatalf("error %q is not the explicit required-flag rejection for --key", err)
	}
}

// TestRun_MissingKeyFileErrors asserts that supplying --key pointing at a
// nonexistent file fails clearly rather than silently degrading.
func TestRun_MissingKeyFileErrors(t *testing.T) {
	err := run([]string{
		"-exchange-url", "http://exchange:8081",
		"-tenant", "publisher.example",
		"-key", "/nonexistent/path/to/key.json",
		sampleFeedPath(),
	}, io.Discard)
	if err == nil {
		t.Fatal("run with missing key file returned nil error; want a read error")
	}
}

// TestRun_MissingExchangeURLErrors and TestRun_MissingTenantErrors pin the other
// two required flags so the "required" doc comment is enforced, not aspirational.
// --exchange is deliberately absent from that list: it defaults to the host of
// --exchange-url, and ingest.Run's own tests pin the derivation.
func TestRun_MissingExchangeURLErrors(t *testing.T) {
	err := run([]string{
		"-tenant", "publisher.example",
		"-key", "/some/key.json",
	}, io.Discard)
	if err == nil {
		t.Fatal("run with no --exchange-url returned nil error; want a missing-flag error")
	}
	if !strings.Contains(err.Error(), "--exchange-url is required") {
		t.Fatalf("error %q is not the explicit required-flag rejection for --exchange-url", err)
	}
}

func TestRun_MissingTenantErrors(t *testing.T) {
	err := run([]string{
		"-exchange-url", "http://exchange:8081",
		"-key", "/some/key.json",
	}, io.Discard)
	if err == nil {
		t.Fatal("run with no --tenant returned nil error; want a missing-flag error")
	}
	if !strings.Contains(err.Error(), "--tenant is required") {
		t.Fatalf("error %q is not the explicit required-flag rejection for --tenant", err)
	}
}

// TestRun_CheckNeedsNoConnectionFlags proves --check is a local verdict. With
// none of --key, --exchange-url or --tenant it still runs; on a feed carrying
// an entry the Exchange's ingest tier would refuse (a bare pricing unit that
// is not a registered metering token) it returns an error and the report
// names the SDK rule, the field path and the token; on the committed sample
// feed it returns nil. Nothing is dialled and no key is read — there is no
// URL to dial and no key path to read.
func TestRun_CheckNeedsNoConnectionFlags(t *testing.T) {
	line := `{"domain":"publisher.example","path":"/article/bogus-unit","terms":[{"semantics":"enumerated",` +
		`"pricing":{"model":"per_unit","unit":"bogus-unit","rate":"0.01","currency":"EUR"}}]}` + "\n"
	bad := testfile.Write(t, "bad.jsonl", []byte(line))

	var report bytes.Buffer
	err := run([]string{"-check", bad}, &report)
	if err == nil {
		t.Fatal("--check over a feed with a violation returned nil; want an error so the process exits non-zero")
	}
	if !strings.Contains(err.Error(), "1 violation(s)") {
		t.Fatalf("error %q does not count the violation", err)
	}
	for _, want := range []string{
		"record 0 (publisher.example/article/bogus-unit): violation",
		"rule=pricing.unit.registered",
		"path=terms[0].pricing.unit",
		`token="bogus-unit"`,
		"check: records=1 violations=1 warnings=0",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("check report lacks %q:\n%s", want, report.String())
		}
	}

	report.Reset()
	if err := run([]string{"-check", sampleFeedPath()}, &report); err != nil {
		t.Fatalf("--check over the sample feed: %v\n%s", err, report.String())
	}
	if !strings.Contains(report.String(), "check: records=") || !strings.Contains(report.String(), "violations=0") {
		t.Fatalf("check report over the sample feed lacks a clean summary:\n%s", report.String())
	}
}

// TestRun_CheckAcceptsAWarningOnlyFeed pins the contract --check exists to
// allow: a feed the Exchange stores and merely warns about must exit 0. The
// warning is an unregistered bare restriction token, which is accepted and
// reported in the push response. Without this case the CLI suite covers only
// clean feeds and feeds with violations, and a verdict tightened to "no
// findings at all" would block a publisher from pushing a feed that pushes.
func TestRun_CheckAcceptsAWarningOnlyFeed(t *testing.T) {
	line := `{"domain":"publisher.example","path":"/article/odd-function","terms":[{"semantics":"enumerated",` +
		`"functions":["ai-input","totally-made-up-function"],"pricing":{"model":"free","rate":"0","currency":"EUR"}}]}` + "\n"
	warn := testfile.Write(t, "warn.jsonl", []byte(line))

	var report bytes.Buffer
	if err := run([]string{"-check", warn}, &report); err != nil {
		t.Fatalf("--check over a warning-only feed returned %v; a warning does not fail the check\n%s", err, report.String())
	}
	for _, want := range []string{
		"record 0 (publisher.example/article/odd-function): warning",
		"check: records=1 violations=0 warnings=1",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("check report lacks %q:\n%s", want, report.String())
		}
	}
}

// TestRun_CheckRefusesAnEmptyFeed pins that --check gives an empty feed the
// same refusal the push gives it. Nothing earlier catches one — it parses and
// it maps — so a check that reported zero findings over zero records would
// hand a CI preflight a green light for a feed the run rejects every time.
func TestRun_CheckRefusesAnEmptyFeed(t *testing.T) {
	empty := testfile.Write(t, "empty.jsonl", []byte("\n\n"))
	// The sentinel, not its sentence. The feed package exports ErrEmptyFeed and the
	// other two call sites match on it; matching the message here would fail on
	// a reword that changed no behaviour, and would pass for any other error
	// whose text happened to contain the phrase.
	if err := run([]string{"-check", empty}, io.Discard); !errors.Is(err, catalogfeed.ErrEmptyFeed) {
		t.Fatalf("--check over an empty feed returned %v; want ErrEmptyFeed", err)
	}
}

// TestRun_CheckRefusesAFeedThatDoesNotParse pins that --check is as strict as
// a push about the feed's shape: a line that is not a record is an error
// naming the line, exactly as Run would refuse it, not a clean report.
func TestRun_CheckRefusesAFeedThatDoesNotParse(t *testing.T) {
	broken := testfile.Write(t, "broken.jsonl", []byte(`{"domain":"publisher.example","unknown":1}`+"\n"))
	err := run([]string{"-check", broken}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("--check over an unparseable feed returned %v; want a parse error naming line 1", err)
	}
}

// writeLargeFeed writes n records whose one term carries an attribution
// obligation of detailBytes bytes, and returns the feed's path.
func writeLargeFeed(t *testing.T, n, detailBytes int) string {
	t.Helper()
	detail := strings.Repeat("a", detailBytes)
	var feed strings.Builder
	for i := range n {
		fmt.Fprintf(&feed, `{"domain":"publisher.example","path":"/tracks/%04d.mp3","terms":[{"semantics":"enumerated",`+
			`"pricing":{"model":"free","rate":"0","currency":"EUR"},`+
			`"obligations":[{"kind":"attribution","trigger":"on_distribution","detail":%q}]}]}`+"\n", i, detail)
	}
	return testfile.Write(t, "large.jsonl", []byte(feed.String()))
}

// TestRun_CheckReportsTheLargestSubmission pins the size half of --check: it
// prints the largest submission's encoded size; a feed whose full submission
// is over the Exchange's request size limit fails the check and names
// --batch; and the same feed passes at a batch that keeps every submission
// under the limit.
func TestRun_CheckReportsTheLargestSubmission(t *testing.T) {
	var report bytes.Buffer
	if err := run([]string{"-check", sampleFeedPath()}, &report); err != nil {
		t.Fatalf("--check over the sample feed: %v", err)
	}
	if !strings.Contains(report.String(), "check: largest submission is entries 0-") ||
		!strings.Contains(report.String(), "bytes of the 1048576 the Exchange reads") {
		t.Fatalf("check report lacks the size line:\n%s", report.String())
	}

	large := writeLargeFeed(t, 256, 4500)
	err := run([]string{"-check", large}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "entries 0-255") || !strings.Contains(err.Error(), "--batch") {
		t.Fatalf("--check over a feed past the size limit returned %v; want an error naming the submission and --batch", err)
	}

	report.Reset()
	if err := run([]string{"-check", "-batch", "128", large}, &report); err != nil {
		t.Fatalf("--check --batch 128 returned %v\n%s", err, report.String())
	}
	if !strings.Contains(report.String(), "largest submission is entries 0-127") {
		t.Fatalf("check report does not measure at the batch:\n%s", report.String())
	}
}

// TestRun_RefusesABatchOutsideTheBound pins that --batch is checked against
// the protocol's bound, on --check and on a push alike.
func TestRun_RefusesABatchOutsideTheBound(t *testing.T) {
	err := run([]string{"-check", "-batch", "257", sampleFeedPath()}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "batch 257 is outside 1-256") {
		t.Fatalf("--check --batch 257 returned %v; want the bound refusal", err)
	}
	err = run([]string{
		"-exchange-url", "http://exchange:8081", "-tenant", "publisher.example",
		"-key", "/nonexistent/key.json", "-batch", "0x", sampleFeedPath(),
	}, io.Discard)
	if err == nil {
		t.Fatal("a push with an unparseable --batch was accepted")
	}
	err = run([]string{
		"-exchange-url", "http://exchange:8081", "-tenant", "publisher.example",
		"-key", "/nonexistent/key.json", "-batch", "-1", sampleFeedPath(),
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "batch -1 is outside 1-256") {
		t.Fatalf("a push with --batch -1 returned %v; want the bound refusal before the key is read", err)
	}
}
