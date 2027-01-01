package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jason3012/relay/internal/api"
	"github.com/jason3012/relay/internal/netguard"
	"github.com/jason3012/relay/internal/store"
	"github.com/jason3012/relay/internal/testdb"
)

const apiKey = "test-key-0123456789"

type client struct {
	t     *testing.T
	url   string
	key   string
	store *store.Store
}

func start(t *testing.T) client {
	t.Helper()
	t.Parallel()
	s, err := store.Open(context.Background(), testdb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(s, apiKey, netguard.Guard{}, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	return client{t, srv.URL, apiKey, s}
}

// do sends a request and returns the status and decoded response.
func (c client) do(method, path, body string) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Error(err)
		return 0, nil
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		c.t.Errorf("%s %s: response is not JSON: %v", method, path, err)
	}
	return res.StatusCode, out
}

func (c client) must(want int, method, path, body string) map[string]any {
	c.t.Helper()
	got, out := c.do(method, path, body)
	if got != want {
		c.t.Fatalf("%s %s: got %d %v, want %d", method, path, got, out, want)
	}
	return out
}

func (c client) endpoint(customer, types string) string {
	c.t.Helper()
	out := c.must(201, "POST", "/v1/customers/"+customer+"/endpoints",
		`{"url":"https://example.com/hook","event_types":`+types+`}`)
	return out["id"].(string)
}

func (c client) deliveredTo(customer string, event any) []string {
	c.t.Helper()
	out := c.must(200, "GET", fmt.Sprintf("/v1/customers/%s/events/%s", customer, event), "")
	ids := []string{}
	for _, d := range out["deliveries"].([]any) {
		ids = append(ids, d.(map[string]any)["endpoint_id"].(string))
	}
	return ids
}

func TestEventGoesOnlyToItsCustomersSubscribedEndpoints(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	c.must(200, "PUT", "/v1/customers/globex", `{"name":"Globex"}`)
	paid := c.endpoint("acme", `["invoice.paid"]`)
	all := c.endpoint("acme", `["*"]`)
	c.endpoint("acme", `["user.created"]`)
	c.endpoint("globex", `["*"]`)

	event := c.must(201, "POST", "/v1/customers/acme/events", `{"key":"1","type":"invoice.paid","data":{"n":1}}`)
	added := c.endpoint("acme", `["*"]`)

	got := c.deliveredTo("acme", event["id"])
	if fmt.Sprint(got) != fmt.Sprint([]string{paid, all}) {
		t.Errorf("deliveries go to %v, want %v (later endpoint was %s)", got, []string{paid, all}, added)
	}
	c.must(404, "GET", fmt.Sprintf("/v1/customers/globex/events/%s", event["id"]), "")
}

func TestEventWithNoMatchingEndpointIsSaved(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	event := c.must(201, "POST", "/v1/customers/acme/events", `{"key":"1","type":"a","data":null}`)
	if got := c.deliveredTo("acme", event["id"]); len(got) != 0 {
		t.Errorf("got deliveries to %v, want none", got)
	}
}

func TestDuplicateKeys(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	c.must(200, "PUT", "/v1/customers/globex", `{"name":"Globex"}`)
	c.endpoint("acme", `["*"]`)
	const path = "/v1/customers/acme/events"
	first := c.must(201, "POST", path, `{"key":"k","type":"a","data":{"x":1,"y":9007199254740993}}`)

	same := c.must(200, "POST", path, `{"key":"k","type":"a","data":{ "y":9007199254740993, "x":1 }}`)
	if same["id"] != first["id"] || same["duplicate"] != true {
		t.Errorf("duplicate returned %v, want the original %v", same, first["id"])
	}
	if got := c.deliveredTo("acme", first["id"]); len(got) != 1 {
		t.Errorf("got %d deliveries after a duplicate, want 1", len(got))
	}
	c.must(409, "POST", path, `{"key":"k","type":"a","data":{"x":1,"y":9007199254740992}}`)
	c.must(409, "POST", path, `{"key":"k","type":"b","data":{"x":1,"y":9007199254740993}}`)

	other := c.must(201, "POST", "/v1/customers/globex/events", `{"key":"k","type":"a","data":1}`)
	if other["id"] == first["id"] {
		t.Error("two customers using the same key share an event")
	}
}

func TestSimultaneousDuplicatesSaveOneEvent(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	c.endpoint("acme", `["*"]`)

	var mu sync.Mutex
	statuses, ids := map[int]int{}, map[any]bool{}
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			status, out := c.do("POST", "/v1/customers/acme/events", `{"key":"k","type":"a","data":1}`)
			mu.Lock()
			defer mu.Unlock()
			statuses[status]++
			ids[out["id"]] = true
		})
	}
	wg.Wait()
	if statuses[201] != 1 || statuses[200] != 39 || len(ids) != 1 {
		t.Errorf("got statuses %v and %d event IDs, want one 201, the rest 200, one ID", statuses, len(ids))
	}
	for id := range ids {
		if got := c.deliveredTo("acme", id); len(got) != 1 {
			t.Errorf("got %d deliveries, want 1", len(got))
		}
	}
}

func TestRejectedRequests(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	const events, endpoints = "/v1/customers/acme/events", "/v1/customers/acme/endpoints"
	big := `{"key":"k","type":"a","data":"` + string(bytes.Repeat([]byte("x"), 300<<10)) + `"}`
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"unknown customer", "POST", "/v1/customers/nobody/events", `{"key":"k","type":"a","data":1}`, 404},
		{"endpoint for unknown customer", "POST", "/v1/customers/nobody/endpoints", `{"url":"https://e.com","event_types":["*"]}`, 404},
		{"endpoints of unknown customer", "GET", "/v1/customers/nobody/endpoints", ``, 404},
		{"no key", "POST", events, `{"type":"a","data":1}`, 400},
		{"null in key", "POST", events, `{"key":"\u0000","type":"a","data":1}`, 400},
		{"bad type", "POST", events, `{"key":"k","type":"a b","data":1}`, 400},
		{"wildcard type", "POST", events, `{"key":"k","type":"*","data":1}`, 400},
		{"no data", "POST", events, `{"key":"k","type":"a"}`, 400},
		{"not JSON", "POST", events, `{`, 400},
		{"invalid UTF-8", "POST", events, "{\"key\":\"k\",\"type\":\"a\",\"data\":\"\xff\"}", 400},
		{"too big", "POST", events, big, 413},
		{"null in customer ID", "POST", "/v1/customers/%00/events", `{"key":"k","type":"a","data":1}`, 400},
		{"invalid UTF-8 in customer ID", "GET", "/v1/customers/%ff/endpoints", ``, 400},
		{"null in event ID", "GET", events + "/%00", ``, 400},
		{"unknown event", "GET", events + "/evt_x", ``, 404},
		{"null in name", "PUT", "/v1/customers/x", `{"name":"\u0000"}`, 400},
		{"bad customer ID", "PUT", "/v1/customers/a%20b", `{"name":"x"}`, 400},
		{"no event types", "POST", endpoints, `{"url":"https://e.com","event_types":[]}`, 400},
		{"not a web URL", "POST", endpoints, `{"url":"ftp://e.com","event_types":["*"]}`, 400},
		{"password in URL", "POST", endpoints, `{"url":"https://u:p@e.com","event_types":["*"]}`, 400},
		{"private address", "POST", endpoints, `{"url":"http://169.254.169.254/","event_types":["*"]}`, 400},
		{"private IPv6 address", "POST", endpoints, `{"url":"http://[::ffff:10.0.0.1]/","event_types":["*"]}`, 400},
		{"no host", "POST", endpoints, `{"url":"https:///x","event_types":["*"]}`, 400},
		{"null in URL", "POST", endpoints, `{"url":"https://e.com/\u0000","event_types":["*"]}`, 400},
	} {
		if got, out := c.do(tc.method, tc.path, tc.body); got != tc.want {
			t.Errorf("%s: got %d %v, want %d", tc.name, got, out, tc.want)
		}
	}
	c.key = "wrong"
	c.must(401, "POST", events, `{"key":"k","type":"a","data":1}`)
	c.key = ""
	c.must(401, "GET", endpoints, "")
}

// A 503 tells the application to send the event again, so it must never be
// mistaken for a confirmation or a permanent rejection.
func TestDatabaseFailureIsNotConfirmed(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	c.store.Close()
	c.must(503, "POST", "/v1/customers/acme/events", `{"key":"k","type":"a","data":1}`)
	c.must(503, "GET", "/healthz", "")
}

func TestSecretIsShownOnlyOnce(t *testing.T) {
	c := start(t)
	c.must(200, "PUT", "/v1/customers/acme", `{"name":"Acme"}`)
	created := c.must(201, "POST", "/v1/customers/acme/endpoints", `{"url":"https://e.com","event_types":["*"]}`)
	secret, _ := created["secret"].(string)
	if !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("got secret %q", secret)
	}
	listed := c.must(200, "GET", "/v1/customers/acme/endpoints", "")
	if text := fmt.Sprint(listed); strings.Contains(text, secret) || !strings.Contains(text, created["id"].(string)) {
		t.Errorf("listing should include the endpoint and not its secret: %s", text)
	}
}
