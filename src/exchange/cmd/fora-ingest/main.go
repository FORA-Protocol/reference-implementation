// Command fora-ingest reads a FORA JSON-L feed, maps every record to a
// proto-exact fora.v1.ResourceEntry with its restriction tokens canonicalised,
// then signs and pushes them to the Exchange through the protocol SDK's
// catalog client, over the CatalogService.PushResources RPC — there is no
// direct-SQL path. Every request is signed with a catalog-contributor Ed25519
// key (RFC 9421) whose kid must be registered as an authorized contributor in
// the publisher's fora.json.
//
// A feed larger than the wire bound on one submission is pushed as several
// submissions in feed order, each stored or refused whole. The verdict — the
// accepted count, the warnings, and per submission what was stored, refused
// or not sent — is reported to stderr. The exit status is the whole pass/fail
// signal: the process exits non-zero on the first submission that did not
// store, so a partial catalog never passes silently, and re-running the same
// feed converges.
//
// Not every stopped run is a refusal, and the report says which it was. A
// submission the Exchange refused is printed REFUSED and stored nothing. One
// that got no answer at all — a deadline, a dropped connection — is printed
// NOT CONFIRMED, because the Exchange may have committed it after the client
// stopped listening. Both exit non-zero; only the second may already be stored.
//
// With --check the feed is only parsed, mapped and validated locally with the
// SDK's entry validation — no key, no Exchange, no tenant — and the process
// exits non-zero when any entry carries a violation, listing every finding
// with its rule id and field path. A feed without violations is then
// measured: the check prints the encoded size of its largest submission and
// fails when that is over the Exchange's request size limit. --batch sets
// fewer entries per submission than the protocol's bound, for the check and
// the push alike, which is the remedy for a feed of large entries.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/catalogfeed"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "fora-ingest: %v\n", err)
		os.Exit(1)
	}
}

// run parses flags, reads the feed, and drives the ingest pipeline — or, under
// --check, the local feed check — writing the verdict to report.
func run(args []string, report io.Writer) error {
	fs := flag.NewFlagSet("fora-ingest", flag.ContinueOnError)
	check := fs.Bool(
		"check",
		false,
		"validate the feed locally and exit non-zero on any violation: parse, map and run the SDK's "+
			"entry validation; needs no --key, --exchange-url or --tenant, and never dials",
	)
	exchangeURL := fs.String("exchange-url", "", "Exchange base URL (required), e.g. http://exchange:8081")
	// The recipient the push is addressed to. It defaults to the host of
	// --exchange-url, because an Exchange is reached at its own identity and a
	// second flag for the same fact could only ever disagree with the first.
	//
	// The override exists for a routing shim in front of the Exchange — a test
	// harness reaching it through a mapped 127.0.0.1 port, where the dialled
	// host names no Exchange at all. Outside that, leave it unset.
	exchangeDomain := fs.String(
		"exchange",
		"",
		"recipient Exchange's bare domain; defaults to the host of --exchange-url, "+
			"override only when dialling through a port mapping",
	)
	fs.StringVar(exchangeDomain, "exchange-domain", "", "alias for --exchange")
	tenantID := fs.String("tenant", "", "tenant_id the entries are pushed under (required)")
	// --key has NO default: there is no committed contributor key to fall back
	// to. An operator must supply an explicitly-generated keypair path or
	// the ingester refuses to run. Mint one with
	// scripts/gen-contributor-key.sh <contributor-id> and pass its path here.
	keyPath := fs.String(
		"key",
		"",
		"path to the catalog-contributor Ed25519 keypair JSON (required; no default)",
	)
	// Fewer entries per submission than the protocol allows, for a feed whose
	// entries are large enough that a full submission is over the Exchange's
	// request size limit. --check reports the largest submission's size at
	// the same setting.
	batch := fs.Int(
		"batch",
		0,
		"most entries per submission; 0 means the protocol's bound. Lower it when --check reports a "+
			"submission over the Exchange's request size limit",
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	// A batch outside the protocol's bound is refused before anything else, so
	// a push cannot read the key and the feed only to fail at the first send.
	if _, err := ingest.SubmissionBound(*batch); err != nil {
		return err
	}
	// The connection flags are checked before the feed is opened, so a
	// missing flag is reported as such and never as a feed error. --check
	// needs none of them: it has no Exchange to reach and no key to sign with.
	if !*check {
		if err := requireConnectionFlags(*exchangeURL, *tenantID, *keyPath); err != nil {
			return err
		}
	}

	feed, err := openFeed(fs.Args())
	if err != nil {
		return err
	}

	if *check {
		return runCheck(feed, *batch, report)
	}
	_, err = ingest.Run(context.Background(), ingest.Options{
		ExchangeURL: *exchangeURL,
		Exchange:    *exchangeDomain,
		TenantID:    *tenantID,
		KeyPath:     *keyPath,
		Feed:        feed,
		Report:      report,
		Clk:         clock.System{},
		Batch:       *batch,
	})
	return err
}

// requireConnectionFlags refuses a push run that lacks any of the three flags a
// push cannot do without, naming the missing one.
func requireConnectionFlags(exchangeURL, tenantID, keyPath string) error {
	if exchangeURL == "" {
		return errors.New("--exchange-url is required")
	}
	if tenantID == "" {
		return errors.New("--tenant is required")
	}
	if keyPath == "" {
		return errors.New("--key is required: supply an explicitly-generated " +
			"Ed25519 contributor keypair path (no committed default exists)")
	}
	return nil
}

// openFeed returns the feed to read: the file the first positional argument
// names, or standard input when there is none.
func openFeed(positional []string) (io.Reader, error) {
	if len(positional) == 0 {
		return os.Stdin, nil
	}
	raw, err := configuredfile.Read(positional[0])
	if err != nil {
		return nil, fmt.Errorf("open feed: %w", err)
	}
	return bytes.NewReader(raw), nil
}

// runCheck drives the local feed check and turns a feed with any violation
// into a non-nil error, so main exits non-zero on it. The findings are written
// to report before the verdict, so a refused feed lists every reason. A feed
// with no violation is then measured: the largest submission at batch entries
// is reported, and one over the Exchange's request size limit fails the
// check, because the Exchange would refuse it.
func runCheck(feed io.Reader, batch int, report io.Writer) error {
	raw, err := io.ReadAll(feed)
	if err != nil {
		return fmt.Errorf("read feed: %w", err)
	}
	result, err := catalogfeed.Check(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	catalogfeed.WriteCheckReport(report, result)
	if !result.OK() {
		return fmt.Errorf("check: %d violation(s) across %d record(s); the Exchange would refuse the push",
			result.Violations(), result.Records)
	}
	return checkSize(raw, batch, report)
}

// checkSize maps the feed again and reports its largest submission. The feed
// already passed Check, so parsing and mapping cannot fail here for a reason
// Check did not report.
func checkSize(raw []byte, batch int, report io.Writer) error {
	records, err := catalogfeed.ParseJSONL(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	entries, err := catalogfeed.MapRecords(records)
	if err != nil {
		return err
	}
	largest, err := ingest.LargestSubmission(entries, batch)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(report, "check: largest submission is entries %d-%d, %d bytes of the %d the Exchange reads\n",
		largest.First, largest.Last, largest.Bytes, ingest.SubmissionByteLimit)
	if largest.Bytes > ingest.SubmissionByteLimit {
		return fmt.Errorf("check: submission of entries %d-%d is %d bytes, over the Exchange's %d-byte limit; "+
			"pass a smaller --batch", largest.First, largest.Last, largest.Bytes, ingest.SubmissionByteLimit)
	}
	return nil
}
