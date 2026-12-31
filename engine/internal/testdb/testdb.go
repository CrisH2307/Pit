// Package testdb gives each test its own empty Postgres schema.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// URL returns the address of a new, empty schema. It is removed when the test ends.
func URL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("PIT_TEST_DATABASE_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PIT_TEST_DATABASE_URL is not set")
		}
		t.Skip("PIT_TEST_DATABASE_URL is not set, see docs/develop.md")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ToLower(rand.Text())
	exec(t, base, "CREATE SCHEMA "+schema)
	t.Cleanup(func() { exec(t, base, "DROP SCHEMA "+schema+" CASCADE") })

	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func exec(t *testing.T, url, sql string) {
	t.Helper()
	ctx := context.Background() // t.Context is already cancelled during cleanup.
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}
