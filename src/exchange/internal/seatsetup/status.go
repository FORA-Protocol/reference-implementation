package seatsetup

import (
	"context"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// SeatState is a seat as it is stored: the result line of status reports it.
type SeatState struct {
	Status          string    `json:"status"`
	StatusReason    string    `json:"status_reason"`
	StatusChangedAt time.Time `json:"status_changed_at"`
	// KeyRef is the key the seat signs with.
	KeyRef string `json:"key_ref"`
	// LedgerNamespace is nil while the seat has none.
	LedgerNamespace *string `json:"ledger_namespace"`
	// Keys is the rotation history of the seat's signing keys, oldest first.
	Keys []KeyState `json:"keys"`
}

// KeyState is one signing key of a seat and the times rotation recorded for it.
type KeyState struct {
	KeyRef      string     `json:"key_ref"`
	PublishedAt time.Time  `json:"published_at"`
	SwitchedAt  *time.Time `json:"switched_at"`
	RetiredAt   *time.Time `json:"retired_at"`
}

// status reports the seat and its key history, and changes nothing. It takes
// no lock, so it answers while another run holds the seat.
func status(ctx context.Context, r *runner, args []string) error {
	var tenantID string
	fs := newFlags("status", r.deps.Stderr)
	fs.StringVar(&tenantID, "tenant", "", "the seat's tenant id")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	r.rec.res.TenantID = tenantID
	if err := checkTenantID(tenantID); err != nil {
		return err
	}
	seat, err := r.readSeat(ctx, tenantID)
	if err != nil {
		return err
	}
	keys, err := repo.NewTenantKeyRepo(sqlc.New(r.pool)).List(ctx, tenantID)
	if err != nil {
		return failure("read the seat's key history: %w", err)
	}
	state := &SeatState{
		Status: string(seat.Status), StatusReason: seat.StatusReason, StatusChangedAt: seat.StatusChangedAt,
		KeyRef: seat.Ed25519KeyRef, LedgerNamespace: seat.LedgerNamespace, Keys: make([]KeyState, len(keys)),
	}
	for i, k := range keys {
		state.Keys[i] = KeyState{
			KeyRef: k.KeyRef, PublishedAt: k.PublishedAt, SwitchedAt: k.SwitchedAt, RetiredAt: k.RetiredAt,
		}
	}
	r.rec.res.Seat = state
	return nil
}
