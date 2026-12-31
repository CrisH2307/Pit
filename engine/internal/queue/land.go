package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

const (
	landAgain = 5 * time.Second // until the next look
	maxTries  = 5               // how often GitHub may answer without a move
)

// prepare looks at everything on GitHub once more. If it is what the approver saw, it saves that Pit is going to land.
func prepare(ctx context.Context, gh Git, db *store.Store, n now, wasPassed bool, look func(pgx.Tx) (*State, error)) (result, time.Duration, error) {
	t := n.test
	var changed []int64
	for _, number := range append(domain.Links(n.state.Item.HTML), n.state.Item.Number) {
		id, known, err := db.Neighbour(ctx, t.WorkItemID, number)
		if err != nil {
			return nil, 0, err
		}
		fresh, err := gh.Item(ctx, number)
		if err != nil {
			return nil, 0, fmt.Errorf("read #%d before landing: %w", number, err)
		}
		if !fresh.Same(known) && !(fresh.State == domain.Gone && known.State == domain.Gone) {
			changed = append(changed, id)
		}
	}
	return func(tx pgx.Tx) error {
		if !wasPassed {
			if err := errors.Join(store.TestPassed(ctx, tx, t.ID), store.Request(ctx, tx, t.WorkItemID, store.Comment)); err != nil {
				return err
			}
		}
		// Pit reads these again. After that, Look sees if the pull request can stay in the queue.
		for _, id := range changed {
			if err := store.RequestLater(ctx, tx, id, store.Refresh, 0); err != nil {
				return err
			}
		}
		s, err := look(tx)
		if err != nil || len(changed) > 0 || s == nil || s.entry != t.EntryID || len(s.Waiting) > 0 {
			return err
		}
		return errors.Join(store.StartLanding(ctx, tx, t.ID), store.Request(ctx, tx, t.WorkItemID, store.Comment))
	}, landAgain, nil
}

// land moves the target branch to the merge commit. Each time, it first reads where the target branch is, because the
// answer to an earlier request can be lost. This is the only place that changes the target branch.
func land(ctx context.Context, gh Git, t *store.Test) (result, time.Duration, error) {
	at, err := gh.Branch(ctx, t.Target)
	gone := errors.Is(err, github.ErrNotFound)
	if err != nil && !gone {
		return nil, 0, fmt.Errorf("read the target branch: %w", err)
	}
	stop := func(why string) (result, time.Duration, error) {
		return func(tx pgx.Tx) error {
			if err := store.PauseQueue(ctx, tx, t.WorkItemID, store.Pause{Reason: why, SHA: at}); err != nil {
				return err
			}
			return end(ctx, t, verdict{Result: store.Dropped, Reason: "The queue is paused."})(tx)
		}, 0, nil
	}
	switch {
	case gone && t.Tries < maxTries:
		if err := gh.CheckRepo(ctx); err != nil {
			return nil, 0, err
		}
		return func(tx pgx.Tx) error { return store.CountTry(ctx, tx, t.ID) }, landAgain, nil
	case gone:
		return stop(store.MovedBack)
	case at == t.BaseSHA && t.Tries >= maxTries:
		return stop(store.Refused)
	case at == t.BaseSHA:
		err := gh.MoveBranch(ctx, t.Target, t.MergeSHA)
		if later := (*github.Wait)(nil); ctx.Err() != nil || errors.As(err, &later) {
			return nil, 0, err
		}
		wait := time.Duration(0) // to read it back
		if err != nil {
			wait = landAgain
		}
		return func(tx pgx.Tx) error { return store.CountTry(ctx, tx, t.ID) }, wait, nil
	}
	landed := at == t.MergeSHA
	if !landed {
		if landed, err = gh.Contains(ctx, at, t.MergeSHA); err != nil {
			return nil, 0, err
		}
	}
	if landed {
		return func(tx pgx.Tx) error {
			seen, err := entryFacts(ctx, tx, t.EntryID)
			if err != nil {
				return err
			}
			if err := store.FinishLanding(ctx, tx, t, seen.Requirements); err != nil {
				return err
			}
			// GitHub needs some seconds to show the pull request as merged.
			return errors.Join(store.Request(ctx, tx, t.WorkItemID, store.Comment), store.RequestLater(ctx, tx, t.WorkItemID, store.Refresh, 10*time.Second))
		}, 0, nil
	}
	forward, err := gh.Contains(ctx, at, t.BaseSHA)
	if err != nil {
		return nil, 0, err
	}
	if !forward {
		return stop(store.MovedBack)
	}
	return end(ctx, t, verdict{Result: store.Dropped, Reason: "The target branch moved."}), 0, nil
}

// healthy looks for the runs of the target branch at the commit that was tested. Known is false if they do not tell.
func healthy(ctx context.Context, gh Git, t *store.Test) (ok, known bool, url string, err error) {
	runs, err := gh.Runs(ctx, t.Target, t.BaseSHA)
	if err != nil {
		return false, false, "", err
	}
	v := judge(runs, t.Workflows, 0, time.Hour)
	return v.Passed, v.Passed || v.Result == store.Fail, v.URL, nil
}
