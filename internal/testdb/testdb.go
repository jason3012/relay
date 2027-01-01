// Package testdb gives each test its own empty Postgres database.
package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const defaultURL = "postgres://relay:relay@localhost:55432/relay"

// New returns the URL of a new database that is dropped when the test ends.
// It fails the test, rather than skipping it, when Postgres is not running.
func New(t testing.TB) string {
	t.Helper()
	ctx := context.Background()
	admin := os.Getenv("RELAY_TEST_DATABASE_URL")
	if admin == "" {
		admin = defaultURL
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("Postgres is not reachable, run `make deps`: %v", err)
	}
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", name)); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}
