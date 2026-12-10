package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// Gather reads all three legs. Only the Exchange leg can fail the whole run:
// without the evidence row there is no transaction to render. The other two
// record why they came back empty and let the render proceed, because a chain
// missing its delivery witness still shows everything the Exchange and the
// agent signed.
func Gather(ctx context.Context, cfg Config, broker brokerLeg, edge edgeLeg) (evidencechain.Sources, error) {
	resp, err := fetchEvidence(ctx, cfg)
	if err != nil {
		return evidencechain.Sources{}, err
	}
	// Validate ran inside fetchEvidence, so Evidence and TransactionState are
	// non-nil here. Obligation may be nil, and reaching that is ordinary: a term
	// whose pricing meters nothing is a one-time perpetual sale, and the
	// Exchange mints no reporting obligation for it. The renderer states the
	// absence rather than assuming a duty, which is what keeps such a
	// transaction from rendering as an obligation in state "".
	s := evidencechain.Sources{
		Evidence:    resp.Evidence,
		Transaction: resp.TransactionState,
		Obligation:  resp.ObligationState,
	}
	sel, absence, err := fetchSelection(ctx, broker, s.Evidence, s.Transaction)
	if err != nil {
		absence = broker.readFailure(err)
	}
	s.Selection, s.SelectionAbsence = sel, absence
	s.Delivery, s.DeliveryAbsence = edge.fetch(ctx, s)
	return s, nil
}

// selectionReader is the one repository call the routing leg makes.
type selectionReader interface {
	LatestOfferingOffer(
		ctx context.Context, agentID, offerID string, notAfter time.Time, window time.Duration,
	) (*repo.SelectionLogEntry, error)
}

// brokerLeg is the Broker routing leg as both modes read it: a repository over
// the one pool the process opened, or the sentence saying why there is none.
// It never holds the DSN, so nothing downstream can open a second pool or
// print the connection string.
type brokerLeg struct {
	repo    selectionReader
	absence string
	window  time.Duration
	// log is set on the public page. A failed query is then logged and the
	// page shows a fixed sentence, because a pgx error can name the database
	// host and user. The CLI leaves it nil and shows the operator the error.
	log *slog.Logger
}

// noBrokerDSN is the routing leg's absence when no DSN was given.
const noBrokerDSN = "not read: no Broker database URL configured, so the routing leg was skipped"

// brokerReadFailed is what the public page shows for any Broker read error.
const brokerReadFailed = "not read: the Broker's routing record could not be read"

// openBrokerLeg opens the Broker pool once for the whole process. The caller
// closes the returned pool, which is nil when there is none. log is nil on the
// CLI and set on the public page.
func openBrokerLeg(
	ctx context.Context, cfg Config, log *slog.Logger,
) (brokerLeg, *pgxpool.Pool) {
	leg := brokerLeg{window: cfg.BrokerWindow, log: log, absence: noBrokerDSN}
	if cfg.BrokerDBURL == "" {
		return leg, nil
	}
	pool, err := db.Open(ctx, db.Config{DSN: cfg.BrokerDBURL}, slog.New(slog.DiscardHandler))
	if err != nil {
		leg.absence = leg.readFailure(err)
		return leg, nil
	}
	leg.repo = repo.NewSelectionLogRepo(pool)
	leg.absence = ""
	return leg, pool
}

// readFailure is the absence sentence for a Broker connection or query that
// failed.
func (l brokerLeg) readFailure(err error) string {
	if l.log == nil {
		return "not read: " + err.Error()
	}
	l.log.Error("broker routing leg not read", "err", err)
	return brokerReadFailed
}

// fetchEvidence reads the append-once row over the Exchange's admin plane.
//
// The request, the status check, the decode and Validate all live in
// internal/evidenceclient, outside both service trees, so the same code the
// operator runs here is the code an integration test drives against the real
// admin handler. This wrapper exists only to unpack Config.
func fetchEvidence(ctx context.Context, cfg Config) (*evidenceview.Response, error) {
	return evidenceclient.Fetch(ctx, cfg.AdminURL, cfg.TransactionID, cfg.Timeout)
}

// fetchSelection reads the Broker's own record of having offered this offer.
//
// It reads through the production repository interface, over the pool the
// process opened once, because the Broker has no operator read surface for its selection
// audit yet — no RPC serves selection_log, so there is no service to call. When
// one exists this leg becomes a client call and the database connection, the
// tunnel it needs, and this comment all go away. Going through the repository
// rather than issuing SQL here is what keeps the query, the tenant of its
// index, and the JSONB decoding in the one place that owns them.
//
// It keys on the agent the Exchange attributed the transaction to, never on a
// requester field: Requester.id is a free label, and Requester.domain is not
// checked against the caller on a direct execute, so an agent that resolved
// through the Broker and then executed directly may carry any domain.
func fetchSelection(
	ctx context.Context, broker brokerLeg, e *evidenceview.Evidence, tx *evidenceview.TransactionState,
) (*evidencechain.Selection, string, error) {
	if broker.repo == nil {
		return nil, broker.absence, nil
	}
	agent := tx.AgentID
	if agent == "" {
		return nil, evidencechain.NoTransactionAgent, nil
	}
	// The evidence row's own write time bounds the search: the Broker offered
	// the offer before the Exchange executed against it, never after.
	entry, err := broker.repo.LatestOfferingOffer(ctx, agent, e.OfferID, e.CreatedAt, broker.window)
	if err != nil {
		return nil, "", err
	}
	if entry == nil {
		// The sentence names the offer and the agent without their values:
		// rows 1 and 3 print both, and the public page shows them reduced.
		return nil, fmt.Sprintf(
			"no selection recorded: the Broker logged no decision offering this offer to this agent "+
				"in the %s before this transaction", broker.window), nil
	}
	return selectionFromRepo(entry), "", nil
}

// selectionFromRepo converts the Broker's selection log entry into the chain's
// own Selection. The repository hands back typed candidates on the read path;
// any other value means the stored shape changed under us, and no candidate ids
// is the honest answer: the chain then counts 0 candidates and finds no offer.
func selectionFromRepo(e *repo.SelectionLogEntry) *evidencechain.Selection {
	var ids []string
	if candidates, ok := e.CandidateOffers.([]repo.CandidateInfo); ok {
		ids = make([]string, 0, len(candidates))
		for _, c := range candidates {
			ids = append(ids, c.OfferID)
		}
	}
	return &evidencechain.Selection{
		LogID:             e.LogID,
		RequestID:         e.RequestID,
		AgentID:           e.AgentID,
		Query:             e.Query,
		CandidateOfferIDs: ids,
		CreatedAt:         e.CreatedAt,
	}
}

// edgeLeg is the edge delivery leg as both modes read it: the log groups and
// regions to sweep and the reader that sweeps them.
type edgeLeg struct {
	aws     AWSRunner
	groups  []string
	regions []string
	skew    time.Duration
	// log is set on the public page. A failed read is then logged and the page
	// shows a fixed sentence, because an AWS error can name the account and the
	// role. The CLI leaves it nil and shows the operator the error.
	log *slog.Logger
	// found is set on the public page. A delivery record never changes once
	// the edge wrote it, so a found one is kept and a reload of the page costs
	// no CloudWatch read. Only found records are kept: a record that has not
	// arrived yet may still arrive, because CloudWatch ingestion lags.
	// ponytail: unbounded, but only an id the Exchange knows reaches the sweep,
	// so it holds at most one entry per real delivery; add eviction if the demo
	// ever holds more transactions than fit in memory.
	found *sync.Map
}

// edgeReadFailed is what the public page shows for any edge read error.
const edgeReadFailed = "not read: the edge's record of the download could not be read"

func newEdgeLeg(cfg Config, log *slog.Logger) edgeLeg {
	leg := edgeLeg{aws: cfg.AWS, groups: cfg.EdgeLogGroups, regions: cfg.EdgeRegions, skew: cfg.EdgeSkew, log: log}
	if log != nil {
		leg.found = &sync.Map{}
	}
	return leg
}

// fetch sweeps the edge logs for the record carrying this transaction's URL
// digest.
func (l edgeLeg) fetch(ctx context.Context, s evidencechain.Sources) (*evidencechain.DeliveryRecord, string) {
	if len(l.groups) == 0 {
		return nil, "not read: no edge log group configured, so the delivery leg was skipped"
	}
	digest := hex.EncodeToString(s.Transaction.SignedURLHash)
	if digest == "" {
		return nil, "not applicable: no signed URL was issued for this transaction, so there is no digest to search for"
	}
	if l.found != nil {
		if record, ok := l.found.Load(digest); ok {
			return record.(*evidencechain.DeliveryRecord), ""
		}
	}
	// The evidence row cannot predate the delivery, and CloudWatch wants a
	// lower bound; a small margin before the row absorbs clock skew between the
	// Exchange and the edge.
	since := s.Evidence.CreatedAt.Add(-l.skew)
	// The edge refuses an expired URL, so no delivery record is later than the
	// expiry. Without this bound CloudWatch scans every event written since the
	// purchase, which takes minutes for a purchase a few days old. The same
	// margin absorbs clock skew on this side.
	var until time.Time
	if exp := s.Transaction.SignedURLExpiry; exp != nil {
		until = exp.Add(l.skew)
	}
	record, err := FindDelivery(ctx, l.aws, l.groups, l.regions, digest, since, until)
	if err != nil {
		if l.log == nil {
			return nil, "not read: " + err.Error()
		}
		l.log.Error("edge delivery leg not read", "err", err)
		return nil, edgeReadFailed
	}
	if record == nil {
		return nil, fmt.Sprintf(
			"no delivery recorded: no edge record carries this transaction's URL digest in %d regions since %s "+
				"(CloudWatch ingestion lags, and a point of presence outside the swept list would not be found)",
			len(l.regions), since.UTC().Format(time.RFC3339))
	}
	if l.found != nil {
		l.found.Store(digest, record)
	}
	return record, ""
}
