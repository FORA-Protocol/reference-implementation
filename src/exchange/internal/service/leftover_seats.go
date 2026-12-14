package service

import (
	"context"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// LeftoverSeatSuspendReason is the reason the suggested suspension of a seat
// left over from before the upgrade records.
const LeftoverSeatSuspendReason = "left over from before the upgrade to seats"

// LeftoverSeats lists the seats left over from before the Exchange served
// several seats: the seats that are active and have no ledger namespace, other
// than the current seat, the one whose domain is currentDomain (compared
// without case, as hostnames are). Such a seat takes new business but no
// money, because every billing call on it answers unavailable. Only a row that
// existed before the ledger namespace column can have none, because every
// seat inserted since gets one; the upgrade also made every such row active.
// The current seat is never listed, even while it has no namespace, so the
// list never names the seat the deployment runs on.
//
// It changes nothing. The boot warns about each listed seat at every start, and
// leaves suspending it to the operator.
//
// admin:cross_tenant — it reads every seat on purpose.
func LeftoverSeats(ctx context.Context, seats repo.TenantListRepo, currentDomain string) ([]repo.Tenant, error) {
	all, err := seats.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	var out []repo.Tenant
	for _, t := range all {
		if t.Status == repo.TenantStatusActive && t.LedgerNamespace == nil && !strings.EqualFold(t.Domain, currentDomain) {
			out = append(out, t)
		}
	}
	return out, nil
}

// SuspendSeatCommand is the seat setup command that suspends the seat tenantID
// with LeftoverSeatSuspendReason, each value quoted for a POSIX shell. The
// command also blocks the seat's entry in the Broker's seat registry, so it
// runs where the deployment keeps its seat directory.
func SuspendSeatCommand(tenantID string) string {
	return "fora-seat suspend --tenant " + shellQuote(tenantID) + " --reason " + shellQuote(LeftoverSeatSuspendReason)
}

// shellQuote quotes s for a POSIX shell: inside single quotes, with each single
// quote written as '\”.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
