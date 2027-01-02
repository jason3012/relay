package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jason3012/relay/internal/signing"
)

// Setup describes a run. Every customer has two endpoints, so every event
// becomes two deliveries.
type Setup struct {
	Customers int `json:"customers"`
	// AnswerMillis is the longest a healthy endpoint takes to answer.
	AnswerMillis int `json:"answer_millis"`
}

type Mode string

const (
	healthy Mode = "healthy"
	down    Mode = "down" // answers 500
	slow    Mode = "slow" // answers after Relay has given up
	late    Mode = "late" // answers correctly, after lateAnswer
)

const lateAnswer = 5 * time.Second

// SetMode changes customers First up to, and not including, End.
type SetMode struct {
	First int  `json:"first"`
	End   int  `json:"end"`
	Mode  Mode `json:"mode"`
}

// Send starts sending events to customers First up to End. Rate is events per
// second, and 0 is as fast as possible.
type Send struct {
	Events  int `json:"events"`
	Rate    int `json:"rate"`
	Senders int `json:"senders"`
	First   int `json:"first"`
	End     int `json:"end"`
	// Padding is how many bytes to add to each event.
	Padding int `json:"padding"`
}

// Stats comes from what the endpoints saw, not from Relay's own records.
type Stats struct {
	Sending       bool `json:"sending"`
	Confirmed     int  `json:"confirmed"`      // events Relay accepted
	SendRetries   int  `json:"send_retries"`   // submissions repeated after an error
	Expected      int  `json:"expected"`       // deliveries those events should cause
	Delivered     int  `json:"delivered"`      // distinct deliveries answered with 200
	Duplicates    int  `json:"duplicates"`     // further 200s for the same delivery
	Failed        int  `json:"failed"`         // in Relay's failed list and never delivered
	Outstanding   int  `json:"outstanding"`    // neither delivered nor failed
	Unexpected    int  `json:"unexpected"`     // delivered although never confirmed to the sender
	BadSignatures int  `json:"bad_signatures"` // requests whose signature did not match
	// Latency runs from Relay accepting an event to an endpoint answering 200.
	LatencyMillis map[string]float64 `json:"latency_millis"`
	// PerSecond is the median over whole seconds, leaving out the first and
	// last fifth of the run.
	PerSecond float64 `json:"per_second"`
}

type receipt struct {
	event    string
	endpoint int
}

// arrival is the first time an endpoint answered a delivery with 200.
type arrival struct {
	latency time.Duration
	sent    time.Time // when Relay accepted the event
}

type demo struct {
	api, key, self string

	mu         sync.Mutex
	setup      Setup
	prefix     string
	ids        []string // Relay's endpoint IDs
	secrets    []string
	modes      []Mode
	sending    int
	retries    int
	confirmed  map[string]int // event to customer
	first      map[receipt]arrival
	began      time.Time // when sending began
	arrivals   []time.Time
	duplicates int
	badSigns   int
}

func serve() error {
	d := &demo{api: os.Getenv("RELAY_API_URL"), key: os.Getenv("RELAY_API_KEY"), self: os.Getenv("DEMO_URL")}
	if d.api == "" || d.key == "" || d.self == "" {
		return fmt.Errorf("RELAY_API_URL, RELAY_API_KEY and DEMO_URL must be set")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook/{run}/{endpoint}", d.receive)
	mux.HandleFunc("POST /setup", handle(d.prepare))
	mux.HandleFunc("POST /mode", handle(d.setMode))
	mux.HandleFunc("POST /send", handle(d.send))
	mux.HandleFunc("GET /stats", d.stats)
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	return http.ListenAndServe(":8080", mux)
}

func handle[T any](f func(context.Context, T) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in T
		err := json.NewDecoder(r.Body).Decode(&in)
		if err == nil {
			err = f(r.Context(), in)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(w, "{}")
	}
}

// endpoints of customer c are 2c and 2c+1.
func (d *demo) customer(c int) string { return fmt.Sprintf("%s-%d", d.prefix, c) }

func (d *demo) prepare(ctx context.Context, s Setup) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sending > 0 {
		return fmt.Errorf("still sending")
	}
	n := 2 * s.Customers
	d.setup, d.prefix = s, strconv.FormatInt(time.Now().UnixMilli(), 36)
	d.ids, d.secrets, d.modes = make([]string, n), make([]string, n), slices.Repeat([]Mode{healthy}, n)
	d.confirmed, d.first = map[string]int{}, map[receipt]arrival{}
	d.arrivals, d.retries, d.duplicates, d.badSigns = nil, 0, 0, 0
	for c := range s.Customers {
		if err := d.call(ctx, "PUT", "/v1/customers/"+d.customer(c), map[string]string{"name": d.customer(c)}, nil); err != nil {
			return err
		}
		for e := 2 * c; e < 2*c+2; e++ {
			var created struct{ ID, Secret string }
			err := d.call(ctx, "POST", "/v1/customers/"+d.customer(c)+"/endpoints", map[string]any{
				"url": fmt.Sprintf("%s/hook/%s/%d", d.self, d.prefix, e), "event_types": []string{"invoice.paid"}}, &created)
			if err != nil {
				return err
			}
			d.ids[e], d.secrets[e] = created.ID, created.Secret
		}
	}
	return nil
}

func (d *demo) setMode(_ context.Context, m SetMode) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m.First < 0 || m.End > d.setup.Customers {
		return fmt.Errorf("no such customers")
	}
	for e := 2 * m.First; e < 2*m.End; e++ {
		d.modes[e] = m.Mode
	}
	return nil
}

func (d *demo) send(_ context.Context, s Send) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s.First < 0 || s.End > d.setup.Customers || s.First >= s.End || s.Senders < 1 {
		return fmt.Errorf("invalid request")
	}
	if d.sending == 0 {
		d.began = time.Now()
	}
	d.sending++
	run := rand.Uint64()
	numbers := make(chan int)
	go func() {
		began := time.Now()
		for i := range s.Events {
			if s.Rate > 0 {
				time.Sleep(time.Until(began.Add(time.Duration(i) * time.Second / time.Duration(s.Rate))))
			}
			numbers <- i
		}
		close(numbers)
	}()
	var senders sync.WaitGroup
	for range s.Senders {
		senders.Go(func() {
			for i := range numbers {
				customer := s.First + i%(s.End-s.First)
				d.sendOne(customer, fmt.Sprintf("%x-%d", run, i), i, s.Padding)
			}
		})
	}
	go func() {
		senders.Wait()
		d.mu.Lock()
		d.sending--
		d.mu.Unlock()
	}()
	return nil
}

// sendOne does what an application should do: repeat the same key until Relay
// confirms it.
func (d *demo) sendOne(customer int, key string, number, padding int) {
	event := map[string]any{"key": key, "type": "invoice.paid", "data": map[string]any{
		"invoice": number, "amount": 1999, "padding": strings.Repeat("x", padding)}}
	for {
		var accepted struct{ ID string }
		err := d.call(context.Background(), "POST", "/v1/customers/"+d.customer(customer)+"/events", event, &accepted)
		d.mu.Lock()
		if err == nil {
			d.confirmed[accepted.ID] = customer
			d.mu.Unlock()
			return
		}
		d.retries++
		d.mu.Unlock()
		time.Sleep(200 * time.Millisecond)
	}
}

func (d *demo) receive(w http.ResponseWriter, r *http.Request) {
	e, err := strconv.Atoi(r.PathValue("endpoint"))
	d.mu.Lock()
	if err != nil || r.PathValue("run") != d.prefix || e < 0 || e >= len(d.modes) {
		d.mu.Unlock()
		http.Error(w, "from an earlier run", http.StatusGone)
		return
	}
	mode, secret, longest := d.modes[e], d.secrets[e], d.setup.AnswerMillis
	d.mu.Unlock()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	switch mode {
	case down:
		w.WriteHeader(http.StatusInternalServerError)
		return
	case slow:
		select {
		case <-time.After(20 * time.Second):
		case <-r.Context().Done():
		}
		return
	}
	if mode == late {
		select {
		case <-time.After(lateAnswer):
		case <-r.Context().Done():
			return
		}
	} else if longest > 0 {
		time.Sleep(time.Duration(1+rand.IntN(longest)) * time.Millisecond)
	}
	var sent struct{ Timestamp time.Time }
	json.Unmarshal(body, &sent)
	seconds, _ := strconv.ParseInt(r.Header.Get("webhook-timestamp"), 10, 64)
	want := http.Header{}
	signing.SetHeaders(want, secret, r.Header.Get("webhook-id"), time.Unix(seconds, 0), body)

	d.mu.Lock()
	defer d.mu.Unlock()
	if r.PathValue("run") != d.prefix {
		return // the next run began while this one waited
	}
	if !hmac.Equal([]byte(want.Get("webhook-signature")), []byte(r.Header.Get("webhook-signature"))) {
		d.badSigns++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	key := receipt{r.Header.Get("webhook-id"), e}
	if _, seen := d.first[key]; seen {
		d.duplicates++
		return
	}
	now := time.Now()
	d.first[key] = arrival{now.Sub(sent.Timestamp), sent.Timestamp}
	d.arrivals = append(d.arrivals, now)
}

// stats reports on customers first up to end, which default to all of them.
// With early=5s, latency covers only events from the first 5 seconds.
func (d *demo) stats(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	first, end := 0, d.setup.Customers
	d.mu.Unlock()
	if v, err := strconv.Atoi(r.URL.Query().Get("first")); err == nil {
		first = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("end")); err == nil {
		end = v
	}
	early, _ := time.ParseDuration(r.URL.Query().Get("early"))
	failed := map[receipt]bool{}
	if r.URL.Query().Has("failed") {
		for e := 2 * first; e < 2*end; e++ {
			if err := d.listFailed(r.Context(), e, failed); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	s := Stats{Sending: d.sending > 0, SendRetries: d.retries, Duplicates: d.duplicates, BadSignatures: d.badSigns}
	for event, c := range d.confirmed {
		if c < first || c >= end {
			continue
		}
		s.Confirmed++
		for e := 2 * c; e < 2*c+2; e++ {
			s.Expected++
			if _, ok := d.first[receipt{event, e}]; ok {
				s.Delivered++
			} else if failed[receipt{event, e}] {
				s.Failed++
			} else {
				s.Outstanding++
			}
		}
	}
	var latencies []time.Duration
	for key, a := range d.first {
		if _, ok := d.confirmed[key.event]; !ok {
			s.Unexpected++
		}
		if key.endpoint >= 2*first && key.endpoint < 2*end && (early == 0 || a.sent.Sub(d.began) < early) {
			latencies = append(latencies, a.latency)
		}
	}
	slices.Sort(latencies)
	s.LatencyMillis = map[string]float64{}
	for name, q := range map[string]float64{"p50": .5, "p95": .95, "p99": .99, "max": 1} {
		if n := len(latencies); n > 0 {
			s.LatencyMillis[name] = float64(latencies[min(n-1, int(q*float64(n)))].Microseconds()) / 1000
		}
	}
	s.PerSecond = medianRate(d.arrivals)
	json.NewEncoder(w).Encode(s)
}

func medianRate(arrivals []time.Time) float64 {
	if len(arrivals) == 0 {
		return 0
	}
	perSecond := map[int64]int{}
	for _, t := range arrivals {
		perSecond[t.Unix()]++
	}
	from, to := arrivals[0].Unix(), arrivals[len(arrivals)-1].Unix()
	trim := (to - from + 1) / 5
	var counts []int
	for s := from + trim; s <= to-trim; s++ {
		counts = append(counts, perSecond[s])
	}
	slices.Sort(counts)
	return float64(counts[len(counts)/2])
}

func (d *demo) listFailed(ctx context.Context, endpoint int, into map[receipt]bool) error {
	d.mu.Lock()
	path := fmt.Sprintf("/v1/customers/%s/endpoints/%s/failed", d.customer(endpoint/2), d.ids[endpoint])
	d.mu.Unlock()
	before := ""
	for {
		var page struct {
			Deliveries []struct {
				ID      int64
				EventID string `json:"event_id"`
			}
		}
		if err := d.call(ctx, "GET", path+before, nil, &page); err != nil {
			return err
		}
		if len(page.Deliveries) == 0 {
			return nil
		}
		for _, f := range page.Deliveries {
			into[receipt{f.EventID, endpoint}] = true
			before = fmt.Sprintf("?before=%d", f.ID)
		}
	}
}

var client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	MaxIdleConnsPerHost: 200,
}}

func (d *demo) call(ctx context.Context, method, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, d.api+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.key)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode > 299 {
		return fmt.Errorf("%s %s: %d %.200s", method, path, res.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
