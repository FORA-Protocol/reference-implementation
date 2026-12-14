//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/seatsetup"
)

// A seat left over from before the upgrade is active and has no ledger
// namespace, so it takes new business but no money. Every start warns about
// each such seat other than the current seat, and changes nothing. These tests
// start the Exchange on an upgraded database that holds one leftover seat
// beside the seats that must not be warned about: the current seat, a
// suspended and a pending seat from before the upgrade, and a seat created
// after it. A seat's state is read with the seat setup command's status, the
// operator's read of a seat, and the suspension the warning advises is run
// through the same command.

// leftoverSeatWarning is the line the boot logs for each leftover seat.
const leftoverSeatWarning = "seat left over from before the upgrade: active with no ledger namespace, " +
	"so it takes no money; suspend it if it is retired"

// leftoverSeatReason is the reason the warning's suspension records.
const leftoverSeatReason = "left over from before the upgrade to seats"

// leftoverSeatsKept are the seats of leftoverSeatsDatabase that no start may
// change: every seat except the current one, which the one-time steps fill.
var leftoverSeatsKept = []string{"t_other", "t_retired", "t_pending", otherTenantID}

// leftoverSeatsDatabase is stepDatabase upgraded with seats around the current
// one: t_other (active), t_retired (suspended) and t_pending (pending), stored
// before the ledger namespace column and so without one, and otherTenantID,
// active and created after the column. It returns the database's DSN.
func leftoverSeatsDatabase(t *testing.T) string {
	t.Helper()
	dsn, pool := stepDatabase(t)
	seedOtherTenant(t, pool)
	seedSeat(t, pool, "t_retired", "retired.example", repo.TenantStatusSuspended)
	seedSeat(t, pool, "t_pending", "pending.example", repo.TenantStatusPending)
	reAddSchemaWithOtherSeat(t, dsn, legacytest.BeforeLedgerNamespace)
	return dsn
}

func TestLeftoverSeats_EveryStartWarnsOncePerLeftoverSeatAndChangesNothing(t *testing.T) {
	dsn := leftoverSeatsDatabase(t)
	before := seatStates(t, dsn, leftoverSeatsKept...)

	requireLeftoverWarnings(t, startExchangeLogged(t, stepEnv(t, dsn)), "t_other")
	requireLeftoverWarnings(t, startExchangeLogged(t, restart(t)), "t_other")
	if after := seatStates(t, dsn, leftoverSeatsKept...); !reflect.DeepEqual(after, before) {
		t.Fatalf("seats after two starts = %+v, want them unchanged: %+v", after, before)
	}
}

// The suspension the warning gives, run as the operator runs it, ends the
// warning at the next start.
func TestLeftoverSeats_TheSuspensionTheWarningGivesEndsTheWarning(t *testing.T) {
	dsn := leftoverSeatsDatabase(t)
	requireLeftoverWarnings(t, startExchangeLogged(t, stepEnv(t, dsn)), "t_other")

	runSeatSetup(t, dsn, "suspend", "--tenant", "t_other", "--reason", leftoverSeatReason)
	if st := seatStates(t, dsn, "t_other")["t_other"]; st.Status != "suspended" || st.StatusReason != leftoverSeatReason {
		t.Fatalf("t_other after the suspension = %s %q, want suspended with the reason", st.Status, st.StatusReason)
	}
	requireLeftoverWarnings(t, startExchangeLogged(t, restart(t)))
}

// The current seat is never warned about, even while it is active with no
// ledger namespace. On a normal start the ledger-namespace step gives it the
// empty namespace before the warning runs, so here that step and the ones after
// it are recorded by hand, and the current seat reaches the warning without a
// namespace.
func TestLeftoverSeats_TheCurrentSeatIsNeverWarnedAbout(t *testing.T) {
	dsn, _ := stepDatabase(t)
	legacytest.ReAddSchemaBelow(t, dsn, legacytest.BeforeLedgerNamespace)
	pool := sharedb.OpenForTest(t, context.Background(), dsn)
	runStepsBefore(t, pool, "ledger-namespace")
	recordStepsByHand(t, pool, ledgerNamespaceStep, requestClaimsStep, registrationsStep)

	requireLeftoverWarnings(t, startExchangeLogged(t, stepEnv(t, dsn)))
	st := seatStates(t, dsn, stepTenantID)[stepTenantID]
	if st.Status != "active" || st.LedgerNamespace != nil {
		t.Fatalf("the current seat = %s with namespace %v, want active with none: the warning saw another case",
			st.Status, st.LedgerNamespace)
	}
}

// requireLeftoverWarnings checks that a start warned once about each seat of
// ids, at WARN, with the seat's domain and both ways to suspend it, and about
// no other seat. The seats come in tenant id order.
func requireLeftoverWarnings(t *testing.T, logs *sharedtestutil.LogCapture, ids ...string) {
	t.Helper()
	recs := logs.Records(t, leftoverSeatWarning)
	if len(recs) != len(ids) {
		t.Fatalf("%d leftover-seat warnings, want %d for %v: %v", len(recs), len(ids), ids, recs)
	}
	domains := map[string]string{"t_other": "other.example"}
	for i, id := range ids {
		want := map[string]any{
			"level": "WARN", "tenant_id": id, "domain": domains[id],
			"suspend_command": "fora-seat suspend --tenant '" + id + "' --reason '" + leftoverSeatReason + "'",
			"suspend_sql": "UPDATE fora.tenants SET status = 'suspended', status_reason = '" + leftoverSeatReason +
				"', status_changed_at = now() WHERE tenant_id = '" + id + "';",
		}
		for key, value := range want {
			if recs[i][key] != value {
				t.Errorf("leftover-seat warning %d: %s = %v, want %v", i, key, recs[i][key], value)
			}
		}
	}
}

// recordStepsByHand records the one-time steps names through the step
// repository, as if they had run.
func recordStepsByHand(t *testing.T, pool *pgxpool.Pool, names ...string) {
	t.Helper()
	ctx := context.Background()
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		for _, name := range names {
			if _, err := repo.NewOneTimeStepRepo().Record(ctx, tx, name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("record the steps %v by hand: %v", names, err)
	}
}

// seatStates reads the stored state of each seat of ids with the seat setup
// command's status subcommand.
func seatStates(t *testing.T, dsn string, ids ...string) map[string]seatsetup.SeatState {
	t.Helper()
	out := map[string]seatsetup.SeatState{}
	for _, id := range ids {
		res := runSeatSetup(t, dsn, "status", "--tenant", id)
		if res.Seat == nil {
			t.Fatalf("fora-seat status --tenant %s reported no seat: %+v", id, res)
		}
		out[id] = *res.Seat
	}
	return out
}

// runSeatSetup runs the seat setup command, fora-seat, with args against the
// database at dsn and a seat directory of its own, and returns its result line.
// A run that does not exit 0 fails the test.
func runSeatSetup(t *testing.T, dsn string, args ...string) seatsetup.Result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := seatsetup.Run(context.Background(), args,
		seatsetup.Env{DSN: dsn, SeatDir: t.TempDir(), ExchangeDomain: stepTenantDomain},
		seatsetup.Deps{Clock: clock.System{}, Stdout: &stdout, Stderr: &stderr})
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	var res seatsetup.Result
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || code != 0 {
		t.Fatalf("fora-seat %s: exit %d (%v)\n%s%s", strings.Join(args, " "), code, err, stderr.String(), stdout.String())
	}
	return res
}
