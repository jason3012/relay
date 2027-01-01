package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jason3012/relay/internal/store"
	"github.com/jason3012/relay/internal/testdb"
)

func open(t *testing.T) *store.Store {
	t.Helper()
	s, _ := openURL(t)
	return s
}

func openURL(t *testing.T) (*store.Store, string) {
	t.Helper()
	t.Parallel()
	url := testdb.New(t)
	s, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, url
}

func TestDataIsKeptByteForByte(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, err := s.PutCustomer(ctx, "acme", "Acme"); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{ "b":1.0, "a":"\u0000<", "b":2 }`,
		strings.Repeat("[", 9000) + strings.Repeat("]", 9000),
	} {
		e, _, err := s.AcceptEvent(ctx, "acme", data[:3], "a", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		saved, _, err := s.GetEvent(ctx, "acme", e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if string(saved.Data) != data {
			t.Errorf("saved %.60q, want %.60q", saved.Data, data)
		}
	}
}

func TestMigrateTwiceIsHarmless(t *testing.T) {
	s := open(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}
