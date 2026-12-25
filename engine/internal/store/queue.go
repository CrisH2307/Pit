package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Pull is what the merge queue must know about the files of a pull request at one commit.
type Pull struct {
	domain.Head
	Fork     bool
	Files    []string
	Complete bool // Otherwise GitHub did not list all files.
}

// SavePull must run inside Finish.
func SavePull(ctx context.Context, tx pgx.Tx, workItemID int64, p Pull) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO pulls (work_item_id, head_sha, base_branch, fork, files, complete)
		VALUES ($1, $2, $3, $4, coalesce($5::text[], '{}'), $6)
		ON CONFLICT (work_item_id) DO UPDATE
		SET head_sha = $2, base_branch = $3, fork = $4, files = excluded.files, complete = $6`,
		workItemID, p.HeadSHA, p.BaseBranch, p.Fork, p.Files, p.Complete)
	if err != nil {
		return fmt.Errorf("save the files of item %d: %w", workItemID, err)
	}
	return nil
}

// ShowPulls asks for new comments on the open pull requests that have one. It is meant for the start of the engine,
// because the queue can be new or have other rules now.
func (s *Store) ShowPulls(ctx context.Context) error {
	return s.Locked(ctx, func(tx pgx.Tx) error { return showPulls(ctx, tx) })
}

func showPulls(ctx context.Context, tx pgx.Tx) error {
	comment := func(ctx context.Context, tx pgx.Tx, id int64) error { return Request(ctx, tx, id, Comment) }
	return forEach(ctx, tx, comment, `
		SELECT w.id FROM work_items w
		CROSS JOIN LATERAL (SELECT is_pr, state FROM snapshots WHERE work_item_id = w.id ORDER BY seq DESC LIMIT 1) s
		WHERE is_pr AND state = 'open' AND EXISTS (SELECT FROM jobs WHERE work_item_id = w.id AND kind = 'comment')`)
}

// RequestFiles asks for the files of a pull request. If that failed for good, it asks again only after a change of the
// pull request.
func RequestFiles(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	var failed bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = $2 AND state = 'failed'
			AND requested_at >= (SELECT max(seen_at) FROM snapshots WHERE work_item_id = $1))`, workItemID, ReadFiles).Scan(&failed); err != nil || failed {
		return err
	}
	return Request(ctx, tx, workItemID, ReadFiles)
}

// Locked runs a transaction that decides with what counts, outside of a job.
func (s *Store) Locked(ctx context.Context, do func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := LockClauses(ctx, tx); err != nil {
			return err
		}
		return do(tx)
	})
}

// Candidate is everything in the database that decides if a pull request can be in the queue.
type Candidate struct {
	domain.Item
	Target string // the branch that Pit merges into
	Failed bool   // The tests of this commit failed before.
	Pull   *Pull  // Nil: Pit has not read the files of this commit yet.
	Links  []Named
}

// Named is an issue that a pull request names, and how far it was compared.
type Named struct {
	Link
	Comparison Comparison // empty if the clauses are active already
	Comparing  bool       // A comparison that is missing is only a matter of time. Otherwise it failed.
}

// ReadCandidate reads a pull request. Call LockClauses first.
func ReadCandidate(ctx context.Context, tx pgx.Tx, workItemID int64) (c Candidate, err error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(selectCurrent, "w.id = $1"), workItemID)
	if err != nil {
		return c, err
	}
	st, err := pgx.CollectExactlyOneRow(rows, scanStored)
	if err != nil {
		return c, fmt.Errorf("read the snapshot of item %d: %w", workItemID, err)
	}
	c.Item = st.item
	if err := tx.QueryRow(ctx, `
		SELECT target_branch FROM repos WHERE id = (SELECT repo_id FROM work_items WHERE id = $1)`, workItemID).Scan(&c.Target); err != nil {
		return c, err
	}
	var p Pull
	err = tx.QueryRow(ctx, `SELECT head_sha, base_branch, fork, files, complete FROM pulls WHERE work_item_id = $1`, workItemID).
		Scan(&p.HeadSHA, &p.BaseBranch, &p.Fork, &p.Files, &p.Complete)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return c, err
	}
	if err == nil && p.HeadSHA == c.HeadSHA && p.BaseBranch == c.BaseBranch {
		c.Pull = &p
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM candidates JOIN queue_entries e ON e.id = entry_id
			WHERE work_item_id = $1 AND head_sha = $2 AND candidates.result IN ('fail', 'flaky'))`, workItemID, c.HeadSHA).Scan(&c.Failed); err != nil {
		return c, err
	}
	named, err := links(ctx, tx, workItemID)
	if err != nil {
		return c, err
	}
	for _, l := range named {
		n := Named{Link: l}
		if l.Requirement != nil && !l.Requirement.Active {
			if n.Comparison, err = comparison(ctx, tx, l.itemID); err != nil {
				return c, err
			}
			// If two approved issues were not compared, the job of either one can do it.
			ids := []int64{l.Requirement.ID}
			for _, o := range n.Comparison.Left {
				ids = append(ids, o.RequirementID)
			}
			if err := tx.QueryRow(ctx, `
				SELECT bool_or(not_compared = '' AND EXISTS (
					SELECT FROM jobs j WHERE j.work_item_id = r.work_item_id AND kind = 'compare' AND state NOT IN ('done', 'failed')))
				FROM requirements r WHERE id = ANY($1)`, ids).Scan(&n.Comparing); err != nil {
				return c, err
			}
		}
		c.Links = append(c.Links, n)
	}
	return c, nil
}

// QueueCode returns the code for these facts. If the newest code of the pull request is for other facts, it makes a
// new one.
func QueueCode(ctx context.Context, tx pgx.Tx, workItemID int64, facts string) (code string, err error) {
	var old string
	err = tx.QueryRow(ctx, `SELECT code, facts FROM queue_codes WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1`, workItemID).Scan(&code, &old)
	if err == nil && old == facts {
		return code, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	code = strings.ToLower(rand.Text()[:8])
	if _, err := tx.Exec(ctx, `INSERT INTO queue_codes (code, work_item_id, facts) VALUES ($1, $2, $3)`, code, workItemID, facts); err != nil {
		return "", fmt.Errorf("save a code for item %d: %w", workItemID, err)
	}
	return code, nil
}

// Entry is one time that an approver queued a pull request.
type Entry struct {
	ID     int64
	Facts  string // what the approver accepted
	At     time.Time
	Result string // Empty: it is in the queue. Or a result of its last test, or one of the results below.

	Reason string // why Pit ended it, or empty
	Repair bool   // It repairs the target branch.

	// About its newest test, or empty.
	URL               string // the run that decided
	HeadSHA, MergeSHA string
}

// The results of an entry.
const (
	EntryChanged = "changed" // Something is different from what the approver saw.
	EntryHeld    = "held"    // An approver took it out.
	EntryLanded  = "landed"  // The target branch has it.
)

// LastEntry returns the newest entry of a pull request, or nil.
func LastEntry(ctx context.Context, tx pgx.Tx, workItemID int64) (*Entry, error) {
	var e Entry
	err := tx.QueryRow(ctx, `
		SELECT e.id, facts, e.created_at, e.result, CASE WHEN ended_by = '' THEN ended_reason ELSE '' END, repair,
			coalesce(c.url, ''), coalesce(c.head_sha, ''), coalesce(c.merge_sha, '')
		FROM queue_entries e JOIN queue_codes USING (code)
		LEFT JOIN LATERAL (SELECT url, head_sha, merge_sha FROM candidates WHERE entry_id = e.id ORDER BY id DESC LIMIT 1) c ON true
		WHERE e.work_item_id = $1 ORDER BY e.id DESC LIMIT 1`, workItemID).Scan(&e.ID, &e.Facts, &e.At, &e.Result, &e.Reason, &e.Repair,
		&e.URL, &e.HeadSHA, &e.MergeSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the queue entry of item %d: %w", workItemID, err)
	}
	return &e, nil
}

// Facts returns what the approver of an entry accepted.
func Facts(ctx context.Context, tx pgx.Tx, entryID int64) (facts string, err error) {
	err = tx.QueryRow(ctx, `SELECT facts FROM queue_codes JOIN queue_entries USING (code) WHERE queue_entries.id = $1`, entryID).Scan(&facts)
	return facts, err
}

// together is how long the queue waits after a command. Pit reads all new commands in one round and runs them in any
// order, so an earlier one can still come.
const together = 5 * time.Second

// Enqueue puts a pull request into the queue. It must not be there already. The time is the one of the command, because
// that decides who was first.
func Enqueue(ctx context.Context, tx pgx.Tx, workItemID int64, code, actor, reason string, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO queue_entries (work_item_id, code, actor, reason, created_at) VALUES ($1, $2, $3, $4, $5)`,
		workItemID, code, actor, storable(reason), at); err != nil {
		return fmt.Errorf("queue item %d: %w", workItemID, err)
	}
	return RequestLater(ctx, tx, workItemID, RunTest, together)
}

// EndEntry takes an entry out of the queue. The actor and the reason are empty if no person did it.
func EndEntry(ctx context.Context, tx pgx.Tx, id int64, result, actor, reason string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE queue_entries SET ended_at = now(), result = $2, ended_by = $3, ended_reason = $4
		WHERE id = $1 AND ended_at IS NULL`, id, result, actor, storable(reason)); err != nil {
		return fmt.Errorf("end queue entry %d: %w", id, err)
	}
	// Its test ends too, and the next one can start.
	item := func(ctx context.Context, tx pgx.Tx, id int64) error { return Request(ctx, tx, id, RunTest) }
	return forEach(ctx, tx, item, `SELECT work_item_id FROM queue_entries WHERE id = $1`, id)
}
