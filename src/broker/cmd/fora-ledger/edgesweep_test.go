// Finding the delivery line: sweeping every edge log group in the regions
// CloudFront may have served from, and refusing argument values that are not
// the shape AWS gives them.
//
// Split from the delivery-line parser's own tests, which read a line once it
// has been found. The two answer different questions — "which region holds it"
// against "what does it say" — and the parser file had grown past the
// file-length gate.
package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAWS answers per region from a script. onlyGroup, when set, is the one
// log group that exists: every other group answers errNoSuchLogGroup in every
// region, as a site's group does in AWS until its function has run.
// The sweep asks every pair at once, so asked is guarded.
type fakeAWS struct {
	byRegion  map[string]string
	errors    map[string]error
	onlyGroup string
	mu        sync.Mutex
	asked     []string
}

func (f *fakeAWS) FilterLogEvents(_ context.Context, region, group, pattern string, _, _ time.Time) ([]string, error) {
	f.mu.Lock()
	f.asked = append(f.asked, region)
	f.mu.Unlock()
	if f.onlyGroup != "" && group != f.onlyGroup {
		return nil, errNoSuchLogGroup
	}
	if err, ok := f.errors[region]; ok {
		return nil, err
	}
	line, ok := f.byRegion[region]
	if !ok || !strings.Contains(line, pattern) {
		return nil, nil
	}
	return []string{line}, nil
}

func TestFindDelivery_sweepsRegionsAndReportsWhichOneServed(t *testing.T) {
	aws := &fakeAWS{
		byRegion: map[string]string{"us-east-1": lambdaLine},
		errors:   map[string]error{"eu-central-1": errNoSuchLogGroup},
	}
	regions := []string{"eu-central-1", "eu-west-1", "us-east-1", "us-west-2"}

	record, err := FindDelivery(
		context.Background(),
		aws,
		[]string{"/aws/lambda/us-east-1.edge"},
		regions,
		digestA,
		time.Unix(0, 0),
		time.Time{},
	)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if record == nil {
		t.Fatal("the record was in us-east-1 but the sweep found nothing")
	}
	if record.Region != "us-east-1" {
		t.Errorf("region = %q, want us-east-1", record.Region)
	}
	if len(aws.asked) != len(regions) {
		t.Errorf("queried %d regions, want every one of the %d", len(aws.asked), len(regions))
	}
}

// A region where the function has never run has no log group. That is the
// normal case for most of the swept list, so it must not end the sweep.
func TestFindDelivery_missingLogGroupDoesNotStopTheSweep(t *testing.T) {
	aws := &fakeAWS{
		byRegion: map[string]string{"us-west-2": lambdaLine},
		errors: map[string]error{
			"eu-central-1": errNoSuchLogGroup,
			"eu-west-1":    errNoSuchLogGroup,
			"us-east-1":    errNoSuchLogGroup,
		},
	}
	record, err := FindDelivery(context.Background(), aws, []string{"group"},
		[]string{"eu-central-1", "eu-west-1", "us-east-1", "us-west-2"}, digestA, time.Unix(0, 0), time.Time{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if record == nil || record.Region != "us-west-2" {
		t.Fatalf("record = %v, want one found in us-west-2", record)
	}
}

// Every region missing the group means the group name is wrong, not that the
// delivery is missing. Saying so is the difference between an operator fixing a
// flag and an operator doubting the chain.
func TestFindDelivery_groupMissingEverywhereIsReportedAsSuch(t *testing.T) {
	aws := &fakeAWS{errors: map[string]error{"eu-west-1": errNoSuchLogGroup, "us-east-1": errNoSuchLogGroup}}

	_, err := FindDelivery(
		context.Background(),
		aws,
		[]string{"typo-group"},
		[]string{"eu-west-1", "us-east-1"},
		digestA,
		time.Unix(0, 0),
		time.Time{},
	)
	if err == nil {
		t.Fatal("a log group that exists nowhere was reported as a normal empty result")
	}
	if !strings.Contains(err.Error(), "typo-group") {
		t.Errorf("error should name the group, got %q", err)
	}
}

// Nothing found, but the group exists: an ordinary empty result. The caller
// renders it as a gap with a reason, so it must not be an error.
func TestFindDelivery_noMatchIsNotAnError(t *testing.T) {
	aws := &fakeAWS{byRegion: map[string]string{"us-east-1": lambdaLine}}

	record, err := FindDelivery(
		context.Background(),
		aws,
		[]string{"group"},
		[]string{"us-east-1"},
		digestB,
		time.Unix(0, 0),
		time.Time{},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if record != nil {
		t.Errorf("found a record for a digest that was not logged: %+v", record)
	}
}

// A deployment runs one edge function per site, and the transaction does not
// say which site served it. A group that exists in no region is the other
// site's group, so the sweep moves on to the next group and finds the record
// there.
func TestFindDelivery_searchesEverySitesLogGroup(t *testing.T) {
	aws := &fakeAWS{byRegion: map[string]string{"us-east-1": lambdaLine}, onlyGroup: "music"}

	record, err := FindDelivery(context.Background(), aws, []string{"publisher", "music"},
		[]string{"eu-west-1", "us-east-1"}, digestA, time.Unix(0, 0), time.Time{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if record == nil || record.Region != "us-east-1" {
		t.Fatalf("record = %v, want the music group's record in us-east-1", record)
	}
	if len(aws.asked) != 4 {
		t.Errorf("asked %d group and region pairs, want 4", len(aws.asked))
	}
}

// Every pair is asked at once, but the answers are read in list order: a
// record in a later region wins over nothing in an earlier one, and the first
// region in the list wins when two hold the record.
func TestFindDelivery_readsTheAnswersInListOrder(t *testing.T) {
	aws := &fakeAWS{byRegion: map[string]string{"eu-west-2": lambdaLine, "us-west-1": lambdaLine}}

	record, err := FindDelivery(context.Background(), aws, []string{"group"},
		[]string{"us-east-1", "eu-west-2", "us-west-1"}, digestA, time.Unix(0, 0), time.Time{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if record == nil || record.Region != "eu-west-2" {
		t.Fatalf("record = %v, want the one in eu-west-2", record)
	}
}

func TestFindDelivery_realAWSFailureStopsTheSweep(t *testing.T) {
	aws := &fakeAWS{errors: map[string]error{"eu-west-1": errors.New("ExpiredToken: credentials expired")}}

	_, err := FindDelivery(
		context.Background(),
		aws,
		[]string{"group"},
		[]string{"eu-west-1", "us-east-1"},
		digestA,
		time.Unix(0, 0),
		time.Time{},
	)
	if err == nil {
		t.Fatal("an authentication failure was swallowed as a missing log group")
	}
	if !strings.Contains(err.Error(), "ExpiredToken") {
		t.Errorf("error should carry the AWS message, got %q", err)
	}
}

// The region becomes part of the CloudWatch endpoint's host name, so a value
// that is not a region could point the read at another host. The log group and
// the pattern are held to the shapes AWS and the digest take.
func TestCheckAWSArgs_refusesValuesThatAreNotTheirAWSShape(t *testing.T) {
	const goodGroup = "/aws/lambda/us-east-1.fora-edge"

	refused := []struct {
		name                   string
		region, group, pattern string
	}{
		{"region naming another host", "evil.example/", goodGroup, digestA},
		{"region redirecting the endpoint", "--endpoint-url=http://evil.example", goodGroup, digestA},
		{"log group as an option", "eu-west-1", "--profile=attacker", digestA},
		{"pattern as an option", "eu-west-1", goodGroup, "--query=*"},
		{"pattern that is not a digest", "eu-west-1", goodGroup, "'; rm -rf /"},
		{"empty region", "", goodGroup, digestA},
		{"empty log group", "eu-west-1", "", digestA},
		{"region with a space", "eu-west-1 extra", goodGroup, digestA},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAWSArgs(tc.region, tc.group, tc.pattern); err == nil {
				t.Errorf("checkAWSArgs(%q, %q, %q) accepted a value that is not its AWS shape",
					tc.region, tc.group, tc.pattern)
			}
		})
	}

	// The guard must not refuse what the tool legitimately passes.
	for _, region := range []string{"eu-central-1", "us-east-1", "ap-southeast-2", "us-gov-west-1"} {
		if err := checkAWSArgs(region, goodGroup, digestA); err != nil {
			t.Errorf("checkAWSArgs refused a real region %q: %v", region, err)
		}
	}
}
