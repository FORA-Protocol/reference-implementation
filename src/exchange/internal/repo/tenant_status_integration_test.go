//go:build integration

package repo_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// Persistence round-trips for a seat's state and its own settings. Each write
// goes through SeatProvisionRepo in a real transaction and is read back through
// TenantReadRepo. These are persistence round-trips, not protocol ones: the
// public surface that writes a seat's state is the setup command's activation,
// suspend and resume, which does not exist yet, so the provisioning port is the
// highest surface that reaches these columns.

func setTenantStatus(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string, status repo.TenantStatus, reason string,
) (int64, error) {
	t.Helper()
	var n int64
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		n, err = repo.NewSeatProvisionRepo().SetTenantStatus(ctx, tx, id, status, reason)
		return err
	})
	return n, err
}

// readTenantA reads back seat-a, the seat every test here creates first.
func readTenantA(t *testing.T, ctx context.Context, pool *pgxpool.Pool) repo.Tenant {
	t.Helper()
	tenant, err := repo.NewTenantReadRepo(sqlc.New(pool)).ByID(ctx, "seat-a")
	if err != nil {
		t.Fatalf("read seat-a: %v", err)
	}
	return tenant
}

func ptr(s string) *string { return &s }

func TestCreateSeatIfAbsentStoresTheTenantStateAndSettingsAndKeepsThemAfter(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	declared := repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k",
		Status: repo.TenantStatusPending, ConsoleHostname: "console.publisher.example",
		TermsURI: ptr("https://publisher.example/terms"), TermsDigest: ptr("sha-256=:abc=:"),
		DefaultAgentCredits: []byte(`{"USD": "5.00"}`),
	}
	first, created, err := createSeat(t, ctx, pool, declared)
	if err != nil || !created {
		t.Fatalf("CreateSeatIfAbsent = created %v, err %v; want a created seat", created, err)
	}
	if first.Status != repo.TenantStatusPending || first.ConsoleHostname != "console.publisher.example" ||
		*first.TermsURI != "https://publisher.example/terms" || *first.TermsDigest != "sha-256=:abc=:" ||
		string(first.DefaultAgentCredits) != `{"USD": "5.00"}` {
		t.Fatalf("created seat = %+v, want the declared state and settings", first)
	}

	changed := declared
	changed.Status, changed.ConsoleHostname = repo.TenantStatusActive, "other.publisher.example"
	changed.TermsURI, changed.TermsDigest, changed.DefaultAgentCredits = nil, nil, nil
	if _, created, err := createSeat(t, ctx, pool, changed); err != nil || created {
		t.Fatalf("second CreateSeatIfAbsent = created %v, err %v; want the stored seat", created, err)
	}
	if got := readTenantA(t, ctx, pool); !reflect.DeepEqual(got, first) {
		t.Fatalf("stored seat after a second declaration = %+v, want it unchanged: %+v", got, first)
	}
}

func TestCreateSeatIfAbsentLeavesNullSettingsNull(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	tenant, _, err := createSeat(t, ctx, pool, repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k", Status: repo.TenantStatusActive,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if tenant.ConsoleHostname != "" || tenant.TermsURI != nil || tenant.TermsDigest != nil ||
		tenant.DefaultAgentCredits != nil {
		t.Fatalf("seat without settings = %+v, want every setting NULL", tenant)
	}
}

func TestCreateSeatIfAbsentRefusesAConsoleHostnameAnotherTenantHolds(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	holder := repo.NewSeat{
		TenantID: "seat-a", Domain: "a.exchange.example", Ed25519KeyRef: "k",
		Status: repo.TenantStatusActive, ConsoleHostname: "console.publisher.example",
	}
	if _, _, err := createSeat(t, ctx, pool, holder); err != nil {
		t.Fatalf("seed the holder: %v", err)
	}
	// A hostname is case-insensitive, so the same name in other letters is held
	// too.
	for _, hostname := range []string{"console.publisher.example", "Console.Publisher.EXAMPLE"} {
		second := holder
		second.TenantID, second.Domain, second.ConsoleHostname = "seat-b", "b.exchange.example", hostname
		if _, _, err := createSeat(t, ctx, pool, second); !errors.Is(err, repo.ErrSeatDomainTaken) {
			t.Fatalf("a second seat on held console hostname %q: err = %v, want ErrSeatDomainTaken", hostname, err)
		}
	}
	if _, err := repo.NewTenantReadRepo(sqlc.New(pool)).ByID(ctx, "seat-b"); !errors.Is(err, repo.ErrTenantNotFound) {
		t.Fatalf("seat-b after the refusal: err = %v, want ErrTenantNotFound", err)
	}
}

// The seat is selected by the request Host, which compares without case, so a
// second seat on the same domain in other letters would make which seat answers
// depend on the order of a read. It is refused.
func TestCreateSeatIfAbsentRefusesADomainAnotherTenantHoldsInOtherLetters(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	holder := repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k", Status: repo.TenantStatusActive,
	}
	if _, _, err := createSeat(t, ctx, pool, holder); err != nil {
		t.Fatalf("seed the holder: %v", err)
	}
	second := holder
	second.TenantID, second.Domain = "seat-b", "EXCHANGE.Example"
	if _, _, err := createSeat(t, ctx, pool, second); !errors.Is(err, repo.ErrSeatDomainTaken) {
		t.Fatalf("a second seat on %q: err = %v, want ErrSeatDomainTaken", second.Domain, err)
	}
	if _, err := repo.NewTenantReadRepo(sqlc.New(pool)).ByID(ctx, "seat-b"); !errors.Is(err, repo.ErrTenantNotFound) {
		t.Fatalf("seat-b after the refusal: err = %v, want ErrTenantNotFound", err)
	}
}

func TestCreateSeatIfAbsentRefusesAnUnknownStatus(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	_, _, err := createSeat(t, ctx, pool, repo.NewSeat{TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k"})
	if !errors.Is(err, repo.ErrUnknownTenantStatus) {
		t.Fatalf("a seat with no status: err = %v, want ErrUnknownTenantStatus", err)
	}
}

func TestSetTenantStatusChangesStatusReasonAndTime(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	before, _, err := createSeat(t, ctx, pool, repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k", Status: repo.TenantStatusActive,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// now() is the transaction's start time, so the change must come from a
	// later transaction than the create to be seen to move.
	time.Sleep(10 * time.Millisecond)

	n, err := setTenantStatus(t, ctx, pool, "seat-a", repo.TenantStatusSuspended, "unpaid invoice")
	if err != nil || n != 1 {
		t.Fatalf("SetTenantStatus = %d rows, err %v; want 1 row", n, err)
	}
	after := readTenantA(t, ctx, pool)
	if after.Status != repo.TenantStatusSuspended || after.StatusReason != "unpaid invoice" {
		t.Fatalf("seat after suspend = status %q reason %q, want suspended with the reason", after.Status, after.StatusReason)
	}
	if !after.StatusChangedAt.After(before.StatusChangedAt) {
		t.Fatalf("status_changed_at = %v, want it later than %v", after.StatusChangedAt, before.StatusChangedAt)
	}
}

func TestSetTenantStatusRefusesAnUnknownStatusOrNoReasonAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	if _, _, err := createSeat(t, ctx, pool, repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k", Status: repo.TenantStatusActive,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	before := readTenantA(t, ctx, pool)

	if _, err := setTenantStatus(t, ctx, pool, "seat-a", "deleted", "gone"); !errors.Is(err, repo.ErrUnknownTenantStatus) {
		t.Fatalf("unknown status: err = %v, want ErrUnknownTenantStatus", err)
	}
	if _, err := setTenantStatus(t, ctx, pool, "seat-a", repo.TenantStatusSuspended, ""); !errors.Is(err,
		repo.ErrTenantStatusReasonMissing) {
		t.Fatalf("no reason: err = %v, want ErrTenantStatusReasonMissing", err)
	}
	if got := readTenantA(t, ctx, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("seat after two refused changes = %+v, want it unchanged: %+v", got, before)
	}
}

// SuspendSeatSQL is SQL text an operator runs by hand, so this test runs it as
// text: the statement itself is under test, and no other surface runs it. It
// must leave a seat as SetTenantStatus leaves it, with a quote in the reason.
func TestSuspendSeatSQLDoesWhatSetTenantStatusDoes(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	const reason = "the operator's reason"
	before := map[string]repo.Tenant{}
	for _, id := range []string{"seat-a", "seat-b"} {
		seat, _, err := createSeat(t, ctx, pool, repo.NewSeat{
			TenantID: id, Domain: id + ".exchange.example", Ed25519KeyRef: "k", Status: repo.TenantStatusActive,
		})
		if err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		before[id] = seat
	}
	// now() is the transaction's start time; see the test above.
	time.Sleep(10 * time.Millisecond)

	if _, err := setTenantStatus(t, ctx, pool, "seat-a", repo.TenantStatusSuspended, reason); err != nil {
		t.Fatalf("SetTenantStatus: %v", err)
	}
	if _, err := pool.Exec(ctx, repo.SuspendSeatSQL("seat-b", reason)); err != nil {
		t.Fatalf("run %q: %v", repo.SuspendSeatSQL("seat-b", reason), err)
	}
	reads := repo.NewTenantReadRepo(sqlc.New(pool))
	for _, id := range []string{"seat-a", "seat-b"} {
		got, err := reads.ByID(ctx, id)
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if got.Status != repo.TenantStatusSuspended || got.StatusReason != reason ||
			!got.StatusChangedAt.After(before[id].StatusChangedAt) {
			t.Errorf("%s after suspension = status %q reason %q changed at %v, want suspended with %q, later than %v",
				id, got.Status, got.StatusReason, got.StatusChangedAt, reason, before[id].StatusChangedAt)
		}
	}
}

func TestSetTenantStatusOnAMissingTenantChangesNoRow(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	n, err := setTenantStatus(t, ctx, pool, "no-such-seat", repo.TenantStatusActive, "setup passed")
	if err != nil || n != 0 {
		t.Fatalf("SetTenantStatus on a missing seat = %d rows, err %v; want 0 rows", n, err)
	}
}

// Setting a console hostname is refused when another seat holds that hostname
// in either column, in any letters, and the seat keeps its hostname.
func TestSetTenantConsoleHostnameRefusesAHostnameAnotherSeatHolds(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	for _, seat := range []repo.NewSeat{
		{
			TenantID: "seat-a", Domain: "a.exchange.example", Ed25519KeyRef: "k",
			Status: repo.TenantStatusActive, ConsoleHostname: "console-a.publisher.example",
		},
		{
			TenantID: "seat-b", Domain: "b.exchange.example", Ed25519KeyRef: "k",
			Status: repo.TenantStatusActive, ConsoleHostname: "console-b.publisher.example",
		},
	} {
		if _, _, err := createSeat(t, ctx, pool, seat); err != nil {
			t.Fatalf("seed %s: %v", seat.TenantID, err)
		}
	}
	for _, hostname := range []string{"B.Exchange.example", "CONSOLE-B.publisher.example"} {
		err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := repo.NewSeatProvisionRepo().SetTenantConsoleHostname(ctx, tx, "seat-a", hostname)
			return err
		})
		if !errors.Is(err, repo.ErrSeatDomainTaken) {
			t.Fatalf("seat-a on %q, held by seat-b: err = %v, want ErrSeatDomainTaken", hostname, err)
		}
	}
	if got := readTenantA(t, ctx, pool).ConsoleHostname; got != "console-a.publisher.example" {
		t.Fatalf("seat-a console hostname after the refusals = %q, want it unchanged", got)
	}
}
