// Package api is the HTTP API the application uses to send events and manage
// customers.
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jason3012/relay/internal/metrics"
	"github.com/jason3012/relay/internal/netguard"
	"github.com/jason3012/relay/internal/store"
)

const maxBodyBytes = 256 << 10

var (
	idPattern        = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$`)
	keyPattern       = regexp.MustCompile(`^[\x21-\x7e]{1,255}$`)
	eventTypePattern = regexp.MustCompile(`^[A-Za-z0-9_]+(\.[A-Za-z0-9_]+)*$`)
)

type server struct {
	store *store.Store
	guard netguard.Guard
	log   *slog.Logger
}

func New(s *store.Store, apiKey string, guard netguard.Guard, log *slog.Logger) http.Handler {
	srv := &server{store: s, guard: guard, log: log}

	v1 := http.NewServeMux()
	v1.HandleFunc("PUT /v1/customers/{customer}", checkIDs(srv.putCustomer))
	v1.HandleFunc("POST /v1/customers/{customer}/endpoints", checkIDs(srv.createEndpoint))
	v1.HandleFunc("GET /v1/customers/{customer}/endpoints", checkIDs(srv.listEndpoints))
	v1.HandleFunc("POST /v1/customers/{customer}/events", checkIDs(srv.createEvent))
	v1.HandleFunc("GET /v1/customers/{customer}/events/{event}", checkIDs(srv.getEvent))
	v1.HandleFunc("POST /v1/customers/{customer}/endpoints/{endpoint}/enable", checkIDs(srv.setEnabled(s.EnableEndpoint)))
	v1.HandleFunc("POST /v1/customers/{customer}/endpoints/{endpoint}/disable", checkIDs(srv.setEnabled(s.DisableEndpoint)))
	v1.HandleFunc("GET /v1/customers/{customer}/endpoints/{endpoint}/failed", checkIDs(srv.listFailed))
	v1.HandleFunc("POST /v1/customers/{customer}/endpoints/{endpoint}/replay", checkIDs(srv.replayRange))
	v1.HandleFunc("POST /v1/customers/{customer}/deliveries/{delivery}/replay", checkIDs(srv.replay))

	mux := http.NewServeMux()
	mux.Handle("/v1/", requireKey(apiKey, v1))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Ping(r.Context()); err != nil {
			writeError(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func requireKey(apiKey string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(apiKey))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		got := sha256.Sum256([]byte(token))
		if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			writeError(w, http.StatusUnauthorized, "missing or wrong API key")
			return
		}
		// Answer "not confirmed" rather than hang if the database freezes.
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// checkIDs rejects IDs that could never exist. Postgres refuses some bytes, and
// the application would be told to keep retrying.
func checkIDs(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"customer", "event", "endpoint", "delivery"} {
			if id := r.PathValue(name); id != "" && !idPattern.MatchString(id) {
				writeError(w, http.StatusBadRequest, name+" ID must be 1 to 64 letters, digits, dots, dashes or underscores, and not start with a dot")
				return
			}
		}
		next(w, r)
	}
}

func (s *server) putCustomer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("customer")
	var body struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Name == "" || len(body.Name) > 255 || strings.ContainsRune(body.Name, 0) {
		writeError(w, http.StatusBadRequest, "name must be 1 to 255 bytes with no null characters")
		return
	}
	customer, err := s.store.PutCustomer(r.Context(), id, body.Name)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, customer)
}

func (s *server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL        string   `json:"url"`
		EventTypes []string `json:"event_types"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if problem := s.checkURL(body.URL); problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	if len(body.EventTypes) == 0 || len(body.EventTypes) > 100 {
		writeError(w, http.StatusBadRequest, `event_types must list 1 to 100 types, or "*" for all`)
		return
	}
	for _, t := range body.EventTypes {
		if t != store.AllEventTypes && !validEventType(t) {
			writeError(w, http.StatusBadRequest, "invalid event type in event_types")
			return
		}
	}
	endpoint, secret, err := s.store.CreateEndpoint(r.Context(), r.PathValue("customer"), body.URL, body.EventTypes)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		store.Endpoint
		Secret string `json:"secret"`
	}{endpoint, secret})
}

func (s *server) listEndpoints(w http.ResponseWriter, r *http.Request) {
	endpoints, err := s.store.ListEndpoints(r.Context(), r.PathValue("customer"))
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"endpoints": endpoints})
}

func (s *server) createEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key  string          `json:"key"`
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	switch {
	case !keyPattern.MatchString(body.Key):
		writeError(w, http.StatusBadRequest, "key must be 1 to 255 printable ASCII characters with no spaces")
		return
	case !validEventType(body.Type):
		writeError(w, http.StatusBadRequest, "type must look like invoice.paid")
		return
	case len(body.Data) == 0:
		writeError(w, http.StatusBadRequest, "data is required")
		return
	}
	event, duplicate, err := s.store.AcceptEvent(r.Context(), r.PathValue("customer"), body.Key, body.Type, body.Data)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	metrics.EventsAccepted.WithLabelValues(strconv.FormatBool(duplicate)).Inc()
	status := http.StatusCreated
	if duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, struct {
		store.Event
		Duplicate bool `json:"duplicate"`
	}{event, duplicate})
}

func (s *server) getEvent(w http.ResponseWriter, r *http.Request) {
	event, deliveries, err := s.store.GetEvent(r.Context(), r.PathValue("customer"), r.PathValue("event"))
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		store.Event
		Deliveries []store.Delivery `json:"deliveries"`
	}{event, deliveries})
}

func (s *server) setEnabled(change func(context.Context, string, string) (store.Endpoint, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		endpoint, err := change(r.Context(), r.PathValue("customer"), r.PathValue("endpoint"))
		if err != nil {
			s.storeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, endpoint)
	}
}

func (s *server) listFailed(w http.ResponseWriter, r *http.Request) {
	before := int64(math.MaxInt64)
	if v := r.URL.Query().Get("before"); v != "" {
		var err error
		if before, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeError(w, http.StatusBadRequest, "before must be a delivery ID")
			return
		}
	}
	failed, err := s.store.ListFailed(r.Context(), r.PathValue("customer"), r.PathValue("endpoint"), before)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": failed})
}

func (s *server) replay(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("delivery"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.store.Replay(r.Context(), r.PathValue("customer"), id); err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"replayed": 1})
}

func (s *server) replayRange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.From.IsZero() || !body.From.Before(body.To) {
		writeError(w, http.StatusBadRequest, "from and to are required, and from must be earlier")
		return
	}
	count, err := s.store.ReplayRange(r.Context(), r.PathValue("customer"), r.PathValue("endpoint"), body.From, body.To)
	if err != nil {
		s.storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int64{"replayed": count})
}

func validEventType(t string) bool {
	return len(t) <= 128 && eventTypePattern.MatchString(t)
}

// checkURL catches plain mistakes early. It cannot prove a URL is safe, because
// a name can point somewhere else later. The worker checks each connection.
func (s *server) checkURL(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || len(raw) > 2048 || u.Hostname() == "":
		return "url must be a full web address of at most 2048 bytes"
	case u.Scheme != "http" && u.Scheme != "https":
		return "url must start with http:// or https://"
	case u.User != nil:
		return "url must not contain a username or password"
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !s.guard.Allows(addr) {
		return "url must not use a private or reserved address"
	}
	return ""
}

func (s *server) storeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrKeyReused), errors.Is(err, store.ErrDisabled), errors.Is(err, store.ErrNotFailed):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		// The commit may have happened before the connection broke, so the
		// answer is "unknown", and resending with the same key settles it.
		writeError(w, http.StatusServiceUnavailable, "not confirmed, send it again with the same contents")
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "body is larger than 256 KB")
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read body")
		return false
	}
	// encoding/json accepts invalid UTF-8, which would reach endpoints as
	// invalid JSON.
	if !utf8.Valid(raw) {
		writeError(w, http.StatusBadRequest, "body is not valid UTF-8")
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		writeError(w, http.StatusBadRequest, "body is not the expected JSON")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
