package jobs

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

// Each case runs one job and looks at what is saved about it.
func TestOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		state    string
		attempts int
		wait     time.Duration
	}{
		"done":  {nil, "done", 0, 0},
		"wait":  {&github.Wait{For: time.Hour}, "pending", 0, time.Hour},
		"error": {errors.New("broken"), "pending", 1, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			url := testdb.URL(t)
			log := slog.New(slog.DiscardHandler)
			db, err := store.Open(t.Context(), url, log)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			sql, err := pgxpool.New(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer sql.Close()
			repo, err := db.Repo(t.Context(), "o/r")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SaveDelivery(t.Context(), repo.ID, "a", "issues", 1); err != nil {
				t.Fatal(err)
			}
			r := &Runner{Store: db, Log: log, Handlers: map[store.Kind]Handler{
				store.Refresh: func(ctx context.Context, _ *store.Job) (func(pgx.Tx) error, error) {
					if end, ok := ctx.Deadline(); !ok || time.Until(end) > store.Lease-5*time.Second {
						t.Error("the handler may work longer than the lease")
					}
					return func(pgx.Tx) error { return nil }, tc.err
				},
			}}
			if worked, err := r.Once(t.Context()); !worked || err != nil {
				t.Fatal(worked, err)
			}
			var state string
			var attempts int
			var wait time.Duration
			if err := sql.QueryRow(t.Context(), `SELECT state, attempts, run_after - now() FROM jobs`).
				Scan(&state, &attempts, &wait); err != nil {
				t.Fatal(err)
			}
			if state != tc.state || attempts != tc.attempts || wait > tc.wait || wait < tc.wait-5*time.Second {
				t.Fatalf("got %s, %d attempts, wait %v, want %s, %d, %v", state, attempts, wait, tc.state, tc.attempts, tc.wait)
			}
		})
	}
}
