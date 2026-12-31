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
	Heads(ctx context.Context) (map[int]domain.Head, error)
	DefaultBranch(ctx context.Context) (string, error)
	Item(ctx context.Context, number int) (domain.Item, error)
	AllComments(ctx context.Context) ([]github.Comment, error)
	ChangedComments(ctx context.Context, since time.Time) ([]github.Comment, error)
}

// How often Pit polls, and how often it reads everything.
const (
	PollEvery = time.Minute
	FullEvery = time.Hour
)

// overlap makes each poll read a little more than needed. Repeated items cost nothing.
const overlap = 2 * time.Minute

// Poller finds differences between GitHub and the database.
type Poller struct {
	GitHub GitHub
	Store  *store.Store
	Repo   string
	Target string // the target branch. Empty means the default branch of the repository.
	Log    *slog.Logger

	Every, FullEvery time.Duration // PollEvery and FullEvery, except in tests
}

// Run polls until the context ends. It reads everything at the start and at each FullEvery, and only changes in between.
func (p *Poller) Run(ctx context.Context) {
	var lastFull time.Time
	works := false
	for ctx.Err() == nil {
		full := lastFull.IsZero() || time.Since(lastFull) >= p.FullEvery
		wait := p.Every
		if err := p.Poll(ctx, full); err != nil {
			if ctx.Err() != nil {
				return
			}
			works = false
			p.Log.Error("cannot poll GitHub", "error", err)
			var later interface{ RetryAfter() time.Duration }
			if errors.As(err, &later) {
				wait = max(wait, later.RetryAfter())
			}
		} else {
			if !works { // Say it once, and again after an error.
				works = true
				p.Log.Info("connected to GitHub", "repository", p.Repo)
			}
			if full {
				lastFull = time.Now()
				p.retryFailed(ctx)
			}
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
	if repo.PolledAt.IsZero() {
		// The first scan must not miss an item, or Pit would later take it for a new one. The second look finds
		// what a deletion during the first look could hide.
		again, _, err := p.GitHub.Changed(ctx, time.Time{})
		if err != nil {
			return err
		}
		items = merge(again, items)
	}
	// We have not proved that every push changes the update time of a pull request, so compare all open heads.
	heads, err := p.GitHub.Heads(ctx)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].IsPR {
			items[i].Head = heads[items[i].Number]
		}
	}
	poll := store.Poll{At: at, Items: items, Heads: heads, Full: full, Target: p.Target}
	if full && p.Target == "" {
		if poll.Target, err = p.GitHub.DefaultBranch(ctx); err != nil {
			return err
		}
	}
	if repo.PolledAt.IsZero() {
		comments, err := p.GitHub.AllComments(ctx)
		if err != nil {
			return err
		}
		poll.Commented = map[int]bool{}
		for _, c := range comments {
			poll.Commented[c.Item] = true
		}
	} else if poll.Commands, err = p.commands(ctx, repo.PolledAt, full); err != nil {
		return err
	}
	return p.Store.SavePoll(ctx, repo.ID, poll)
}

// commands reads the new comments that are commands. A full poll looks back further and finds what a deletion
// during an earlier look could hide.
func (p *Poller) commands(ctx context.Context, polledAt time.Time, full bool) (list []store.Command, err error) {
	since := polledAt.Add(-overlap)
	if full {
		since = since.Add(-FullEvery)
	}
	comments, err := p.GitHub.ChangedComments(ctx, since)
	if err != nil {
		return nil, err
	}
	for _, c := range comments {
		if _, _, ok := domain.ParseCommand(c.Body); ok {
			list = append(list, store.Command{
				CommentID: c.ID, Item: c.Item, Actor: c.Author, Body: c.Body, Created: c.Created, Edited: c.Edited,
			})
		}
	}
	return list, nil
}

// merge adds the items of the second list that the first one does not have.
func merge(items, more []domain.Item) []domain.Item {
	have := map[int]bool{}
	for _, it := range items {
		have[it.Number] = true
	}
	for _, it := range more {
		if !have[it.Number] {
			items = append(items, it)
		}
	}
	return items
}

// Refresh reads the current content of an item and saves it. If it changed, the comment must change too. A new
// text of an issue also needs a new draft, and a merge can make clauses active.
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
		// An issue can have changed just before the merge.
		now := map[int]domain.Item{}
		if it.State == domain.Merged {
			if now, err = named(ctx, gh, db, j.WorkItemID, it); err != nil {
				return nil, err
			}
		}
		return func(tx pgx.Tx) error {
			changed, err := store.SaveItem(ctx, tx, j.WorkItemID, it)
			if err != nil || !changed.Any {
				return err
			}
			if changed.Text {
				// At once, even if the draft of the old text was waiting for a new budget.
				if err := store.RequestLater(ctx, tx, j.WorkItemID, store.Draft, 0); err != nil {
					return err
				}
			}
			if !it.IsPR && changed.State {
				return store.ClausesChanged(ctx, tx, j.WorkItemID)
			}
			if !it.IsPR {
				return store.ShowRequirement(ctx, tx, j.WorkItemID)
			}
			if changed.Merged {
				if err := store.Landed(ctx, tx, j.WorkItemID, it, now); err != nil {
					return err
				}
			}
			return store.Request(ctx, tx, j.WorkItemID, store.Comment)
		}, nil
	}
}

// named reads the issues that a pull request names, if its merge is new.
func named(ctx context.Context, gh GitHub, db *store.Store, workItemID int64, pr domain.Item) (map[int]domain.Item, error) {
	if snap, err := db.Snapshot(ctx, workItemID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	} else if err == nil && snap.State == domain.Merged {
		return nil, nil
	}
	issues := map[int]domain.Item{}
	for _, number := range domain.Links(pr.HTML) {
		it, err := gh.Item(ctx, number)
		if err != nil {
			return nil, err
		}
		issues[number] = it
	}
	return issues, nil
}
