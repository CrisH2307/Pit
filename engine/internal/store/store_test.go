package store

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), testdb.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func (s *Store) mustExec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *Store) number(t *testing.T, sql string, args ...any) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenTwiceAtTheSameTime(t *testing.T) {
	url := testdb.URL(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			s, err := Open(t.Context(), url, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Error(err)
				return
			}
			s.Close()
		})
	}
	wg.Wait()
}

func TestMigrate(t *testing.T) {
	s := open(t)
	known := s.number(t, `SELECT max(version) FROM schema_migrations`)
	files := fstest.MapFS{}
	add := func(name, sql string) { files[name] = &fstest.MapFile{Data: []byte(sql)} }
	s.mustExec(t, `DELETE FROM schema_migrations`)

	add("0001_a.sql", `CREATE TABLE a (x int)`)
	add("0002_b.sql", `CREATE TABLE b (x int); SELECT wrong`)
	if err := s.migrate(t.Context(), files); err == nil || !strings.Contains(err.Error(), "0002_b.sql") {
		t.Fatalf("err = %v, want one that names 0002_b.sql", err)
	}
	if n := s.number(t, `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema AND tablename IN ('a', 'b')`); n != 0 {
		t.Fatalf("%d tables remain after a failed migration, want 0", n)
	}

	add("0002_b.sql", `CREATE TABLE b (x int)`)
	for range 2 { // The second time has nothing to do.
		if err := s.migrate(t.Context(), files); err != nil {
			t.Fatal(err)
		}
	}

	add("0004_d.sql", `SELECT 1`)
	if err := s.migrate(t.Context(), files); err == nil || !strings.Contains(err.Error(), "0003") {
		t.Fatalf("err = %v, want one about the missing number 0003", err)
	}

	s.mustExec(t, `INSERT INTO schema_migrations (version) VALUES (99)`)
	if err := s.migrate(t.Context(), files); err == nil || !strings.Contains(err.Error(), "newer Pit") {
		t.Fatalf("err = %v, want one that asks for a newer Pit", err)
	}
	if known < 1 {
		t.Fatalf("Open applied %d migrations, want at least 1", known)
	}
}
