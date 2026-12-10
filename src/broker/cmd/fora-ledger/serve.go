package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
)

// The public page is a deliberate exception to scoping every read by tenant
// and id: it answers on the transaction id alone, to anyone, and so it shows
// only the reduced chain. A deployment gets it only when it runs this mode.

// maxInFlight bounds the renders running at once. Each one holds an admin
// request and a Broker query, and the page has no login and no rate limit.
const maxInFlight = 4

// The page's own sentences. None of them names the admin URL, the DSN or an
// address: those are the operator's, and a visitor gains nothing from them.
const (
	// deliveryNotice and pageDeliveryAbsence are shown only when the page has
	// no edge log group. pageDeliveryAbsence replaces the CLI's sentence about a
	// log group that was not configured, which is an operator's concern.
	deliveryNotice = "The delivery leg is not read on this page: the edge's record of the download " +
		"is not shown, and the delivery check is marked Unchecked."
	pageDeliveryAbsence = "not read on this page: the edge's record of the download is not shown"
	errNotUUID          = "The transaction id must be a UUID."
	errBusy             = "The page is busy. Try again in a moment."
	errUnreachable      = "The Exchange could not be reached."
)

// server answers the public evidence page. It holds the Broker leg built from
// the one pool the process opened, never the DSN, and the edge leg with its
// cache of found delivery records.
type server struct {
	adminURL string
	timeout  time.Duration
	broker   brokerLeg
	edge     edgeLeg
	slots    chan struct{}
	log      *slog.Logger
	now      func() time.Time
}

// serve runs the page until the process is stopped. runhttp.Serve exits the
// process on a listener failure.
func serve(cfg Config) {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	broker, pool := openBrokerLeg(ctx, cfg, logger)
	cancel()
	if pool != nil {
		defer pool.Close()
	}
	runhttp.Serve("fora-ledger", cfg.Listen, newServer(cfg, broker, logger).routes(), logger)
}

func newServer(cfg Config, broker brokerLeg, logger *slog.Logger) *server {
	return &server{
		adminURL: cfg.AdminURL, timeout: cfg.Timeout, broker: broker, edge: newEdgeLeg(cfg, logger),
		slots: make(chan struct{}, maxInFlight), log: logger, now: clock.System{}.Now,
	}
}

// routes answers GET / and GET /healthz. ServeMux answers 405 to another
// method on either path and 404 to every other path.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /{$}", s.page)
	return mux
}

func (s *server) page(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if !query.Has("tx") {
		s.reply(w, http.StatusOK, evidencechain.Ledger{}, evidencechain.Page{Form: true})
		return
	}
	raw := strings.TrimSpace(query.Get("tx"))
	id, err := uuid.Parse(raw)
	if err != nil {
		s.fail(w, http.StatusBadRequest, raw, errNotUUID)
		return
	}
	// The canonical form is the only visitor value that reaches the admin
	// request, and a UUID cannot change its host or path.
	tx := id.String()

	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		s.fail(w, http.StatusServiceUnavailable, tx, errBusy)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	cfg := Config{AdminURL: s.adminURL, TransactionID: tx, Timeout: s.timeout}
	sources, err := Gather(ctx, cfg, s.broker, s.edge)
	if err != nil {
		status, text := s.exchangeFailure(tx, err)
		s.fail(w, status, tx, text)
		return
	}
	if sources.Delivery != nil {
		// The serving region tells roughly where the buyer was, so the public
		// page leaves it out; the operator's render keeps it. A copy, because
		// the edge leg keeps the found record for later visits.
		d := *sources.Delivery
		d.Region = ""
		sources.Delivery = &d
	}
	page := evidencechain.Page{Form: true}
	if len(s.edge.groups) == 0 {
		sources.DeliveryAbsence = pageDeliveryAbsence
		page.Notice = deliveryNotice
	}
	l := evidencechain.BuildLedger(sources)
	s.reply(w, http.StatusOK, l, page)
	s.log.Info("evidence page", "tx", tx, "status", http.StatusOK)
}

// exchangeFailure maps a failed admin read to the page's answer. A 404 gets a
// plain sentence; any other answer of the Exchange is shown with its own status
// and reason; anything else (a refused dial, a
// timeout, a body that did not decode) is logged, because its message names the
// admin URL.
func (s *server) exchangeFailure(tx string, err error) (int, string) {
	se, ok := evidenceclient.AsStatusError(err)
	if !ok {
		s.log.Error("evidence read failed", "tx", tx, "err", err)
		return http.StatusBadGateway, errUnreachable
	}
	if se.Status == http.StatusNotFound {
		return http.StatusNotFound, "The Exchange has no evidence for that transaction id."
	}
	return http.StatusBadGateway, "The Exchange answered " + se.Error() + "."
}

// fail renders an error page, with the form prefilled so the visitor can
// correct the id.
func (s *server) fail(w http.ResponseWriter, status int, tx, text string) {
	s.reply(w, status, evidencechain.Ledger{TransactionID: tx}, evidencechain.Page{Form: true, Error: text})
	s.log.Info("evidence page", "tx", tx, "status", status)
}

// reply renders to a buffer first, so a template failure answers 500 instead
// of a half-written page with a 200 status.
func (s *server) reply(w http.ResponseWriter, status int, l evidencechain.Ledger, p evidencechain.Page) {
	var buf bytes.Buffer
	if err := evidencechain.RenderPage(&buf, l, s.now(), p); err != nil {
		s.log.Error("evidence page render failed", "err", err)
		http.Error(w, "the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
