package main_test

import (
	"strings"
	"testing"
	"time"
)

func TestPrivateAddressesAreBlockedByDefault(t *testing.T) {
	r := newRelay(t, map[string]string{"RELAY_ALLOW_PRIVATE_ADDRESSES": ""})
	rec := newReceiver(t, nil)
	_, port, _ := strings.Cut(strings.TrimPrefix(rec.URL, "http://"), ":")
	// localhost is a name that resolves to a private address.
	hosts := []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]"}
	for _, host := range hosts {
		r.endpoint("http://" + host + ":" + port)
	}
	r.start("scheduler")
	r.start("worker")
	id := r.send(1)[0]

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, deliveries, err := r.store.GetEvent(t.Context(), "acme", id)
		if err != nil {
			t.Fatal(err)
		}
		blocked := 0
		for _, d := range deliveries {
			if len(d.Attempts) > 0 && d.Attempts[0].Error == "the host was not found, or its address is private or reserved" {
				blocked++
			}
		}
		if blocked == len(hosts) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("want all %d blocked, got %+v", len(hosts), deliveries)
		}
	}
	if n := len(rec.all()); n != 0 {
		t.Errorf("the private server received %d requests", n)
	}
}
