//go:build integration

package repo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// Persistence round-trips for the switch of a seat's signing key: written
// through SeatProvisionRepo in a real transaction and read back through
// TenantReadRepo. The rotation command that will call it does not exist yet,
// so the provisioning port is the highest surface that reaches the column.
// Which key then signs is tested through the public surface in the transport
// package.

func setKeyRef(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id, ref string) (int64, error) {
	t.Helper()
	var n int64
	err := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		n, err = repo.NewSeatProvisionRepo().SetTenantEd25519KeyRef(ctx, tx, id, ref)
		return err
	})
	return n, err
}

func TestSetTenantEd25519KeyRefSwitchesTheSigningKey(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	if _, _, err := createSeat(t, ctx, pool, repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k1", Status: repo.TenantStatusActive,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if n, err := setKeyRef(t, ctx, pool, "seat-a", "k2"); err != nil || n != 1 {
		t.Fatalf("switch = %d rows, err %v; want 1 row", n, err)
	}
	if got := readTenantA(t, ctx, pool).Ed25519KeyRef; got != "k2" {
		t.Fatalf("ed25519_key_ref = %q, want k2", got)
	}
}

func TestSetTenantEd25519KeyRefRefusesAnEmptyRefAndMissesAMissingTenant(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	if _, _, err := createSeat(t, ctx, pool, repo.NewSeat{
		TenantID: "seat-a", Domain: "exchange.example", Ed25519KeyRef: "k1", Status: repo.TenantStatusActive,
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := setKeyRef(t, ctx, pool, "seat-a", ""); !errors.Is(err, repo.ErrTenantKeyRefMissing) {
		t.Fatalf("empty ref: err = %v, want ErrTenantKeyRefMissing", err)
	}
	if got := readTenantA(t, ctx, pool).Ed25519KeyRef; got != "k1" {
		t.Fatalf("ed25519_key_ref after a refused switch = %q, want k1", got)
	}
	if n, err := setKeyRef(t, ctx, pool, "no-such-seat", "k2"); err != nil || n != 0 {
		t.Fatalf("switch of a missing seat = %d rows, err %v; want 0 rows", n, err)
	}
}
