//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
	"golang.org/x/time/rate"
)

// Writing an agent's identity is new business wherever it happens: the agent
// self-signup route, and a catalog push from a caller the Exchange has not met,
// which registers that caller before it verifies the push. A seat that may not
// take new business refuses both before anything is stored.
//
// The register route is driven over real HTTP behind the production public
// surface and the real agent registry; the push through the signed Catalog RPC.
// Whether the agent was stored is read through the production agent repository,
// because the Exchange has no public route that reads an agent's identity.

func TestTenantIdentityAdmission_TheRegisterRouteStoresNoAgentUnlessTheTenantIsActive(t *testing.T) {
	// Three requests from one address: the limiter must not be what refuses.
	fx := setupRegisterFixture(t, transport.AgentsRegisterOptions{
		LimiterFactory: func() *rate.Limiter { return rate.NewLimiter(rate.Inf, 0) },
	})
	body, err := json.Marshal(map[string]string{"agent_id": fx.agentID, "discovery_url": fx.agentID})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status repo.TenantStatus
		says   string
	}{
		{repo.TenantStatusPending, "not active yet"},
		{repo.TenantStatusSuspended, "suspended"},
	} {
		setTenantStatusOf(t, fx.pool, "t_register", tc.status)
		code, raw := postRegister(t, fx, body)
		if code != http.StatusBadRequest || !strings.Contains(string(raw), tc.says) {
			t.Fatalf("register on a %s seat = %d %s, want 400 saying %q", tc.status, code, raw, tc.says)
		}
		assertAgentNotStored(t, fx.queries, fx.agentID)
	}

	setTenantStatusOf(t, fx.pool, "t_register", repo.TenantStatusActive)
	if code, raw := postRegister(t, fx, body); code != http.StatusOK {
		t.Fatalf("register on the active seat = %d %s, want 200", code, raw)
	}
}

func TestTenantIdentityAdmission_AFirstContactPushStoresNoCallerOnASuspendedTenant(t *testing.T) {
	h := newPushHarness(t)
	callerID := "caller.example"
	h.publisher.setContributors(callerID)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h.publishAgent(t, callerID, priv)
	client := h.signedCat(callerID, priv)
	push := func() error {
		_, err := client.PushResources(h.ctx, connect.NewRequest(newPushRequest(h.tenantID, callerID,
			[]*forav1.ResourceEntry{{Domain: h.publisherDom, Path: "/articles/first-contact"}})))
		return err
	}

	setTenantStatusOf(t, h.pool, h.tenantID, repo.TenantStatusSuspended)
	if err := push(); connect.CodeOf(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), kindTenantSuspended) {
		t.Fatalf("first-contact push on a suspended seat: err = %v, want failed_precondition %s", err, kindTenantSuspended)
	}
	assertAgentNotStored(t, h.queries, callerID)

	setTenantStatusOf(t, h.pool, h.tenantID, repo.TenantStatusActive)
	if err := push(); err != nil {
		t.Fatalf("first-contact push on the active seat: %v", err)
	}
}

// assertAgentNotStored reads agentID through the production agent repository
// (no public route reads an agent's identity) and fails if it was stored.
func assertAgentNotStored(t *testing.T, q sqlc.Querier, agentID string) {
	t.Helper()
	if _, err := repo.NewAgentRepo(q).ByID(t.Context(), agentID); !errors.Is(err, repo.ErrAgentNotFound) {
		t.Fatalf("agent %s after a refused registration: err = %v, want not found", agentID, err)
	}
}
