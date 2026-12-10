package ingest_test

import (
	"fmt"
	"strings"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
)

func sizedEntries(sizes ...int) []*forav1.ResourceEntry {
	out := make([]*forav1.ResourceEntry, 0, len(sizes))
	for i, n := range sizes {
		title := strings.Repeat("t", n)
		out = append(out, &forav1.ResourceEntry{Domain: "publisher.example", Path: fmt.Sprintf("/e/%d", i), Title: &title})
	}
	return out
}

// TestSubmissionBound pins the batch rule: 0 is the protocol's bound, a value
// inside it is used as given, and one outside it is refused.
func TestSubmissionBound(t *testing.T) {
	bound, err := ingest.EntriesPerSubmission()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		batch, want int
		ok          bool
	}{{0, bound, true}, {1, 1, true}, {bound, bound, true}, {bound + 1, 0, false}, {-1, 0, false}} {
		got, err := ingest.SubmissionBound(tc.batch)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("SubmissionBound(%d) = %d, %v; want %d, ok=%v", tc.batch, got, err, tc.want, tc.ok)
		}
	}
}

// TestLargestSubmission pins that the split follows the batch and that the
// largest submission is found wherever it is in the feed, not only first.
func TestLargestSubmission(t *testing.T) {
	entries := sizedEntries(10, 10, 10, 400, 10)
	got, err := ingest.LargestSubmission(entries, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.First != 2 || got.Last != 3 {
		t.Fatalf("largest = entries %d-%d, want 2-3", got.First, got.Last)
	}
	small, err := ingest.LargestSubmission(entries[:1], 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bytes <= small.Bytes+400 {
		t.Fatalf("largest = %d bytes; it carries 400 more title bytes than the %d-byte single entry", got.Bytes, small.Bytes)
	}
	if _, err := ingest.LargestSubmission(entries, -1); err == nil {
		t.Fatal("a negative batch was accepted")
	}
}
