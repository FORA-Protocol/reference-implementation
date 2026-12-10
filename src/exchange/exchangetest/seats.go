//go:build integration

package exchangetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
)

// The states a seat can be in, for Seat.Status and SetSeatStatus.
const (
	SeatPending   = string(repo.TenantStatusPending)
	SeatActive    = string(repo.TenantStatusActive)
	SeatSuspended = string(repo.TenantStatusSuspended)
)

// Seat is another seat a suite adds beside the one Start seeds.
type Seat struct {
	// Domain is the hostname the seat's Exchange answers on.
	Domain string
	// ConsoleHostname is the hostname of the seat's publisher console. Empty
	// leaves the seat without one.
	ConsoleHostname string
	// Status is the seat's state. Empty is SeatActive.
	Status string
}

// AddSeat seeds another seat on this Exchange's database and returns its
// tenant id. The Exchange serves it from its next request on, on its own
// Domain; the test server's client reaches it under that hostname.
//
// It arranges the seat through the provisioning repository, the port a
// deployment's boot fixture and setup command use, because no request creates
// or changes a seat.
func (e *Exchange) AddSeat(t testing.TB, s Seat) string {
	t.Helper()
	id := repotest.SeedSeat(t, t.Context(), e.pool, repotest.Seat{Domain: s.Domain})
	if s.ConsoleHostname != "" {
		e.SetConsoleHostname(t, id, s.ConsoleHostname)
	}
	if s.Status != "" && s.Status != SeatActive {
		e.SetSeatStatus(t, id, s.Status)
	}
	return id
}

// SetConsoleHostname gives the seat seatID the console hostname hostname, the
// way the setup command does. Empty clears it. The console's tenant lookup
// answers for the hostname from then on.
func (e *Exchange) SetConsoleHostname(t testing.TB, seatID, hostname string) {
	t.Helper()
	e.provision(t, "set the console hostname", func(r repo.SeatProvisionRepo, tx pgx.Tx) (int64, error) {
		return r.SetTenantConsoleHostname(t.Context(), tx, seatID, hostname)
	})
}

// SetSeatStatus moves the seat seatID to status, the way the setup command
// does.
func (e *Exchange) SetSeatStatus(t testing.TB, seatID, status string) {
	t.Helper()
	e.provision(t, "set the seat status", func(r repo.SeatProvisionRepo, tx pgx.Tx) (int64, error) {
		return r.SetTenantStatus(t.Context(), tx, seatID, repo.TenantStatus(status), "set by a test")
	})
}

// provision runs one write of the provisioning repository in a transaction
// and fails the test unless it changed exactly one seat.
func (e *Exchange) provision(t testing.TB, what string, write func(repo.SeatProvisionRepo, pgx.Tx) (int64, error)) {
	t.Helper()
	var n int64
	err := sharedb.WithTx(t.Context(), e.pool, func(tx pgx.Tx) error {
		var werr error
		n, werr = write(repo.NewSeatProvisionRepo(), tx)
		return werr
	})
	if err != nil || n != 1 {
		t.Fatalf("exchangetest: %s: %d seats changed, %v", what, n, err)
	}
}
