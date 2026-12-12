package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
)

// catalogPushMsg is the one log line every PushResources call writes when it
// ends, whatever the outcome, so a push a proxy cut off is visible at INFO.
const catalogPushMsg = "exchange.catalog_push"

// PushResult is how one PushResources call ended, as the metrics count it.
type PushResult string

const (
	// PushResultAccepted means the push was committed and published, and its
	// caller was still waiting for the answer.
	PushResultAccepted PushResult = "accepted"
	// PushResultRejected means the push was refused for a reason the caller
	// owns (an invalid request or entry, an unauthorized contributor, a seat
	// that takes no new business). Nothing was stored.
	PushResultRejected PushResult = "rejected"
	// PushResultError means the push failed on the Exchange's side, such as a
	// database fault.
	PushResultError PushResult = "error"
	// PushResultCanceled means the caller went away before the push answered,
	// typically a proxy or client timeout. The push may still have been stored:
	// once its transaction starts it is not interrupted (ADR-031 D3).
	PushResultCanceled PushResult = "canceled"
)

// PushResults lists every PushResult, for collectors that pre-create a series
// per value.
var PushResults = []PushResult{PushResultAccepted, PushResultRejected, PushResultError, PushResultCanceled}

// PushPhase names one part of the time a PushResources call takes.
type PushPhase string

const (
	// PushPhaseValidate is the per-entry gate chain and the URI-ownership
	// check: everything before the push queues for the commit lock.
	PushPhaseValidate PushPhase = "validate"
	// PushPhaseWait is the time a push waits for the commit lock that
	// serializes commits and snapshot updates (ADR-031 D3).
	PushPhaseWait PushPhase = "wait"
	// PushPhasePersist is the upsert transaction.
	PushPhasePersist PushPhase = "persist"
	// PushPhaseRebuild is applying the committed rows to the in-memory
	// snapshot. Since ADR-031 this costs the size of the push.
	PushPhaseRebuild PushPhase = "rebuild"
	// PushPhaseTotal is the whole call.
	PushPhaseTotal PushPhase = "total"
)

// PushPhases lists every PushPhase, for collectors that pre-create a series
// per value.
var PushPhases = []PushPhase{PushPhaseValidate, PushPhaseWait, PushPhasePersist, PushPhaseRebuild, PushPhaseTotal}

// SnapshotTrigger names what built a new catalog snapshot.
type SnapshotTrigger string

const (
	// SnapshotTriggerBootstrap is the full load at start-up.
	SnapshotTriggerBootstrap SnapshotTrigger = "bootstrap"
	// SnapshotTriggerPush is an accepted push applying its own rows.
	SnapshotTriggerPush SnapshotTrigger = "push"
)

// SnapshotTriggers lists every SnapshotTrigger, for collectors that
// pre-create a series per value.
var SnapshotTriggers = []SnapshotTrigger{SnapshotTriggerBootstrap, SnapshotTriggerPush}

// CatalogMetrics is the port the CatalogService reports catalog pushes and
// snapshot updates to. It carries no tenant, caller or URI, so an
// implementation's label set stays fixed. The production implementation is
// Prometheus (src/exchange/internal/metrics); without one, nothing is
// reported.
type CatalogMetrics interface {
	// PushStarted marks a push in flight until the PushFinished that follows.
	PushStarted()
	// PushFinished ends a push: its result, the entries it stored and the
	// entries it was refused for.
	PushFinished(result PushResult, acceptedEntries, rejectedEntries int)
	// ObservePushPhase records the time one phase of a push took.
	ObservePushPhase(phase PushPhase, d time.Duration)
	// ObserveSnapshot records a new snapshot: what built it, how long that
	// took and how many rows it holds.
	ObserveSnapshot(trigger SnapshotTrigger, d time.Duration, rows int)
}

// noCatalogMetrics is the CatalogMetrics a service reports to until
// SetMetrics wires a real one.
type noCatalogMetrics struct{}

func (noCatalogMetrics) PushStarted()                                        {}
func (noCatalogMetrics) PushFinished(PushResult, int, int)                   {}
func (noCatalogMetrics) ObservePushPhase(PushPhase, time.Duration)           {}
func (noCatalogMetrics) ObserveSnapshot(SnapshotTrigger, time.Duration, int) {}

// phaseTiming is one measured phase of a push.
type phaseTiming struct {
	phase PushPhase
	d     time.Duration
}

// pushTrace collects what one PushResources call did, so the call reports it
// once when it ends: the phases it reached, its entry counts and, when it
// published, the snapshot it built.
type pushTrace struct {
	clk      clock.Clock
	start    time.Time
	mark     time.Time
	phases   []phaseTiming
	entries  int
	accepted int
	rejected int
	// rebuilt is set once the push published a snapshot; rows is its size.
	rebuilt bool
	rows    int
}

func newPushTrace(clk clock.Clock, entries int) *pushTrace {
	now := clk.Now()
	return &pushTrace{clk: clk, start: now, mark: now, entries: entries}
}

// lap ends phase at the current instant, measured from the end of the
// previous phase (or the start of the push).
func (t *pushTrace) lap(phase PushPhase) {
	now := t.clk.Now()
	t.phases = append(t.phases, phaseTiming{phase: phase, d: now.Sub(t.mark)})
	t.mark = now
}

// pushResultOf classifies how a push ended. A caller that went away is
// canceled whatever else happened, because it saw no answer: the proxy timeout
// the issue is about. Otherwise an error the caller owns is a rejection, and
// any other error (internal, unavailable, or not an exchange.Error at all) is
// the Exchange's.
func pushResultOf(ctx context.Context, err error) PushResult {
	if ctx.Err() != nil {
		return PushResultCanceled
	}
	if err == nil {
		return PushResultAccepted
	}
	var e *exchange.Error
	if !errors.As(err, &e) {
		return PushResultError
	}
	switch e.Kind {
	case exchange.KindInternal, exchange.KindUnavailable, exchange.KindUnspecified:
		return PushResultError
	default:
		return PushResultRejected
	}
}

// report hands what the push did to the metrics and writes the push's log
// line. The line is INFO for every outcome but error, which is WARN.
func (t *pushTrace) report(ctx context.Context, m CatalogMetrics, tenantID string, err error) {
	total := t.clk.Now().Sub(t.start)
	result := pushResultOf(ctx, err)
	for _, p := range t.phases {
		m.ObservePushPhase(p.phase, p.d)
	}
	m.ObservePushPhase(PushPhaseTotal, total)
	if t.rebuilt {
		m.ObserveSnapshot(SnapshotTriggerPush, t.rebuildDuration(), t.rows)
	}
	m.PushFinished(result, t.accepted, t.rejected)

	level := slog.LevelInfo
	if result == PushResultError {
		level = slog.LevelWarn
	}
	attrs := []any{
		"tenant_id", tenantID, "result", string(result), "entries", t.entries,
		"accepted", t.accepted, "rejected", t.rejected, "duration_ms", total.Milliseconds(),
	}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	reqctx.FromContext(ctx).Log(ctx, level, catalogPushMsg, attrs...)
}

func (t *pushTrace) rebuildDuration() time.Duration {
	for _, p := range t.phases {
		if p.phase == PushPhaseRebuild {
			return p.d
		}
	}
	return 0
}
