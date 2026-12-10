package importer

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	sdkconnect "github.com/FORA-Protocol/protocol/sdk/go/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TestPlanListings_OneItemPerActiveSeatAndSite plans a run over two active
// seats that both list one site, and a pending and a suspended seat. Each seat
// that is not active gets the one importer.seat.skipped line the Exchange
// runbook tells operators to look for, naming the seat, its domain and its
// status.
func TestPlanListings_OneItemPerActiveSeatAndSite(t *testing.T) {
	t.Parallel()
	seatA := repo.Tenant{ID: "seat-a", Domain: "exchange.example", Status: repo.TenantStatusActive}
	seatB := repo.Tenant{ID: "seat-b", Domain: "exchange-b.example", Status: repo.TenantStatusActive}
	pending := repo.Tenant{ID: "seat-p", Domain: "pending.example", Status: repo.TenantStatusPending}
	suspended := repo.Tenant{ID: "seat-s", Domain: "suspended.example", Status: repo.TenantStatusSuspended}
	stoaOnA := repo.ImportListing{TenantID: "seat-a", Domain: "stoapress.example"}
	harmoniaOnA := repo.ImportListing{TenantID: "seat-a", Domain: "harmonia.example"}
	stoaOnB := repo.ImportListing{TenantID: "seat-b", Domain: "stoapress.example"}
	eligible := map[string][]repo.ImportListing{
		"seat-a": {stoaOnA, harmoniaOnA},
		"seat-b": {stoaOnB},
		"seat-p": {{TenantID: "seat-p", Domain: "stoapress.example"}},
		"seat-s": {{TenantID: "seat-s", Domain: "stoapress.example"}},
	}
	var read []string
	logs, logger := testutil.NewLogCapture()

	plan, err := planListings([]repo.Tenant{seatA, pending, seatB, suspended},
		func(tenantID string) ([]repo.ImportListing, error) {
			read = append(read, tenantID)
			return eligible[tenantID], nil
		}, logger)
	if err != nil {
		t.Fatal(err)
	}
	want := []tenantListings{
		{tenant: seatA, listings: []repo.ImportListing{stoaOnA, harmoniaOnA}},
		{tenant: seatB, listings: []repo.ImportListing{stoaOnB}},
	}
	if !reflect.DeepEqual(plan, want) {
		t.Errorf("plan = %+v, want %+v", plan, want)
	}
	records := logs.Records(t, "importer.seat.skipped")
	skipped := make([]string, 0, len(records))
	for _, rec := range records {
		skipped = append(skipped, fmt.Sprintf("%v %v %v", rec["tenant_id"], rec["domain"], rec["status"]))
	}
	wantSkipped := []string{
		"seat-p pending.example " + string(repo.TenantStatusPending),
		"seat-s suspended.example " + string(repo.TenantStatusSuspended),
	}
	if !reflect.DeepEqual(skipped, wantSkipped) {
		t.Errorf("importer.seat.skipped lines = %v, want one for the pending and one for the suspended seat",
			skipped)
	}
	if !reflect.DeepEqual(read, []string{"seat-a", "seat-b"}) {
		t.Errorf("listings read for %v, want only the active seats", read)
	}
}

// TestPlanListings_AFailedReadNamesTheSeat: a seat whose listings cannot be
// read stops the plan with an error naming that seat.
func TestPlanListings_AFailedReadNamesTheSeat(t *testing.T) {
	t.Parallel()
	seat := repo.Tenant{ID: "seat-a", Status: repo.TenantStatusActive}
	plan, err := planListings([]repo.Tenant{seat}, func(string) ([]repo.ImportListing, error) {
		return nil, errors.New("connection reset")
	}, testutil.DiscardLogger())
	if err == nil || !strings.Contains(err.Error(), "seat-a") || plan != nil {
		t.Fatalf("plan %v, err %v; want no plan and an error naming seat-a", plan, err)
	}
}

// TestAggregate_OutcomeOfEachSubmissionMix covers the outcome and the counts
// aggregate derives from a run's submissions, for 300 entries sent in three
// submissions of 100.
func TestAggregate_OutcomeOfEachSubmissionMix(t *testing.T) {
	t.Parallel()
	refused := &sdkconnect.CallError{Kind: sdkconnect.CallRefused, Op: "push resources"}
	unreachable := &sdkconnect.CallError{Kind: sdkconnect.CallUnreachable, Op: "push resources"}
	stored := func(first, last int) ingest.SubmissionResult {
		return ingest.SubmissionResult{First: first, Last: last, Accepted: int32(last - first + 1)}
	}
	failed := func(first, last int, err error) ingest.SubmissionResult {
		return ingest.SubmissionResult{First: first, Last: last, Err: err}
	}
	for name, tc := range map[string]struct {
		submissions []ingest.SubmissionResult
		err         error
		want        repo.ImportOutcome
	}{
		"every submission stored": {
			[]ingest.SubmissionResult{stored(0, 99), stored(100, 199), stored(200, 299)},
			nil,
			repo.ImportOutcome{Outcome: repo.ImportOutcomeComplete, Entries: 300, Accepted: 300},
		},
		"a later submission refused": {
			[]ingest.SubmissionResult{stored(0, 99), failed(100, 199, refused)},
			refused,
			repo.ImportOutcome{
				Outcome: repo.ImportOutcomePartial, Entries: 300, Accepted: 100, Refused: 100, Unsent: 100,
				FailureReason: refused.Error(),
			},
		},
		"a later submission never answered": {
			[]ingest.SubmissionResult{stored(0, 99), failed(100, 199, unreachable)},
			unreachable,
			repo.ImportOutcome{
				Outcome: repo.ImportOutcomeUnconfirmed, Entries: 300, Accepted: 100, Unconfirmed: 100,
				Unsent: 100, FailureReason: unreachable.Error(),
			},
		},
		"the seat never answered": {
			[]ingest.SubmissionResult{failed(0, 99, unreachable)},
			unreachable,
			repo.ImportOutcome{
				Outcome: repo.ImportOutcomeUnconfirmed, Entries: 300, Unconfirmed: 100, Unsent: 200,
				FailureReason: unreachable.Error(),
			},
		},
		"the first submission refused": {
			[]ingest.SubmissionResult{failed(0, 99, refused)},
			refused,
			repo.ImportOutcome{
				Outcome: repo.ImportOutcomeFailed, Entries: 300, Refused: 100, Unsent: 200,
				FailureReason: refused.Error(),
			},
		},
	} {
		got := aggregate(300, 0, ingest.PushReport{Submissions: tc.submissions}, tc.err)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: aggregate = %+v, want %+v", name, got, tc.want)
		}
	}
}

// TestListingVerdict_AnythingButCompleteFailsTheRun: a complete listing is
// logged at INFO and passes the run; every other outcome is logged at WARN and
// fails it.
func TestListingVerdict_AnythingButCompleteFailsTheRun(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[string]bool{
		repo.ImportOutcomeComplete:    false,
		repo.ImportOutcomeFailed:      true,
		repo.ImportOutcomePartial:     true,
		repo.ImportOutcomeUnconfirmed: true,
	} {
		failsRun, level := listingVerdict(outcome)
		wantLevel := slog.LevelInfo
		if want {
			wantLevel = slog.LevelWarn
		}
		if failsRun != want || level != wantLevel {
			t.Errorf("%s: fails the run %t at %s, want %t at %s", outcome, failsRun, level, want, wantLevel)
		}
	}
}
