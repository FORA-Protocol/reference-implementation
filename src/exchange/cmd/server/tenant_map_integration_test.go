//go:build integration

package main

import (
	"net/http"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// Two tenants whose domains differ only in port answer to one hostname. The
// database admits the pair, because the two domains differ as text.
const (
	twinHost     = "seat-twin.example"
	twinPortHost = "seat-twin.example:8081"
	dotDomain    = "seat-dot.example."
)

func TestTenantMap_TenantsThatShareAHostnameStopTheStart(t *testing.T) {
	dsn, pool := stepDatabase(t)
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_twin", Domain: twinHost})
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_twin_port", Domain: twinPortHost})
	stepEnv(t, dsn)

	err := startOnce(t)
	if !strings.Contains(err.Error(), "share the hostname") || !strings.Contains(err.Error(), twinHost) {
		t.Fatalf("run() = %v, want the refusal of two tenants on %q", err, twinHost)
	}
}

// A reread that finds two tenants on one hostname is refused, and the map read
// before it keeps serving. The reread runs on a 30-second timer, so this test
// calls Load twice on a map built as startTenantMap builds it.
func TestTenantMap_ARereadThatFindsASharedHostnameKeepsTheLastMap(t *testing.T) {
	_, pool := stepDatabase(t)
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_twin", Domain: twinHost})
	m := tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), clock.System{}, discardLogger())
	if err := m.Load(t.Context()); err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Tenants are read in tenant_id order, so the reread reads t_new before it
	// reaches the second twin.
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_new", Domain: "seat-new.example"})
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_twin_port", Domain: twinPortHost})
	err := m.Load(t.Context())
	if err == nil || !strings.Contains(err.Error(), "share the hostname") {
		t.Fatalf("reread = %v, want the refusal of two tenants on %q", err, twinHost)
	}
	if e, ok := m.ByHost(twinPortHost); !ok || e.Tenant.ID != "t_twin" {
		t.Fatalf("after the refused reread %s selects %+v (found %v), want the last map's t_twin", twinPortHost, e.Tenant, ok)
	}
	for _, id := range []string{"t_new", "t_twin_port"} {
		if _, ok := m.ByID(id); ok {
			t.Fatalf("the refused reread added %s to the map", id)
		}
	}
}

// A tenant whose stored domain is not a bare domain answers unavailable on the
// hostname it is stored under, and a healthy tenant in the same process keeps
// serving. A trailing dot is not a bare domain, yet a request can still name
// that host.
func TestTenantMap_ATenantWhoseDomainIsNotBareIsUnavailable(t *testing.T) {
	dsn, pool := stepDatabase(t)
	seedSettingsTenant(t, pool, repo.NewSeat{TenantID: "t_dot", Domain: dotDomain})
	seedSettingsTenant(t, pool, repo.NewSeat{Domain: ownTermsTenant})
	addr := stepEnv(t, dsn)
	startExchange(t, addr)

	if status, body := getAs(t, addr, dotDomain, forawellknown.WBAPath); status != http.StatusServiceUnavailable {
		t.Fatalf("key directory of %s = %d %q, want 503", dotDomain, status, body)
	}
	if status, body := getAs(t, addr, ownTermsTenant, forawellknown.WBAPath); status != http.StatusOK {
		t.Fatalf("key directory of the healthy %s = %d %q, want 200", ownTermsTenant, status, body)
	}
}
