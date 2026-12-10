package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// TenantKey is one key of a seat's rotation history (fora.tenant_keys).
type TenantKey struct {
	KeyRef      string
	PublishedAt time.Time
	// SwitchedAt is when the key began to sign; nil when it never has.
	SwitchedAt *time.Time
	// RetiredAt is when the key's file was deleted; nil while it is meant to
	// be in the seat's key folder.
	RetiredAt *time.Time
}

// ErrNoNextKey is returned by RecordSwitch when the seat has no recorded key
// under the ref that has never signed and is not retired; nothing is written.
var ErrNoNextKey = errors.New("repo: the seat has no next key under that ref")

// TenantKeyRepo records the rotation history of a seat's signing keys. The
// rotation command is its only writer. Every write runs in the caller's
// transaction.
type TenantKeyRepo interface {
	// RecordPublished records that the key's file was added at at. It reports
	// whether this call recorded it: false means it was recorded already.
	RecordPublished(ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time) (bool, error)
	// RecordSwitch makes keyRef the seat's signing key at at: it sets the
	// seat's ed25519_key_ref and the key's switched_at together. The key that
	// signed until now gets a row dated at if it has none. ErrNoNextKey writes
	// nothing.
	RecordSwitch(ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time) error
	// RecordRetired records that the key's file was deleted at at, giving a
	// key with no row one. It reports whether this call recorded it: false
	// means it was retired already.
	RecordRetired(ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time) (bool, error)
	// List is the seat's key history, oldest publication first.
	List(ctx context.Context, tenantID string) ([]TenantKey, error)
}

// NewTenantKeyRepo composes the key-history port over the fat sqlc.Querier;
// writes use the caller's transaction.
func NewTenantKeyRepo(q sqlc.Querier) TenantKeyRepo { return tenantKeyRepo{q: q} }

type tenantKeyRepo struct{ q sqlc.Querier }

func (tenantKeyRepo) RecordPublished(
	ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time,
) (bool, error) {
	n, err := sqlc.New(tx).RecordTenantKeyPublished(ctx, sqlc.RecordTenantKeyPublishedParams{
		TenantID: tenantID, KeyRef: keyRef, PublishedAt: pgTime(at),
	})
	if err != nil {
		return false, fmt.Errorf("record key %q published: %w", keyRef, err)
	}
	return n == 1, nil
}

func (tenantKeyRepo) RecordSwitch(ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time) error {
	q := sqlc.New(tx)
	seat, err := q.GetTenantByID(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("read seat %q: %w", tenantID, err)
	}
	n, err := q.RecordTenantKeySwitched(ctx, sqlc.RecordTenantKeySwitchedParams{
		TenantID: tenantID, KeyRef: keyRef, SwitchedAt: pgTime(at),
	})
	if err != nil {
		return fmt.Errorf("record key %q switched: %w", keyRef, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %q", ErrNoNextKey, keyRef)
	}
	if err := q.RecordTenantKeyStoppedSigning(ctx, sqlc.RecordTenantKeyStoppedSigningParams{
		TenantID: tenantID, KeyRef: seat.Ed25519KeyRef, PublishedAt: pgTime(at),
	}); err != nil {
		return fmt.Errorf("record key %q stopped signing: %w", seat.Ed25519KeyRef, err)
	}
	if _, err := (seatProvisionRepo{}).SetTenantEd25519KeyRef(ctx, tx, tenantID, keyRef); err != nil {
		return err
	}
	return nil
}

func (tenantKeyRepo) RecordRetired(
	ctx context.Context, tx pgx.Tx, tenantID, keyRef string, at time.Time,
) (bool, error) {
	n, err := sqlc.New(tx).RecordTenantKeyRetired(ctx, sqlc.RecordTenantKeyRetiredParams{
		TenantID: tenantID, KeyRef: keyRef, PublishedAt: pgTime(at),
	})
	if err != nil {
		return false, fmt.Errorf("record key %q retired: %w", keyRef, err)
	}
	return n == 1, nil
}

func (r tenantKeyRepo) List(ctx context.Context, tenantID string) ([]TenantKey, error) {
	rows, err := r.q.ListTenantKeys(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list the keys of seat %q: %w", tenantID, err)
	}
	out := make([]TenantKey, len(rows))
	for i, row := range rows {
		out[i] = TenantKey{
			KeyRef: row.KeyRef, PublishedAt: row.PublishedAt.Time,
			SwitchedAt: timeFromPG(row.SwitchedAt), RetiredAt: timeFromPG(row.RetiredAt),
		}
	}
	return out, nil
}
