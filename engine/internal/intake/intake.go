// Package intake keeps the database equal to GitHub.
package intake

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// GitHub is the part of GitHub that intake reads.
type GitHub interface {
	Changed(ctx context.Context, since time.Time) ([]domain.Item, time.Time, error)
	Heads(ctx context.Context) (map[int]string, error)
	Item(ctx context.Context, number int) (domain.Item, error)
	AllComments(ctx context.Context) ([]github.Comment, error)
}

const (
	pollEvery = time.Minute
	fullEvery = time.Hour
	// overlap makes each poll read a little more than needed. Repeated items cost nothing.
	overlap = 2 * time.Minute
)

// Poller finds differences between GitHub and the database.
type Poller struct {
	GitHub GitHub
	Store  *store.Store
	Repo   string
	Log    *slog.Logger
}

// Run polls until the context ends. It reads everything at the start and once per hour, and changes every minute.
func (p *Poller) Run(ctx context.Context) {
	var lastFull time.Time
	for ctx.Err() == nil {
		full := lastFull.IsZero() || time.Since(lastFull) >= fullEvery
		wait := pollEvery
		if err := p.Poll(ctx, full); err != nil {
			if ctx.Err() != nil {
				return
			}
			p.Log.Error("cannot poll GitHub", "error", err)
			var later interface{ RetryAfter() time.Duration }
			if errors.As(err, &later) {
				wait = max(wait, later.RetryAfter())
			}
		} else if full {
			lastFull = time.Now()
			p.retryFailed(ctx)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (p *Poller) retryFailed(ctx context.Context) {
	switch n, err := p.Store.RetryFailed(ctx); {
	case err != nil:
		p.Log.Error("cannot retry failed jobs", "error", err)
	case n > 0:
		p.Log.Info("trying failed jobs again", "jobs", n)
	}
}

// Poll looks at GitHub once. A full poll also finds items that were deleted.
func (p *Poller) Poll(ctx context.Context, full bool) error {
	repo, err := p.Store.Repo(ctx, p.Repo)
	if err != nil {
		return err
	}
	var since time.Time
	if repo.PolledAt.IsZero() {
		full = true
	}
	if !full {
		since = repo.PolledAt.Add(-overlap)
	}
	items, at, err := p.GitHub.Changed(ctx, since)
	if err != nil {
		return err
	}
	// We have not proved that every push changes the update time of a pull request, so compare all open heads.
	heads, err := p.GitHub.Heads(ctx)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].IsPR {
			items[i].HeadSHA = heads[items[i].Number]
		}
	}
	poll := store.Poll{At: at, Items: items, Heads: heads, Full: full}
	if repo.PolledAt.IsZero() {
		comments, err := p.GitHub.AllComments(ctx)
		if err != nil {
			return err
		}
		poll.Commented = map[int]bool{}
		for _, c := range comments {
			poll.Commented[c.Item] = true
		}
	}
	return p.Store.SavePoll(ctx, repo.ID, poll)
}

// Refresh reads the current content of an item and saves it. If it changed, the comment must change too.
func Refresh(gh GitHub, db *store.Store) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		number, err := db.Number(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		it, err := gh.Item(ctx, number)
		if err != nil {
			return nil, err
		}
		return func(tx pgx.Tx) error {
			changed, err := store.SaveItem(ctx, tx, j.WorkItemID, it)
			if err != nil || !changed {
				return err
			}
			return store.Request(ctx, tx, j.WorkItemID, store.Comment)
		}, nil
	}
}
