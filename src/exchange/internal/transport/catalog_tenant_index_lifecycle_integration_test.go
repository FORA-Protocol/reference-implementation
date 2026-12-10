//go:build integration

package transport_test

import (
	"errors"
	"strings"
	"testing"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The per-seat catalog index across a restart, a rebuild and a suspension. The
// fixture is newTwoTenantCatalog; every leg goes through the public RPCs.

// A new Exchange over the same database loads both seats' indexes at start,
// and each seat answers discovery as before. The restarted server is wired
// with a fresh in-memory account System of Record (restartExchange passes none),
// so the caller has no account on it and this test does not buy through it.
func TestTenantCatalog_RestartKeepsEachTenantsAnswers(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	srv := restartExchange(t, h)
	clientA := callerVia(h, srv.baseTransport, harnessExchangeDomain).client
	clientB := callerVia(h, srv.baseTransport, tenantBDomain()).client

	offerOn(t, h, clientA, harnessExchangeDomain, c.sharedURI, rateTenantA)
	offerOn(t, h, clientB, tenantBDomain(), c.sharedURI, rateTenantB)
	offerOn(t, h, clientB, tenantBDomain(), c.onlyBURI, rateTenantB)
	assertNotInCatalog(t, h, clientB, tenantBDomain(), c.onlyAURI)
	assertNotInCatalog(t, h, clientA, harnessExchangeDomain, c.onlyBURI)
}

// A push on seat A rebuilds the snapshot. Seat A answers for the new entry,
// and seat B's answers stay as they were, including for the URI both seats
// store.
func TestTenantCatalog_PushOnOneTenantLeavesTheOtherUnchanged(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	const pushedPath, pushedRate = "/articles/pushed-after-the-fixture", "0.09"
	pushedURI := seedResourceWithRate(t, h, pushedPath, pushedRate)

	clientB := clientAt(h, tenantBDomain())
	offerOn(t, h, h.exchangeClient, harnessExchangeDomain, pushedURI, pushedRate)
	offerOn(t, h, h.exchangeClient, harnessExchangeDomain, c.sharedURI, rateTenantA)
	assertNotInCatalog(t, h, clientB, tenantBDomain(), pushedURI)
	offer := offerOn(t, h, clientB, tenantBDomain(), c.sharedURI, rateTenantB)
	offerOn(t, h, clientB, tenantBDomain(), c.onlyBURI, rateTenantB)
	buyAndCheck(t, h, callerVia(h, h.baseTransport, tenantBDomain()), c.viewB(), offer)
}

// A suspended seat refuses discovery with its own kind, while the other seat
// still answers from its catalog.
func TestTenantCatalog_SuspendedTenantRefusesDiscoveryWhileTheOtherAnswers(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	setTenantStatusOf(t, h.pool, c.tenantB, repo.TenantStatusSuspended)

	_, err := discoverAt(h, clientAt(h, tenantBDomain()), tenantBDomain(), c.sharedURI)
	assertConnectCode(t, err, connect.CodeFailedPrecondition)
	var ce *connect.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Message(), kindTenantSuspended) {
		t.Fatalf("seat B refusal %v does not carry the kind %q", err, kindTenantSuspended)
	}
	offerOn(t, h, h.exchangeClient, harnessExchangeDomain, c.sharedURI, rateTenantA)
}
