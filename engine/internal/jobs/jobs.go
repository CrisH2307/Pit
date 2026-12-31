// Package jobs runs the work that the store hands out.
package jobs

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/store"
)

// Handler does one kind of work. It must be safe to repeat. It returns a function that saves the result.
// The runner calls that function in the transaction that completes the job.
type Handler func(ctx context.Context, j *store.Job) (save func(pgx.Tx) error, err error)

// Runner claims jobs and runs them one at a time. Several runners can share one database.
type Runner struct {
	Store    *store.Store
	Handlers map[store.Kind]Handler
	Log      *slog.Logger
	Idle     time.Duration // the wait when there is nothing to do
}

// workTime is less than the lease, so a handler stops before another worker can take the job.
const workTime = store.Lease - 10*time.Second

// Run works until the context ends.
func (r *Runner) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := r.Once(ctx)
		if err != nil && ctx.Err() == nil {
			r.Log.Error("cannot run a job", "error", err)
		}
		if err != nil || !worked {
			select {
			case <-ctx.Done():
			case <-time.After(r.Idle):
			}
		}
	}
}

// Once runs at most one job. The error is about the database. A failed job is not an error here.
func (r *Runner) Once(ctx context.Context) (worked bool, err error) {
	j, err := r.Store.Claim(ctx, slices.Collect(maps.Keys(r.Handlers))...)
	if err != nil || j == nil {
		return false, err
	}
	log := r.Log.With("job", j.ID, "kind", j.Kind)

	err = r.work(ctx, j)
	var wait interface{ RetryAfter() time.Duration }
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, store.ErrStale):
		log.Warn("dropped a late result")
		return true, nil
	case ctx.Err() != nil:
		// Pit is stopping. Return the job, so the next start does not wait for the lease.
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = r.Store.Postpone(end, j, 0)
	case errors.As(err, &wait):
		log.Info("job waits", "reason", err)
		err = r.Store.Postpone(ctx, j, wait.RetryAfter())
	default:
		log.Warn("job failed", "attempt", j.Attempts+1, "error", err)
		err = r.Store.Fail(ctx, j, err)
	}
	if errors.Is(err, store.ErrStale) {
		err = nil
	}
	return true, err
}

func (r *Runner) work(ctx context.Context, j *store.Job) error {
	limited, cancel := context.WithTimeout(ctx, workTime)
	defer cancel()
	save, err := r.Handlers[j.Kind](limited, j)
	if err != nil {
		return err
	}
	return r.Store.Finish(limited, j, save)
}
