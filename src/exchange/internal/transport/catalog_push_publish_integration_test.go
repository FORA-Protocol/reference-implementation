//go:build integration

package transport_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// These tests pin what a catalog push publishes, as an agent sees it: each
// pushes through the PushResources RPC and reads back through DiscoverResources.
// A catalog push applies its own committed rows to the in-memory snapshot
// (ADR-031); the database no longer repairs a snapshot that missed one, so each
// guarantee below is one that nothing else restores. The faults are injected in
// the transaction runner a catalog push commits in.

const publishTestCaller = "publish-caller.example"

// pricedPage is a page of the harness publisher whose one term is priced at
// rate, so two versions of the page differ in the price an agent is offered.
func pricedPage(h *pushHarness, path, rate string) *forav1.ResourceEntry {
	return &forav1.ResourceEntry{
		ContentId: proto.String("res" + path),
		Domain:    h.publisherDom,
		Path:      path,
		Terms: []*forav1.LicenseTerm{{
			Semantics: forav1.TermSemantics_TERM_SEMANTICS_ENUMERATED,
			Pricing: &forav1.Pricing{
				Model:             forav1.PricingModel_PRICING_MODEL_PER_UNIT,
				Rate:              rate,
				Currency:          "USD",
				Unit:              proto.String("accesses"),
				EstimatedQuantity: proto.Int32(1),
			},
		}},
	}
}

// servedRate is the price DiscoverResources offers path at, or "" when it
// offers nothing for it.
func servedRate(t *testing.T, h *pushHarness, path string) string {
	t.Helper()
	offers := discoverOffers(t, h, "https://"+h.publisherDom+path)
	switch len(offers) {
	case 0:
		return ""
	case 1:
		return offers[0].GetPricing().GetRate()
	default:
		t.Fatalf("discovery offers %s %d times, want at most once", path, len(offers))
		return ""
	}
}

// goPush sends entries through the PushResources RPC on its own goroutine and
// returns the channel its error arrives on.
func goPush(
	ctx context.Context, h *pushHarness, client foraconnect.CatalogServiceClient, entries ...*forav1.ResourceEntry,
) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := client.PushResources(ctx, connect.NewRequest(newPushRequest(h.tenantID, publishTestCaller, entries)))
		done <- err
	}()
	return done
}

// holdAfterCommit commits through the real runner. Armed, it holds the next
// push after its commit, before the service publishes it, until released.
type holdAfterCommit struct {
	inner   sharedb.TxRunner
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
}

func (r *holdAfterCommit) wrap(inner sharedb.TxRunner) sharedb.TxRunner {
	r.inner = inner
	return r
}

func (r *holdAfterCommit) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	if !r.armed.CompareAndSwap(true, false) {
		return r.inner.WithTx(ctx, fn)
	}
	if err := r.inner.WithTx(ctx, fn); err != nil {
		return err
	}
	close(r.held)
	<-r.release
	return nil
}

// serializationWindow is how long the test below gives a second push to finish
// while the first is committed and not yet published. Without the writer lock
// it finishes within milliseconds; with it, it cannot finish, so a passing run
// always waits the whole window.
const serializationWindow = 2 * time.Second

// TestPushResources_PublishesPushesInCommitOrder: a push that commits while an
// earlier push of the same page is committed and not yet published waits for
// that publish, so the page is served as the later commit stored it and never
// as the earlier one.
func TestPushResources_PublishesPushesInCommitOrder(t *testing.T) {
	runner := &holdAfterCommit{held: make(chan struct{}), release: make(chan struct{})}
	h := newPushHarnessWith(t, pushHarnessOptions{catalogTxRunnerWrap: runner.wrap})
	client := setupTermContributor(t, h, publishTestCaller)
	const path = "/ordered"
	earlier, later := money(t, 0.01), money(t, 0.02)

	runner.armed.Store(true)
	first := goPush(h.ctx, h, client, pricedPage(h, path, earlier))
	<-runner.held
	second := goPush(h.ctx, h, client, pricedPage(h, path, later))
	var secondErr error
	secondDone := false
	select {
	case secondErr = <-second:
		secondDone = true
		t.Error("a push finished while an earlier committed push was not yet published")
	case <-time.After(serializationWindow):
	}
	close(runner.release)
	if err := <-first; err != nil {
		t.Fatalf("first push: %v", err)
	}
	if !secondDone {
		secondErr = <-second
	}
	if secondErr != nil {
		t.Fatalf("second push: %v", secondErr)
	}

	if got := servedRate(t, h, path); got != later {
		t.Fatalf("%s is offered at %q, want %q, the price the later commit stored", path, got, later)
	}
}

var errInjectedRollback = errors.New("injected failure after the push wrote its rows")

// rollbackAfterWrite runs the push's writes in a real transaction, records how
// many of uris the transaction then holds, and fails it, so it rolls back after
// it wrote.
type rollbackAfterWrite struct {
	inner   sharedb.TxRunner
	uris    []string
	written atomic.Int64
}

func (r *rollbackAfterWrite) wrap(inner sharedb.TxRunner) sharedb.TxRunner {
	r.inner = inner
	return r
}

func (r *rollbackAfterWrite) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return r.inner.WithTx(ctx, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		// No public RPC reads a transaction before it commits, so the rows the
		// push wrote are read through the catalog repository, inside it.
		owners, err := repo.NewCatalogRepo(sqlc.New(tx)).OwnersOf(ctx, r.uris, nil)
		if err != nil {
			return err
		}
		r.written.Store(int64(len(owners)))
		return errInjectedRollback
	})
}

// TestPushResources_RolledBackPushPublishesNothing: a push whose transaction
// fails after it wrote its rows is refused, and the Exchange serves none of its
// pages.
func TestPushResources_RolledBackPushPublishesNothing(t *testing.T) {
	runner := &rollbackAfterWrite{}
	h := newPushHarnessWith(t, pushHarnessOptions{catalogTxRunnerWrap: runner.wrap})
	client := setupTermContributor(t, h, publishTestCaller)
	paths := []string{"/rolled-back/a", "/rolled-back/b"}
	for _, path := range paths {
		runner.uris = append(runner.uris, "https://"+h.publisherDom+path)
	}

	err := <-goPush(h.ctx, h, client, pricedPage(h, paths[0], money(t, 0.01)), pricedPage(h, paths[1], money(t, 0.02)))
	if err == nil {
		t.Fatal("push succeeded, want the injected failure")
	}
	if got := runner.written.Load(); got != int64(len(paths)) {
		t.Fatalf("the transaction held %d of the pushed rows when it failed, want %d", got, len(paths))
	}
	for _, path := range paths {
		if got := servedRate(t, h, path); got != "" {
			t.Errorf("%s is offered at %q after its push rolled back, want no offer", path, got)
		}
	}
}

// requestDoneKey carries the Done channel of an HTTP request's own context. The
// catalog service commits detached from that context, and a detached context
// keeps its values but not its cancellation.
type requestDoneKey struct{}

// pushObserver exposes each request's own Done channel to the handlers below it
// and reports when the server has finished handling a PushResources request.
type pushObserver struct{ handled chan struct{} }

func (o *pushObserver) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), requestDoneKey{}, r.Context().Done())
		next.ServeHTTP(w, r.WithContext(ctx))
		if r.URL.Path == foraconnect.CatalogServicePushResourcesProcedure {
			o.handled <- struct{}{}
		}
	})
}

// cancelAfterCommit commits through the real runner, then cancels the caller's
// request and returns only once the server has seen the cancellation, so the
// service publishes for a caller that has gone away.
type cancelAfterCommit struct {
	inner  sharedb.TxRunner
	cancel context.CancelFunc
}

func (r *cancelAfterCommit) wrap(inner sharedb.TxRunner) sharedb.TxRunner {
	r.inner = inner
	return r
}

func (r *cancelAfterCommit) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	if err := r.inner.WithTx(ctx, fn); err != nil {
		return err
	}
	requestDone, ok := ctx.Value(requestDoneKey{}).(<-chan struct{})
	if !ok {
		return errors.New("the push context carries no request Done channel")
	}
	r.cancel()
	<-requestDone
	return nil
}

// TestPushResources_PublishesACommitWhoseCallerWentAway: a caller that cancels
// its push after the push committed gets no answer, and the Exchange serves the
// page as committed all the same.
func TestPushResources_PublishesACommitWhoseCallerWentAway(t *testing.T) {
	runner := &cancelAfterCommit{}
	observer := &pushObserver{handled: make(chan struct{}, 1)}
	h := newPushHarnessWith(t, pushHarnessOptions{catalogTxRunnerWrap: runner.wrap, wrapMux: observer.wrap})
	client := setupTermContributor(t, h, publishTestCaller)
	const path = "/caller-went-away"
	rate := money(t, 0.03)

	pushCtx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	runner.cancel = cancel
	if err := <-goPush(pushCtx, h, client, pricedPage(h, path, rate)); connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("push = %v, want the caller's own cancellation", err)
	}
	select {
	case <-observer.handled:
	case <-time.After(30 * time.Second):
		t.Fatal("the server did not finish the cancelled push")
	}

	if got := servedRate(t, h, path); got != rate {
		t.Fatalf("%s is offered at %q, want %q, the price its push committed", path, got, rate)
	}
}
