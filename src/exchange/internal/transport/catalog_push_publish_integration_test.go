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
	inner sharedb.TxRunner
	// tenantID is the seat the push is stored under; the read below is scoped
	// to it, as every catalog read of one seat is.
	tenantID string
	uris     []string
	written  atomic.Int64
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
		owners, err := repo.NewCatalogRepo(sqlc.New(tx)).OwnersOf(ctx, r.tenantID, r.uris, nil)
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
	runner.tenantID = h.tenantID
	paths := []string{"/rolled-back/a", "/rolled-back/b"}
	for _, path := range paths {
		runner.uris = append(runner.uris, "https://"+h.publisherDom+path)
	}

	err := <-goPush(h.ctx, h, client, pricedPage(h, paths[0], money(t, 0.01)), pricedPage(h, paths[1], money(t, 0.02)))
	if got := connect.CodeOf(err); err == nil || got != connect.CodeInternal {
		t.Fatalf("push answered %v (code %v), want the injected failure as %v", err, got, connect.CodeInternal)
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
// and to the test, and reports when the server has finished handling a
// PushResources request.
type pushObserver struct {
	started chan (<-chan struct{})
	handled chan struct{}
}

func newPushObserver(pushes int) *pushObserver {
	return &pushObserver{started: make(chan (<-chan struct{}), pushes), handled: make(chan struct{}, pushes)}
}

func (o *pushObserver) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		push := r.URL.Path == foraconnect.CatalogServicePushResourcesProcedure
		if push {
			o.started <- r.Context().Done()
		}
		ctx := context.WithValue(r.Context(), requestDoneKey{}, r.Context().Done())
		next.ServeHTTP(w, r.WithContext(ctx))
		if push {
			o.handled <- struct{}{}
		}
	})
}

// awaitHandled waits until the server has finished handling n more pushes.
func (o *pushObserver) awaitHandled(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-o.handled:
		case <-time.After(30 * time.Second):
			t.Fatal("the server did not finish a push")
		}
	}
}

// cancelCaller runs the push's writes in a real transaction and cancels the
// caller's request, before or after the COMMIT. It goes on only once the server
// has seen the cancellation, so the service commits or publishes for a caller
// that has gone away.
type cancelCaller struct {
	inner        sharedb.TxRunner
	cancel       context.CancelFunc
	beforeCommit bool
}

func (r *cancelCaller) wrap(inner sharedb.TxRunner) sharedb.TxRunner {
	r.inner = inner
	return r
}

func (r *cancelCaller) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	if !r.beforeCommit {
		if err := r.inner.WithTx(ctx, fn); err != nil {
			return err
		}
		return r.cancelAndWait(ctx)
	}
	return r.inner.WithTx(ctx, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return r.cancelAndWait(ctx)
	})
}

func (r *cancelCaller) cancelAndWait(ctx context.Context) error {
	requestDone, ok := ctx.Value(requestDoneKey{}).(<-chan struct{})
	if !ok {
		return errors.New("the push context carries no request Done channel")
	}
	r.cancel()
	<-requestDone
	return nil
}

// assertCancelledPushServed pushes path at rate through runner, which cancels
// the caller's request on the way, and asserts the caller gets no answer while
// the Exchange serves the page at the price the push committed.
func assertCancelledPushServed(t *testing.T, runner *cancelCaller, path string) {
	t.Helper()
	observer := newPushObserver(1)
	h := newPushHarnessWith(t, pushHarnessOptions{catalogTxRunnerWrap: runner.wrap, wrapMux: observer.wrap})
	client := setupTermContributor(t, h, publishTestCaller)
	rate := money(t, 0.03)

	pushCtx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	runner.cancel = cancel
	if err := <-goPush(pushCtx, h, client, pricedPage(h, path, rate)); connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("push = %v, want the caller's own cancellation", err)
	}
	observer.awaitHandled(t, 1)

	if got := servedRate(t, h, path); got != rate {
		t.Fatalf("%s is offered at %q, want %q, the price its push committed", path, got, rate)
	}
}

// TestPushResources_CommitsAPushWhoseCallerLeftDuringItsTransaction: a caller
// that cancels its push after the push wrote its rows and before it committed
// them gets no answer, and the Exchange commits and serves the page all the
// same: the caller's cancellation does not reach a started transaction.
func TestPushResources_CommitsAPushWhoseCallerLeftDuringItsTransaction(t *testing.T) {
	assertCancelledPushServed(t, &cancelCaller{beforeCommit: true}, "/caller-left-before-commit")
}

// TestPushResources_PublishesACommitWhoseCallerWentAway: a caller that cancels
// its push after the push committed gets no answer, and the Exchange serves the
// page as committed all the same.
func TestPushResources_PublishesACommitWhoseCallerWentAway(t *testing.T) {
	assertCancelledPushServed(t, &cancelCaller{}, "/caller-went-away")
}

// countingRunner counts the transactions a catalog push asks for.
type countingRunner struct {
	inner sharedb.TxRunner
	calls atomic.Int64
}

func (r *countingRunner) wrap(inner sharedb.TxRunner) sharedb.TxRunner {
	r.inner = inner
	return r
}

func (r *countingRunner) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	r.calls.Add(1)
	return r.inner.WithTx(ctx, fn)
}

// TestPushResources_StartsNoTransactionForACallerGoneBeforeTheLock: a push whose
// caller cancels while the push waits for the writer lock asks for no
// transaction once it holds the lock, so nothing of it is stored or served.
func TestPushResources_StartsNoTransactionForACallerGoneBeforeTheLock(t *testing.T) {
	counter := &countingRunner{}
	holder := &holdAfterCommit{held: make(chan struct{}), release: make(chan struct{})}
	observer := newPushObserver(2)
	h := newPushHarnessWith(t, pushHarnessOptions{
		catalogTxRunnerWrap: func(inner sharedb.TxRunner) sharedb.TxRunner { return holder.wrap(counter.wrap(inner)) },
		wrapMux:             observer.wrap,
	})
	client := setupTermContributor(t, h, publishTestCaller)
	const path = "/gone-before-the-lock"
	held, abandoned := money(t, 0.01), money(t, 0.02)

	holder.armed.Store(true)
	first := goPush(h.ctx, h, client, pricedPage(h, path, held))
	<-observer.started
	<-holder.held
	pushCtx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	second := goPush(pushCtx, h, client, pricedPage(h, path, abandoned))
	secondDone := <-observer.started
	// Nothing public shows a push waiting for the lock; the window that the
	// commit-order test shows a waiting push cannot finish in lets it get there.
	time.Sleep(serializationWindow)
	cancel()
	if err := <-second; connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("second push = %v, want the caller's own cancellation", err)
	}
	<-secondDone
	close(holder.release)
	if err := <-first; err != nil {
		t.Fatalf("first push: %v", err)
	}
	observer.awaitHandled(t, 2)

	if got := counter.calls.Load(); got != 1 {
		t.Fatalf("the pushes asked for %d transactions, want 1, the held push's own", got)
	}
	if got := servedRate(t, h, path); got != held {
		t.Fatalf("%s is offered at %q, want %q, the price of the only push that committed", path, got, held)
	}
}
