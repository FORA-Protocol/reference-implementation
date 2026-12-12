// Package metrics is the Exchange's Prometheus instrumentation. It owns one
// registry, holding the Go runtime and process collectors and the catalog
// push and snapshot metrics, and serves it in the Prometheus exposition format
// for the admin listener to mount at Path.
//
// No metric carries a tenant, caller or URI label, so the number of series is
// fixed whatever the catalog holds or who pushes to it.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// Path is where the admin listener serves the metrics.
const Path = "/metrics"

const (
	namespace = "fora_exchange"
	subsystem = "catalog"
)

// durationBuckets cover a push from milliseconds up to minutes: a proxy
// typically cuts a request at 30s or 60s, and a push or a bootstrap that runs
// longer than that still has to land in a bucket of its own.
var durationBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 60, 120, 240,
}

// Exchange holds the Exchange's metrics registry. It implements
// service.CatalogMetrics.
type Exchange struct {
	registry *prometheus.Registry

	pushRequests    *prometheus.CounterVec
	pushEntries     *prometheus.CounterVec
	pushDuration    *prometheus.HistogramVec
	pushInFlight    prometheus.Gauge
	snapshotRows    prometheus.Gauge
	snapshotRebuild *prometheus.HistogramVec
}

var _ service.CatalogMetrics = (*Exchange)(nil)

// New builds the registry with every Exchange metric and the Go runtime and
// process collectors. Every labelled series starts at zero, so a dashboard or
// rate() sees it before the first push.
func New() *Exchange {
	e := &Exchange{
		registry: prometheus.NewRegistry(),
		pushRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "push_requests_total",
			Help: "PushResources calls by result: accepted, rejected, error or canceled (the caller went away).",
		}, []string{"result"}),
		pushEntries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "push_entries_total",
			Help: "Catalog entries a push stored (accepted) or was refused for (rejected).",
		}, []string{"result"}),
		pushDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "push_duration_seconds",
			Help:    "Time a PushResources call spent per phase: validate, wait, persist, rebuild and total.",
			Buckets: durationBuckets,
		}, []string{"phase"}),
		pushInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "push_in_flight",
			Help: "PushResources calls in progress.",
		}),
		snapshotRows: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "snapshot_rows",
			Help: "Catalog rows, across every seat, in the snapshot discovery reads.",
		}),
		snapshotRebuild: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: subsystem, Name: "snapshot_rebuild_duration_seconds",
			Help:    "Time to build a new catalog snapshot, by trigger: bootstrap (full load) or push (its own rows).",
			Buckets: durationBuckets,
		}, []string{"trigger"}),
	}
	e.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		e.pushRequests, e.pushEntries, e.pushDuration, e.pushInFlight, e.snapshotRows, e.snapshotRebuild,
	)
	e.initSeries()
	return e
}

func (e *Exchange) initSeries() {
	for _, r := range service.PushResults {
		e.pushRequests.WithLabelValues(string(r))
	}
	for _, r := range []service.PushResult{service.PushResultAccepted, service.PushResultRejected} {
		e.pushEntries.WithLabelValues(string(r))
	}
	for _, p := range service.PushPhases {
		e.pushDuration.WithLabelValues(string(p))
	}
	for _, t := range service.SnapshotTriggers {
		e.snapshotRebuild.WithLabelValues(string(t))
	}
}

// Handler serves the registry in the Prometheus exposition format.
func (e *Exchange) Handler() http.Handler {
	return promhttp.HandlerFor(e.registry, promhttp.HandlerOpts{Registry: e.registry})
}

// PushStarted implements service.CatalogMetrics.
func (e *Exchange) PushStarted() {
	e.pushInFlight.Inc()
}

// PushFinished implements service.CatalogMetrics.
func (e *Exchange) PushFinished(result service.PushResult, acceptedEntries, rejectedEntries int) {
	e.pushInFlight.Dec()
	e.pushRequests.WithLabelValues(string(result)).Inc()
	e.pushEntries.WithLabelValues(string(service.PushResultAccepted)).Add(float64(acceptedEntries))
	e.pushEntries.WithLabelValues(string(service.PushResultRejected)).Add(float64(rejectedEntries))
}

// ObservePushPhase implements service.CatalogMetrics.
func (e *Exchange) ObservePushPhase(phase service.PushPhase, d time.Duration) {
	e.pushDuration.WithLabelValues(string(phase)).Observe(d.Seconds())
}

// ObserveSnapshot implements service.CatalogMetrics.
func (e *Exchange) ObserveSnapshot(trigger service.SnapshotTrigger, d time.Duration, rows int) {
	e.snapshotRebuild.WithLabelValues(string(trigger)).Observe(d.Seconds())
	e.snapshotRows.Set(float64(rows))
}
