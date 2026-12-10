//go:build integration

package transport_test

import (
	"errors"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/google/uuid"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// Usage reports on two seats of one Exchange. The obligation table has no
// tenant column, so every obligation read of the report path reaches the seat
// through the transaction row. A report at seat B for a transaction bought on
// seat A answers not_found, the same answer an unknown transaction gets, and
// leaves seat A's obligation as it was.
//
// The fixture is newTwoTenantCatalog: seat A (the harness seat) and seat B,
// each selling the same page, with the harness agent registered and funded on
// both. Every purchase goes in through ExecuteTransaction on a seat's
// hostname, every report through ReportUsage on a seat's hostname, and every
// obligation is read back through the operator evidence route. Each leg is a
// round-trip through a public surface.
//
// No test here asserts the typed usage-report rejection detail: the Exchange
// sends none on any refusal yet. The tests assert the Connect code, the
// untouched obligation, and the owning seat's later answer.

// reportedQuantity is what every report here states. A report is never refused
// for its quantity, so the owning seat accepts it.
const reportedQuantity = 1

// boughtOn buys the shared page on the seat s as the harness agent and returns
// the delivered item, failing the test if the purchase delivered nothing.
func boughtOn(t *testing.T, c *twoTenantCatalog, s tenantView) *forav1.TransactionResultItem {
	t.Helper()
	h := c.h
	caller := callerVia(h, h.baseTransport, s.host)
	offer := offerOn(t, h, caller.client, s.host, c.sharedURI, s.rate)
	resp, err := caller.client.ExecuteTransaction(h.ctx, connect.NewRequest(
		claimedItemRequest(t, caller, "tx-"+uuid.NewString(), offer)))
	if err != nil {
		t.Fatalf("buy on %s: %v", s.host, err)
	}
	item := singleResultItem(t, resp)
	if item.GetRetrievalEndpoint() == "" {
		t.Fatalf("buy on %s delivered nothing: denial %v", s.host, item.GetDenialReason())
	}
	return item
}

// reportVia files a report for item under key through client, addressed to the
// seat at host. It returns the issued report id and the error the seat
// answered with.
func reportVia(
	t *testing.T, c *twoTenantCatalog, client foraconnect.ExchangeServiceClient,
	host, key string, item *forav1.TransactionResultItem,
) (string, error) {
	t.Helper()
	resp, err := client.ReportUsage(c.h.ctx, connect.NewRequest(exchangetest.UsageReport(
		host, key, item.GetTransactionId(), item.GetBillingId(),
		&forav1.Usage{ConsumedQuantity: reportedQuantity})))
	if err != nil {
		return "", err
	}
	return resp.Msg.GetReportId(), nil
}

// mustAcceptOnA files the report under key at seat A as the agent and fails
// the test unless seat A accepts it. It returns the issued report id.
func mustAcceptOnA(t *testing.T, c *twoTenantCatalog, key string, item *forav1.TransactionResultItem) string {
	t.Helper()
	a := c.viewA()
	id, err := reportVia(t, c, clientAt(c.h, a.host), a.host, key, item)
	if err != nil {
		t.Fatalf("report %q at seat A: %v", key, err)
	}
	if id == "" {
		t.Fatalf("report %q at seat A was accepted with no report id", key)
	}
	return id
}

// assertUnknownAtB checks that err, seat B's answer to a report for seat A's
// transaction, is the answer seat B gives for a transaction that does not
// exist: the same Connect code, not_found, and the same message.
func assertUnknownAtB(t *testing.T, c *twoTenantCatalog, what string, err error) {
	t.Helper()
	b := c.viewB()
	unknown := &forav1.TransactionResultItem{TransactionId: "tx-does-not-exist", BillingId: "bill-does-not-exist"}
	_, unknownErr := reportVia(t, c, clientAt(c.h, b.host), b.host, "r-"+uuid.NewString(), unknown)
	if connect.CodeOf(unknownErr) != connect.CodeNotFound {
		t.Fatalf("a report for an unknown transaction at seat B: %v, want not_found", unknownErr)
	}
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("%s at seat B: %v, want not_found", what, err)
	}
	var got, want *connect.Error
	if !errors.As(err, &got) || !errors.As(unknownErr, &want) || got.Message() != want.Message() {
		t.Errorf("%s at seat B answered %v, want the unknown-transaction answer %v", what, err, unknownErr)
	}
}

// TestReportUsage_AtTheOtherTenantIsNotFoundAndTheOwningTenantStillAccepts
// buys on seat A, then reports that transaction at seat B: not_found, the
// answer an unknown transaction gets at seat B. Seat A's obligation is still
// PENDING with no validation outcome. Seat A then accepts the same report,
// under the same report id, which proves the refusal at seat B touched
// nothing.
//
// Legs: ExecuteTransaction on seat A's hostname; ReportUsage on seat B's
// hostname, then on seat A's; the obligation is read through the operator
// evidence route after each report.
func TestReportUsage_AtTheOtherTenantIsNotFoundAndTheOwningTenantStillAccepts(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h, b := c.h, c.viewB()
	item := boughtOn(t, c, c.viewA())
	const key = "r-reported-at-the-other-tenant"

	_, err := reportVia(t, c, clientAt(h, b.host), b.host, key, item)
	assertUnknownAtB(t, c, "a report for seat A's transaction", err)
	assertObligationState(t, h, item.GetTransactionId(), "PENDING", "")

	mustAcceptOnA(t, c, key, item)
	assertObligationState(t, h, item.GetTransactionId(), "RECEIVED", "VALIDATED")
}

// TestReportUsage_AcceptedReportReplayedAtTheOtherTenantIsNotFound files a
// report at seat A, which accepts it, and replays the same UsageReport.id at
// seat B: not_found, not the replay response carrying seat A's report id. A
// replay at seat A afterwards still answers the original report id, and the
// obligation still reads RECEIVED and VALIDATED.
//
// Legs: ExecuteTransaction on seat A's hostname; ReportUsage on seat A's
// hostname, on seat B's, and on seat A's again; the obligation is read through
// the operator evidence route.
func TestReportUsage_AcceptedReportReplayedAtTheOtherTenantIsNotFound(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h, a, b := c.h, c.viewA(), c.viewB()
	item := boughtOn(t, c, a)
	const key = "r-replayed-at-the-other-tenant"
	accepted := mustAcceptOnA(t, c, key, item)

	replayedAtB, err := reportVia(t, c, clientAt(h, b.host), b.host, key, item)
	if replayedAtB != "" {
		t.Fatalf("seat B replayed seat A's report id %q", replayedAtB)
	}
	assertUnknownAtB(t, c, "a replay of seat A's accepted report", err)

	replayedAtA, err := reportVia(t, c, clientAt(h, a.host), a.host, key, item)
	if err != nil || replayedAtA != accepted {
		t.Fatalf("replay at seat A: report id %q, err %v; want the original %q", replayedAtA, err, accepted)
	}
	assertObligationState(t, h, item.GetTransactionId(), "RECEIVED", "VALIDATED")
}

// TestReportUsage_BrokerSignedAtTheOtherTenantIsNotFound sends a report that
// the Broker signs, in the production relay shape (one Broker signature), to
// seat B for a transaction bought on seat A, with seat B accepting Broker
// relays. The answer is not_found by tenant scoping alone, so seat B's relay
// flag opens nothing of seat A's. Seat A's obligation is untouched, and seat A
// then accepts the agent's own report for it.
//
// This is a negative case only. A Broker files no report for an agent at the
// pinned protocol, so this test never depends on how a seat answers a
// Broker-signed report for its own transaction.
//
// Legs: ExecuteTransaction on seat A's hostname; ReportUsage, signed by the
// Broker, on seat B's hostname; ReportUsage, signed by the agent, on seat A's
// hostname; the obligation is read through the operator evidence route.
func TestReportUsage_BrokerSignedAtTheOtherTenantIsNotFound(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h, b := c.h, c.viewB()
	h.enableBrokerRelay(t, c.tenantB)
	item := boughtOn(t, c, c.viewA())
	// The Broker's agents row is seeded, as the other Broker-signed report
	// tests seed theirs: a report resolves its caller from that row, and the
	// harness directory fake cannot sign the Broker up on its first request.
	// Without the row the report is refused before it reaches the obligation.
	_, brokerPriv := h.registerBrokerAs(t, harnessBrokerHost, sqlc.ForaRequesterTypeBROKER)

	_, err := reportVia(t, c, brokerOnlyClientAt(h, b.host, brokerPriv), b.host, "r-broker-at-b", item)
	assertUnknownAtB(t, c, "a Broker-signed report for seat A's transaction", err)
	assertObligationState(t, h, item.GetTransactionId(), "PENDING", "")

	mustAcceptOnA(t, c, "r-agent-at-a", item)
	assertObligationState(t, h, item.GetTransactionId(), "RECEIVED", "VALIDATED")
}
