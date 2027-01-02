// Package worker sends deliveries to endpoints and records what happened.
package worker

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jason3012/relay/internal/health"
	"github.com/jason3012/relay/internal/metrics"
	"github.com/jason3012/relay/internal/netguard"
	"github.com/jason3012/relay/internal/queue"
	"github.com/jason3012/relay/internal/retry"
	"github.com/jason3012/relay/internal/signing"
	"github.com/jason3012/relay/internal/store"
)

type Worker struct {
	Store *store.Store
	Queue *queue.Queue
	Log   *slog.Logger
	Clock retry.Clock
	Rules store.Rules
	Guard netguard.Guard
	// Concurrency is the most requests that may be in their first second at
	// once. As many again may take longer.
	Concurrency int
	// SlowLimit is the most requests in progress, for all workers together, to
	// endpoints that are slow.
	SlowLimit int
	// Timeout limits one whole request.
	Timeout time.Duration
	// Lease is how long a claimed delivery belongs to this worker. It must be
	// longer than Timeout, or deliveries still in progress would be sent again.
	Lease time.Duration
}

// Run works until ctx ends, then finishes the requests already in progress.
func (w *Worker) Run(ctx context.Context) {
	client := newClient(w.Guard, 2*w.Concurrency)
	// Every request starts in a quick slot. After health.SlowAfter it moves to a
	// long one, so that slow endpoints nobody knew about can't keep the others
	// waiting until they answer.
	quick, long := make(slots, w.Concurrency), make(slots, w.Concurrency)
	var sending sync.WaitGroup
	defer sending.Wait()
	for ctx.Err() == nil {
		// Receive only what can start now. A message held while waiting for a
		// free slot would be hidden from workers that have one.
		free := quick.take(ctx)
		claims, leaseEnd, err := w.receive(ctx, free)
		for range free - len(claims) {
			<-quick
		}
		if err != nil && ctx.Err() == nil {
			w.Log.Error("could not take work", "error", err)
			time.Sleep(500 * time.Millisecond)
		}
		for _, c := range claims {
			sending.Go(func() { w.deliver(client, c, leaseEnd, quick, long) })
		}
	}
}

// slots holds one value for each slot in use.
type slots chan struct{}

// take waits for one slot, then takes as many more as are free, up to one batch.
func (s slots) take(ctx context.Context) int {
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		return 0
	}
	for n := 1; n < queue.BatchSize; n++ {
		select {
		case s <- struct{}{}:
		default:
			return n
		}
	}
	return queue.BatchSize
}

func (w *Worker) receive(ctx context.Context, max int) (claims []store.Claim, leaseEnd time.Time, err error) {
	if max == 0 {
		return nil, leaseEnd, nil
	}
	began := time.Now()
	messages, err := w.Queue.Receive(ctx, max)
	if err != nil || len(messages) == 0 {
		return nil, leaseEnd, err
	}
	began = pickedUp("receive", began)
	// From here on, finish even if the worker is told to stop, so that claimed
	// deliveries are sent and not left for the scheduler to recover.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ids := make([]int64, len(messages))
	for i, m := range messages {
		ids[i] = m.DeliveryID
	}
	leaseEnd = time.Now().Add(w.Lease)
	claims, err = w.Store.Claim(ctx, ids, w.SlowLimit, w.Lease)
	w.Store.DropIfFrozen(err)
	if err != nil {
		return nil, leaseEnd, err
	}
	began = pickedUp("claim", began)
	// The claims are saved, so the messages have done their job. The stale
	// ones go too. If this fails they come back later and are stale then.
	if err := w.Queue.Delete(ctx, messages); err != nil {
		w.Log.Warn("could not delete messages", "error", err)
	}
	pickedUp("delete", began)
	return claims, leaseEnd, nil
}

// pickedUp records how long a step took, and returns when the next one began.
func pickedUp(step string, began time.Time) time.Time {
	now := time.Now()
	metrics.PickupSeconds.WithLabelValues(step).Observe(now.Sub(began).Seconds())
	return now
}

// deliver sends c and records the result. It starts with one of the quick slots,
// and frees the slot it ends with.
func (w *Worker) deliver(client *http.Client, c store.Claim, leaseEnd time.Time, quick, long slots) {
	slot := quick
	defer func() { <-slot }()
	ctx, cancel := context.WithTimeout(context.Background(), w.Timeout)
	metrics.Sending.WithLabelValues("quick").Inc()
	sending := "quick"
	began := time.Now()
	done := make(chan store.Result, 1)
	go func() { done <- w.send(ctx, client, c) }()
	var result store.Result
	slow := time.NewTimer(health.SlowAfter)
	select {
	case result = <-done:
	case <-slow.C:
		// Mark it first. The freed slot is filled at once, and until the mark is
		// saved, this endpoint's next delivery could take it.
		w.markSlow(c)
		select {
		case result = <-done:
		case long <- struct{}{}:
			<-quick
			slot, sending = long, "long"
			metrics.Sending.WithLabelValues("quick").Dec()
			metrics.Sending.WithLabelValues("long").Inc()
			result = <-done
		}
	}
	slow.Stop()
	result.Took = time.Since(began)
	metrics.AttemptSeconds.Observe(result.Took.Seconds())
	metrics.Sending.WithLabelValues(sending).Dec()
	cancel()

	// Keep trying to record until the lease ends. After that the
	// scheduler treats the attempt as unknown and the delivery is sent again.
	ctx, cancel = context.WithDeadline(context.Background(), leaseEnd)
	defer cancel()
	for {
		try, cancel := context.WithTimeout(ctx, 3*time.Second)
		recorded, err := w.Store.Finish(try, c, result, w.Rules)
		cancel()
		w.Store.DropIfFrozen(err)
		if err == nil && !recorded {
			return
		}
		if err == nil {
			retry := c.AttemptsUsed > 1
			metrics.Attempts.WithLabelValues(string(result.Outcome), strconv.FormatBool(retry)).Inc()
			if result.Outcome == store.Succeeded && !retry {
				metrics.DeliverySeconds.Observe(time.Since(c.EventTime).Seconds())
			}
			return
		}
		w.Log.Error("could not record result", "delivery", c.DeliveryID, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// markSlow tells every scheduler and worker that the endpoint is slow while its
// request still runs. If that fails, Finish records it later.
func (w *Worker) markSlow(c store.Claim) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Many requests can get here at once and wait for a connection, so a
	// timeout doesn't mean that the connections are frozen.
	if err := w.Store.MarkSlow(ctx, c.EndpointID); err != nil {
		w.Log.Warn("could not mark the endpoint as slow", "endpoint", c.EndpointID, "error", err)
	}
}

func (w *Worker) send(ctx context.Context, client *http.Client, c store.Claim) store.Result {
	body := payload(c)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return failed(0, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Relay/1")
	if err := signing.SetHeaders(req.Header, c.Secret, c.EventID, time.Now(), body); err != nil {
		return failed(0, err)
	}
	res, err := client.Do(req)
	if err != nil {
		w.Log.Info("request failed", "delivery", c.DeliveryID, "error", err)
		return failed(0, describe(err))
	}
	defer res.Body.Close()
	// After a 101 the body is the raw connection, which ignores ctx, and an
	// endpoint could keep this worker reading forever. Relay never asks to
	// switch protocols, so there is nothing to read.
	if res.StatusCode != http.StatusSwitchingProtocols {
		// Reading a short body lets the connection be used again.
		io.CopyN(io.Discard, res.Body, 16<<10)
	}
	if wait, ok := retryAfter(res, time.Now()); ok {
		r := failed(res.StatusCode, errors.New("the endpoint asked to retry later"))
		r.Outcome, r.Wait = store.RetryLater, w.Clock.Shorten(wait)
		return r
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return failed(res.StatusCode, fmt.Errorf("endpoint answered %d", res.StatusCode))
	}
	return store.Result{Outcome: store.Succeeded, StatusCode: res.StatusCode}
}

const longestRetryAfter = 10 * time.Hour

// retryAfter reads how long a 429 or 503 asks Relay to wait, as a number of
// seconds or a date. ok is false when it gives no time in the future.
func retryAfter(res *http.Response, now time.Time) (wait time.Duration, ok bool) {
	if res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	value := res.Header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		wait = time.Duration(min(seconds, uint64(longestRetryAfter/time.Second))) * time.Second
	} else if date, err := http.ParseTime(value); err == nil {
		wait = date.Sub(now)
	}
	return min(wait, longestRetryAfter), wait > 0
}

// describe explains a failed request without the addresses in Go's own errors.
// Customers can see these, and they would reveal what Relay's network looks like.
func describe(err error) error {
	var dns *net.DNSError
	var timeout net.Error
	var tlsErr *tls.CertificateVerificationError
	switch {
	case errors.Is(err, netguard.ErrBlocked), errors.As(err, &dns) && dns.IsNotFound:
		// One message for both. Telling them apart would let a customer find
		// out which internal names exist.
		return errors.New("the host was not found, or its address is private or reserved")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the endpoint took too long to answer")
	case errors.As(err, &dns):
		return errors.New("the host name could not be looked up")
	case errors.As(err, &tlsErr):
		return errors.New("the endpoint's certificate is not valid")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("the endpoint refused the connection")
	}
	return errors.New("the connection failed")
}

func failed(status int, err error) store.Result {
	message := err.Error()
	return store.Result{Outcome: store.Failed, StatusCode: status, Error: message[:min(len(message), 500)]}
}

// payload builds the same bytes for every attempt. The application's data is
// copied in as it was received.
func payload(c store.Claim) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"type":%q,"timestamp":%q,"data":`, c.EventType, c.EventTime.UTC().Format(time.RFC3339Nano))
	b.Write(c.Data)
	b.WriteByte('}')
	return b.Bytes()
}

func newClient(guard netguard.Guard, concurrency int) *http.Client {
	return &http.Client{
		// Proxy stays unset. Through a proxy, the guard would check the proxy's
		// address and not the endpoint's.
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: 10 * time.Second, Control: guard.Control}).DialContext,
			TLSHandshakeTimeout:    10 * time.Second,
			MaxIdleConns:           concurrency,
			MaxIdleConnsPerHost:    10,
			IdleConnTimeout:        30 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
			DisableCompression:     true,
			ForceAttemptHTTP2:      true,
			// Many requests share one HTTP/2 connection. If it dies silently,
			// each would time out until a ping finds out.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 5 * time.Second},
		},
		// Only a 2xx is a success, so a redirect is an answer, not a path to follow.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
