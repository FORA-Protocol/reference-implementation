package billing_test

import (
	"errors"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
)

// TestSeatOf: a nil namespace (unassigned) and an empty tenant id are refused
// with ErrSeatLedgerUnassigned; the empty namespace is a valid one.
func TestSeatOf(t *testing.T) {
	empty, named := "", "tenant-a:"
	for name, tc := range map[string]struct {
		tenant string
		ns     *string
		want   billing.Seat
		err    error
	}{
		"empty namespace": {"tenant-a", &empty, billing.Seat{TenantID: "tenant-a"}, nil},
		"named namespace": {"tenant-a", &named, billing.Seat{TenantID: "tenant-a", LedgerNamespace: named}, nil},
		"nil namespace":   {"tenant-a", nil, billing.Seat{}, billing.ErrSeatLedgerUnassigned},
		"empty tenant":    {"", &named, billing.Seat{}, billing.ErrSeatLedgerUnassigned},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := billing.SeatOf(tc.tenant, tc.ns)
			if !errors.Is(err, tc.err) {
				t.Fatalf("SeatOf err = %v, want %v", err, tc.err)
			}
			if got != tc.want {
				t.Fatalf("SeatOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}
