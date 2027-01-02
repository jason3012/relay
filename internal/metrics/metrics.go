// Package metrics holds what Relay reports to Prometheus.
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	EventsAccepted = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "relay_events_accepted_total",
		Help: "Events confirmed to the application. Duplicates were already saved.",
	}, []string{"duplicate"})

	Attempts = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "relay_attempts_total",
		Help: "Recorded attempts by outcome, and whether they were retries.",
	}, []string{"outcome", "retry"})

	AttemptSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "relay_attempt_seconds",
		Help:    "How long endpoints took to answer.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 15},
	})

	DeliverySeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "relay_delivery_seconds",
		Help:    "Time from accepting an event to a successful first attempt.",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300},
	})

	Sending = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "relay_worker_sending",
		Help: "Requests this worker has in progress, by the slots they use. Long ones have run for a second or more.",
	}, []string{"slots"})

	PickupSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "relay_worker_pickup_seconds",
		Help:    "How long each step of picking up one batch of messages took.",
		Buckets: []float64{.0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
	}, []string{"step"})

	RoundSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "relay_scheduler_round_seconds",
		Help:    "How long the scheduler took to find and queue what is due.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
	})

	Deliveries = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "relay_deliveries",
		Help: "Deliveries by state. Succeeded ones are not counted.",
	}, []string{"state"})

	Endpoints = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "relay_endpoints",
		Help: "Endpoints by status.",
	}, []string{"status"})

	SlowEndpoints = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "relay_slow_endpoints",
		Help: "Endpoints that share the limit for slow ones. They are counted in relay_endpoints too.",
	})
)

// Serve answers Prometheus and health checks until ctx ends.
func Serve(ctx context.Context, addr string, log *slog.Logger) {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	context.AfterFunc(ctx, func() { server.Close() })
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("metrics server stopped", "error", err)
	}
}
