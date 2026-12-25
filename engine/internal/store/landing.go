package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// StartLanding saves that Pit is going to move the target branch. After this, nothing about the pull request stops it.
func StartLanding(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE candidates SET landing_at = now() WHERE id = $1 AND ended_at IS NULL AND landing_at IS NULL`, id)
	return err
}

// CountTry saves that GitHub answered one more request to move the target branch.
func CountTry(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE candidates SET tries = tries + 1 WHERE id = $1`, id)
	return err
}

// FinishLanding saves that the target branch has the merge commit, and makes the given requirements count. They are the
// ones that the approver saw, even if their issues have a new text now.
func FinishLanding(ctx context.Context, tx pgx.Tx, t *Test, requirements []int64) error {
	if err := EndTest(ctx, tx, t, EntryLanded, "", ""); err != nil {
		return err
	}
	if err := EndEntry(ctx, tx, t.EntryID, EntryLanded, "", ""); err != nil {
		return err
	}
	var changed []int64
	for _, id := range requirements {
		var issue int64
		if err := tx.QueryRow(ctx, `SELECT work_item_id FROM requirements WHERE id = $1`, id).Scan(&issue); err != nil {
			return fmt.Errorf("find requirement %d: %w", id, err)
		}
		r, err := loadRequirement(ctx, tx, `id = $1`, id)
		if err != nil {
			return err
		}
		if r.Active {
			continue
		}
		more, err := Activate(ctx, tx, issue, r)
		if err != nil {
			return err
		}
		changed = append(changed, more...)
	}
	if t.Repair {
		if err := endPause(ctx, tx, t.WorkItemID, ""); err != nil {
			return err
		}
	}
	if changed == nil {
		return nil
	}
	return ClausesChanged(ctx, tx, changed...)
}

// Pause is a time in which Pit merges nothing.
type Pause struct {
	Reason string
	SHA    string // the commit of the target branch, or empty
	URL    string // the failed run, or empty
}

// Why the queue is paused.
const (
	Broken    = "broken"     // The target branch fails its own workflows.
	Refused   = "refused"    // GitHub does not let Pit move the target branch.
	MovedBack = "moved back" // The target branch lost commits or is gone.
)

// Paused returns the open pause of the repository of an item, or nil.
func Paused(ctx context.Context, q querier, workItemID int64) (*Pause, error) {
	var p Pause
	err := q.QueryRow(ctx, `
		SELECT reason, sha, url FROM pauses
		WHERE ended_at IS NULL AND repo_id = (SELECT repo_id FROM work_items WHERE id = $1)`, workItemID).Scan(&p.Reason, &p.SHA, &p.URL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the pause: %w", err)
	}
	return &p, nil
}

// PauseQueue stops the queue of the repository of an item. If it is paused already, the first reason stays.
func PauseQueue(ctx context.Context, tx pgx.Tx, workItemID int64, p Pause) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO pauses (repo_id, reason, sha, url) SELECT repo_id, $2, $3, $4 FROM work_items WHERE id = $1
		ON CONFLICT DO NOTHING`, workItemID, p.Reason, p.SHA, p.URL); err != nil {
		return fmt.Errorf("pause the queue: %w", err)
	}
	return showQueue(ctx, tx, workItemID)
}

// Resume ends the pause. It reports false if there is none.
func Resume(ctx context.Context, tx pgx.Tx, workItemID int64, actor string) (bool, error) {
	p, err := Paused(ctx, tx, workItemID)
	if err != nil || p == nil {
		return false, err
	}
	return true, endPause(ctx, tx, workItemID, actor)
}

func endPause(ctx context.Context, tx pgx.Tx, workItemID int64, actor string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE pauses SET ended_at = now(), ended_by = $2
		WHERE ended_at IS NULL AND repo_id = (SELECT repo_id FROM work_items WHERE id = $1)`, workItemID, actor); err != nil {
		return fmt.Errorf("end the pause: %w", err)
	}
	return showQueue(ctx, tx, workItemID)
}

// showQueue asks for new comments on everything in the queue, and for a look at whose turn it is.
func showQueue(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	all, err := Queue(ctx, tx, workItemID)
	if err != nil {
		return err
	}
	for _, e := range all {
		if err := errors.Join(Request(ctx, tx, e.WorkItemID, Comment), Request(ctx, tx, e.WorkItemID, RunTest)); err != nil {
			return err
		}
	}
	return nil
}

// MarkRepair saves that this entry repairs the target branch.
func MarkRepair(ctx context.Context, tx pgx.Tx, entryID int64) error {
	_, err := tx.Exec(ctx, `UPDATE queue_entries SET repair = true WHERE id = $1`, entryID)
	return err
}

// Neighbour returns another issue or pull request of the same repository, as Pit saw it last.
func (s *Store) Neighbour(ctx context.Context, workItemID int64, number int) (id int64, it domain.Item, err error) {
	if err := s.pool.QueryRow(ctx, `
		SELECT id FROM work_items WHERE number = $2 AND repo_id = (SELECT repo_id FROM work_items WHERE id = $1)`, workItemID, number).Scan(&id); err != nil {
		return 0, it, fmt.Errorf("find #%d: %w", number, err)
	}
	snap, err := s.Snapshot(ctx, id)
	return id, snap.Item, err
}
