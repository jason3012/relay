package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jason3012/relay/internal/testdb"
)

func TestSameJSON(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{`{"a":1,"b":[{"c":2,"d":3}]}`, `{ "b":[{"d":3,"c":2}], "a":1 }`, true},
		{`"\u0041"`, `"A"`, true},
		{`[1,2]`, `[2,1]`, false},
		{`{}`, `[]`, false},
		{`null`, `"null"`, false},
		{`9007199254740993`, `9007199254740992`, false},
		{`{"a":1,"a":2}`, `{"a":3,"a":2}`, false},
		{`"\ud800"`, `"\ud801"`, false},
		{`{"\ud800":1}`, `{"\ud801":1}`, false},
	} {
		if got := sameJSON([]byte(tc.a), []byte(tc.b)); got != tc.want {
			t.Errorf("%s and %s: got %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCommitsReachDiskWhateverTheServerDefault(t *testing.T) {
	ctx, url := context.Background(), testdb.New(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `ALTER DATABASE `+conn.Config().Database+` SET synchronous_commit = off`); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.pool.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&got); err != nil || got != "on" {
		t.Errorf("synchronous_commit is %q, error %v, want on", got, err)
	}
}
