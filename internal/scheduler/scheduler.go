// Package scheduler moves due deliveries from Postgres onto the queue and
// recovers the ones whose message or worker disappeared.
package scheduler

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jason3012/relay/internal/metrics"
	"github.com/jason3012/relay/internal/queue"
	"github.com/jason3012/relay/internal/store"
)

type Scheduler struct {
	Store *store.Store
	Queue *queue.Queue
	Log   *slog.Logger
	Rules store.Rules
	// QueueCap is the most deliveries queued at once. The rest of the backlog
	// waits in Postgres.
	QueueCap int
	// EndpointLimit is the most deliveries queued or sending for one endpoint.
	EndpointLimit int
	// QueueTimeout is how long a delivery stays queued before the scheduler
	// checks whether its message was lost.
	QueueTimeout time.Duration
}

const (
	interval = 100 * time.Millisecond
	// stepTimeout keeps a frozen connection from stopping all later work.
	stepTimeout = 5 * time.Second
)

// Run works until ctx ends. Errors are logged and retried on the next round,
// because everything left undone is still in Postgres.
func (s *Scheduler) Run(ctx context.Context) {
	go s.reportCounts(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		began := time.Now()
		for _, step := range []struct {
			name string
			run  func(context.Context) error
		}{
			{"recover crashed attempts", s.recoverCrashed},
			{"fail deliveries to disabled endpoints", s.Store.FailDisabled},
			{"resend lost messages", s.resendLost},
			{"queue due deliveries", s.queueDue},
		} {
			stepCtx, cancel := context.WithTimeout(ctx, stepTimeout)
			err := step.run(stepCtx)
			cancel()
			s.Store.DropIfFrozen(err)
			if err != nil && ctx.Err() == nil {
				s.Log.Error("scheduler step failed", "step", step.name, "error", err)
			}
		}
		metrics.RoundSeconds.Observe(time.Since(began).Seconds())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// reportCounts runs beside the main loop, so slow counting never delays work.
func (s *Scheduler) reportCounts(ctx context.Context) {
	for ctx.Err() == nil {
		stepCtx, cancel := context.WithTimeout(ctx, stepTimeout)
		counts, err := s.Store.Counts(stepCtx)
		cancel()
		if err == nil {
			for state, n := range counts.Deliveries {
				metrics.Deliveries.WithLabelValues(state).Set(float64(n))
			}
			for status, n := range counts.Endpoints {
				metrics.Endpoints.WithLabelValues(status).Set(float64(n))
			}
		} else if ctx.Err() == nil {
			s.Log.Warn("could not count deliveries", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Scheduler) recoverCrashed(ctx context.Context) error {
	n, err := s.Store.RecoverCrashed(ctx, s.Rules)
	metrics.Attempts.WithLabelValues(string(store.Unknown), "false").Add(float64(n))
	if n > 0 && err == nil {
		s.Log.Warn("recovered deliveries from stopped workers", "count", n)
	}
	return err
}

// resendLost sends messages again only when the queue holds fewer messages
// than there are queued deliveries. A delivery that is overdue because workers
// are behind still has its message, and sending another would grow the backlog.
func (s *Scheduler) resendLost(ctx context.Context) error {
	queued, overdue, err := s.Store.CountOverdue(ctx)
	if err != nil || overdue == 0 {
		return err
	}
	depth, err := s.Queue.Depth(ctx)
	if err != nil || depth >= queued {
		return err
	}
	ids, err := s.Store.Requeue(ctx, queued-depth, s.QueueTimeout)
	if err != nil {
		return err
	}
	s.Log.Warn("resending lost messages", "count", len(ids))
	return s.send(ctx, ids)
}

func (s *Scheduler) queueDue(ctx context.Context) error {
	ids, err := s.Store.QueueDue(ctx, s.QueueCap, s.EndpointLimit, s.QueueTimeout)
	if err != nil {
		return err
	}
	return s.send(ctx, ids)
}

func (s *Scheduler) send(ctx context.Context, ids []int64) error {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		unsent   []int64
		firstErr error
		slots    = make(chan struct{}, 8)
	)
	for batch := range slices.Chunk(ids, queue.BatchSize) {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			failed, err := s.Queue.Send(ctx, batch)
			mu.Lock()
			defer mu.Unlock()
			unsent = append(unsent, failed...)
			if firstErr == nil {
				firstErr = err
			}
		})
	}
	wg.Wait()
	if len(unsent) > 0 {
		// ctx may be the reason they were not sent.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.Store.Unqueue(ctx, unsent); err != nil {
			return err
		}
	}
	return firstErr
}
