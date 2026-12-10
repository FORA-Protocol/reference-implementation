package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
)

// deliveryEvent names the record the edge worker emits for a verified
// delivery. It must stay byte-equal to the worker's own DELIVERY_EVENT constant
// in src/edge/src/log.ts — this tool finds a delivery by that name, so the two
// sides disagreeing means every chain renders its delivery leg as missing.
const deliveryEvent = "edge.deliver.authorized"

// FindDelivery sweeps every log group in every region for the delivery record
// carrying urlHash and returns the first match.
//
// A deployment can run more than one edge function, one per publisher site, and
// each writes its own log group. The transaction does not say which site served
// it, so every group is searched.
//
// The sweep exists because Lambda@Edge writes its logs into the region of the
// point of presence that served the request, not into the function's home
// region, and nothing tells us in advance which that was. A region with no log
// group for this function simply has not served a request here yet — that is
// the normal case for most of the list, so it is skipped rather than reported.
// Only a sweep that finds no group in any region is an error, because then the
// names are wrong.
//
// Every group and region pair is asked at once: one after another, two groups
// in fourteen regions take longer than the public page may wait. The answers
// are then read in list order, so the result is the one an ordered sweep would
// give: the first pair that holds the record or fails decides.
//
// The filter pattern is the digest itself. CloudWatch matches it as a plain
// substring of the message, which finds the record without this tool having to
// state anything about how the message is laid out.
func FindDelivery(
	ctx context.Context, runner AWSRunner, logGroups, regions []string, urlHash string, since, until time.Time,
) (*evidencechain.DeliveryRecord, error) {
	type answer struct {
		group, region string
		messages      []string
		err           error
	}
	answers := make([]*answer, 0, len(logGroups)*len(regions))
	var wg sync.WaitGroup
	for _, group := range logGroups {
		for _, region := range regions {
			a := &answer{group: group, region: region}
			answers = append(answers, a)
			wg.Go(func() { a.messages, a.err = runner.FilterLogEvents(ctx, region, group, urlHash, since, until) })
		}
	}
	wg.Wait()
	searched := 0
	for _, a := range answers {
		switch {
		case errors.Is(a.err, errNoSuchLogGroup):
			continue
		case a.err != nil:
			return nil, fmt.Errorf("log group %s, region %s: %w", a.group, a.region, a.err)
		}
		searched++
		record, err := firstDeliveryRecord(a.messages)
		if err != nil {
			return nil, fmt.Errorf("log group %s, region %s: %w", a.group, a.region, err)
		}
		if record != nil {
			record.Region = a.region
			return record, nil
		}
	}
	if searched == 0 {
		return nil, fmt.Errorf("no log group of %s exists in any of the %d swept regions",
			strings.Join(logGroups, ", "), len(regions))
	}
	return nil, nil
}

func firstDeliveryRecord(messages []string) (*evidencechain.DeliveryRecord, error) {
	for _, message := range messages {
		record, err := parseDeliveryLine(message)
		if err != nil {
			return nil, err
		}
		if record != nil {
			return record, nil
		}
	}
	return nil, nil
}

// missingRequired names the first field the worker always writes that this
// record does not carry, or "" when every one of them is present. The names are
// the wire names, so the message says what a reader would grep the logs for.
func missingRequired(r *evidencechain.DeliveryRecord) string {
	for _, f := range []struct {
		name  string
		value string
	}{
		{"url_hash", r.URLHash},
		{"outcome", r.Outcome},
		{"method", r.Method},
		{"path", r.Path},
		{"request_id", r.RequestID},
	} {
		if f.value == "" {
			return f.name
		}
	}
	return ""
}

// parseDeliveryLine recovers the record from one collected log line, or answers
// nil for a line that is not a delivery record.
//
// The Lambda runtime prefixes every console write with its own envelope —
// timestamp, invocation id and level, tab-separated — so the line looks like:
//
//	2026-08-16T14:21:55.123Z\t8e1c…\tINFO\tedge.deliver.authorized {"url_hash":…}
//
// The envelope is stripped by finding the event name, which also rejects any
// other record the filter's substring match happened to catch. What follows the
// event name is the JSON payload the worker serialized; the worker serializes
// it precisely so this step is a JSON parse rather than a guess at whichever
// runtime's object-inspection format wrote the line.
func parseDeliveryLine(message string) (*evidencechain.DeliveryRecord, error) {
	start := strings.Index(message, deliveryEvent)
	if start < 0 {
		return nil, nil
	}
	payload := strings.TrimSpace(message[start+len(deliveryEvent):])
	if !strings.HasPrefix(payload, "{") {
		return nil, fmt.Errorf("delivery record has no JSON payload: %q", truncate(message, 200))
	}
	var record evidencechain.DeliveryRecord
	if err := json.Unmarshal([]byte(payload), &record); err != nil {
		return nil, fmt.Errorf("decode delivery record: %w (line %q)", err, truncate(message, 200))
	}
	// A payload whose keys this struct does not name decodes CLEANLY — encoding/json
	// ignores what it cannot place — and yields a record whose every field is empty.
	// That is the shape a cross-language rename takes: the worker renames a key, its
	// own test is updated alongside, and nothing here objects. The line is still
	// found, because the CloudWatch filter matches the digest as a substring of the
	// raw line and the digest is still in it under the new key.
	//
	// Left unchecked, rows 5 and 6 then render with blanks and the delivered-URL
	// assertion reports FAILED — which an operator reads as tampering rather than as
	// two components disagreeing about a field name. Refusing the record here turns
	// that into "not read: ...", which is what actually happened.
	//
	// All five are required because the worker always writes all five: method,
	// path and request_id come from the base every record carries, and the
	// request id is minted when the caller sends none. Missing any of them means
	// the payload is not the record this parser was written for. Accepting a
	// partial one renders row 5 with a blank method, a blank path, or a blank
	// correlator — each a fact stated as empty rather than as unknown.
	if missing := missingRequired(&record); missing != "" {
		return nil, fmt.Errorf(
			"delivery record carries no %s, so the worker and this parser disagree "+
				"about the payload's field names (line %q)",
			missing, truncate(message, 200))
	}
	return &record, nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// errNoSuchLogGroup marks the one AWS failure the sweep treats as ordinary: the
// function has no log group in that region because it has not run there.
var errNoSuchLogGroup = errors.New("log group does not exist in this region")

// awsRegion and awsLogGroup are the shapes AWS itself accepts for these two
// names. Anything outside them cannot address a real resource.
var (
	awsRegion   = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	awsLogGroup = regexp.MustCompile(`^[A-Za-z0-9_./#-]{1,512}$`)
)

// checkAWSArgs refuses any value that is not the shape AWS gives that name.
//
// The region becomes part of the endpoint's host name, so an unchecked value
// could point the read at another host. These three values arrive from operator
// flags and from the evidence row, which is remote data, so they are validated
// here rather than trusted.
func checkAWSArgs(region, logGroup, pattern string) error {
	if !awsRegion.MatchString(region) {
		return fmt.Errorf("%q is not an AWS region name", region)
	}
	if !awsLogGroup.MatchString(logGroup) {
		return fmt.Errorf("%q is not a usable CloudWatch log group name", logGroup)
	}
	// The pattern is a digest computed here from the evidence row, so hex is
	// the only shape it can legitimately take.
	if !isHex(pattern) {
		return fmt.Errorf("filter pattern %q is not a hex digest", pattern)
	}
	return nil
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// AWSRunner is the narrow slice of AWS this tool needs: the messages of the log
// events in one group and region that match the pattern, written from since
// until until. A zero until leaves the window open. It is an interface so
// the sweep's loops and the record parsing are testable without AWS.
type AWSRunner interface {
	FilterLogEvents(ctx context.Context, region, logGroup, pattern string, since, until time.Time) ([]string, error)
}

// SDKRunner reads CloudWatch through the AWS SDK. Credentials come from the
// SDK's default chain: on a workstation the operator's profile or SSO session,
// in the public page's container the VM's instance role through the metadata
// service. This tool passes none and hardcodes no profile. The configuration is
// loaded on the first read, so a run that never reads the edge never loads it.
type SDKRunner struct {
	once sync.Once
	cfg  aws.Config
	err  error
}

func (r *SDKRunner) FilterLogEvents(
	ctx context.Context, region, logGroup, pattern string, since, until time.Time,
) ([]string, error) {
	if err := checkAWSArgs(region, logGroup, pattern); err != nil {
		return nil, err
	}
	r.once.Do(func() { r.cfg, r.err = config.LoadDefaultConfig(context.WithoutCancel(ctx)) })
	if r.err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", r.err)
	}
	client := cloudwatchlogs.NewFromConfig(r.cfg, func(o *cloudwatchlogs.Options) { o.Region = region })
	input := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName:  aws.String(logGroup),
		FilterPattern: aws.String(pattern),
		StartTime:     aws.Int64(since.UnixMilli()),
	}
	if !until.IsZero() {
		input.EndTime = aws.Int64(until.UnixMilli())
	}
	pages := cloudwatchlogs.NewFilterLogEventsPaginator(client, input)
	var messages []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			if _, missing := errors.AsType[*types.ResourceNotFoundException](err); missing {
				return nil, errNoSuchLogGroup
			}
			return nil, fmt.Errorf("filter log events: %w", err)
		}
		for _, event := range page.Events {
			messages = append(messages, aws.ToString(event.Message))
		}
	}
	return messages, nil
}
