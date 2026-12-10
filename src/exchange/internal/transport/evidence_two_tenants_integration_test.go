//go:build integration

package transport_test

import (
	"net/http"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// Evidence reads on two seats over one database. The publisher's read is
// scoped to the seat its console request reaches, so another seat's
// transaction is not found there. The operator plane's read has no seat and
// answers for a transaction of either seat.

// TestConsoleReads_DetailAtTheOtherTenantIsNotFound sells one page on seat A
// and grants the same publisher on a second seat over the same database. The
// publisher's evidence read for that sale on the second seat answers not
// found, the answer for a transaction that does not exist, while the same read
// on seat A answers with the sale's evidence and its reporting obligation.
//
// Legs: PushResources, DiscoverResources and ExecuteTransaction on seat A;
// the console's transaction-detail route on the second seat, then on seat A.
// The grant on the second seat is arranged through the production grant port,
// because no request path grants an existing payee on another seat.
func TestConsoleReads_DetailAtTheOtherTenantIsNotFound(t *testing.T) {
	p := startPublisherConsole(t, e2eFeeBps)
	s, sale := soldTo(t, p)
	second := p.secondSeatFor(t, s.actor, s.publisherID)

	status, body := second.post(t, consolePath(transport.ConsoleTransactionDetailPath),
		consoleapi.TransactionDetailRequest{Actor: s.actor, PublisherID: s.publisherID, TransactionID: sale.tx})
	assertRefused(t, "seat A's transaction on the second seat", status, body,
		http.StatusNotFound, consoleapi.ErrorKindNotFound)

	d := p.detail(t, s, sale.tx)
	if d.Evidence.TransactionID != sale.tx {
		t.Fatalf("seat A's evidence is for %q, want %q", d.Evidence.TransactionID, sale.tx)
	}
	if d.ObligationState == nil || d.ReportingStatus != consoleapi.ReportingPending {
		t.Errorf("seat A's detail: obligation %v, reporting_status %q; want a pending obligation",
			d.ObligationState, d.ReportingStatus)
	}
}

// TestAdminEvidence_AnswersForATransactionOfEitherTenant buys the same page on
// seat A and on seat B. The operator plane's evidence read, which has no seat,
// answers for both transactions with their own evidence and their own pending
// obligation.
//
// Legs: ExecuteTransaction on each seat's hostname; the operator evidence
// route on the internal listener.
func TestAdminEvidence_AnswersForATransactionOfEitherTenant(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	// The operator listener is started once, under the parent test, so it
	// outlives each subtest.
	adminURL := h.adminBaseURL(t)
	for _, s := range []tenantView{c.viewA(), c.viewB()} {
		t.Run(s.host, func(t *testing.T) {
			txID := boughtOn(t, c, s).GetTransactionId()
			view := readEvidence(t, h, adminURL, txID)
			if view.Evidence == nil || view.Evidence.TransactionID != txID {
				t.Fatalf("operator evidence for %s is %v, want that transaction's", txID, view.Evidence)
			}
			assertObligationState(t, h, txID, "PENDING", "")
		})
	}
}
