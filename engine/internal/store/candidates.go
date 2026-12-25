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

// Test is a merge of a pull request with the target branch, and what the workflows said about it.
type Test struct {
	ID         int64
	WorkItemID int64
	EntryID    int64
	BaseSHA    string
	HeadSHA    string
	Workflows  []string      // the files that must pass
	Temporary  string        // the branch on which GitHub merges
	Branch     string        // the branch on which the workflows run
	MergeSHA   string        // Empty: not made yet.
	Started    bool          // The test branch is there, so the workflows can run.
	Age        time.Duration // since the start, on the clock of the database
	Passed     bool
	Target     string // the target branch
	Repair     bool   // An approver said that the pull request repairs the target branch.
	Landing    bool   // Pit moves the target branch now.
	Tries      int    // how often GitHub answered a request to move it
}

const selectTest = `
	SELECT c.id, e.work_item_id, entry_id, base_sha, head_sha, workflows, temporary, branch, merge_sha, started_at IS NOT NULL,
		coalesce(extract(epoch FROM now() - started_at), 0)::float8, passed_at IS NOT NULL, target, repair, landing_at IS NOT NULL, tries
	FROM candidates c JOIN queue_entries e ON e.id = entry_id `

func scanTest(row pgx.CollectableRow) (t Test, err error) {
	var seconds float64
	err = row.Scan(&t.ID, &t.WorkItemID, &t.EntryID, &t.BaseSHA, &t.HeadSHA, &t.Workflows, &t.Temporary, &t.Branch, &t.MergeSHA, &t.Started, &seconds, &t.Passed,
		&t.Target, &t.Repair, &t.Landing, &t.Tries)
	t.Age = time.Duration(seconds * float64(time.Second))
	return t, err
}

// OpenTest returns the test that is not over in the repository of an item, or nil. There is at most one.
func OpenTest(ctx context.Context, q querier, workItemID int64) (*Test, error) {
	rows, err := q.Query(ctx, selectTest+`
		WHERE c.ended_at IS NULL AND c.repo_id = (SELECT repo_id FROM work_items WHERE id = $1)`, workItemID)
	if err != nil {
		return nil, err
	}
	t, err := pgx.CollectOneRow(rows, scanTest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open test: %w", err)
	}
	return &t, nil
}

// StartTest saves a new test with names for its branches. Nobody can guess them, so nobody can take them before.
func StartTest(ctx context.Context, tx pgx.Tx, e Queued, pr domain.Item, base string, workflows []string) error {
	id := strings.ToLower(rand.Text())
	_, err := tx.Exec(ctx, `
		INSERT INTO candidates (repo_id, entry_id, base_sha, head_sha, temporary, branch, workflows, target)
		SELECT repo_id, $2, $3, $4, $5, $6, $7, $8 FROM work_items WHERE id = $1`,
		e.WorkItemID, e.EntryID, base, pr.HeadSHA, "pit-tmp/"+id, fmt.Sprintf("pit/%d-%s", pr.Number, id[:12]), workflows, pr.BaseBranch)
	if err != nil {
		return fmt.Errorf("save a new test: %w", err)
	}
	return nil
}

// TestMade saves the merge commit.
func TestMade(ctx context.Context, tx pgx.Tx, id int64, sha string) error {
	_, err := tx.Exec(ctx, `UPDATE candidates SET merge_sha = $2 WHERE id = $1 AND merge_sha = ''`, id, sha)
	return err
}

// TestStarted saves that the test branch is there.
func TestStarted(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE candidates SET started_at = now() WHERE id = $1 AND started_at IS NULL`, id)
	return err
}

// TestPassed saves that all workflows passed. The test stays open.
func TestPassed(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE candidates SET passed_at = now() WHERE id = $1 AND passed_at IS NULL`, id)
	return err
}

// The results of a test that did not pass. All but the first one are also results of an entry.
const (
	Dropped  = "dropped" // It does not count any more. The pull request can still be in the queue.
	Conflict = "conflict"
	Fail     = "fail"
	Flaky    = "flaky"
	Error    = "error" // Nobody knows if the content is good.
)

// EndTest saves the result and asks for the end of the branches. The reason holds only words of Pit.
func EndTest(ctx context.Context, tx pgx.Tx, t *Test, result, reason, url string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE candidates SET ended_at = now(), result = $2, reason = $3, url = $4 WHERE id = $1 AND ended_at IS NULL`,
		t.ID, result, reason, url); err != nil {
		return fmt.Errorf("end test %d: %w", t.ID, err)
	}
	return Request(ctx, tx, t.WorkItemID, CleanUp)
}

// Errors counts the tests of an entry that ended with an error.
func Errors(ctx context.Context, tx pgx.Tx, entryID int64) (n int, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FROM candidates WHERE entry_id = $1 AND result = 'error'`, entryID).Scan(&n)
	return n, err
}

// Uncleaned returns the tests of a pull request that are over but can still have branches.
func (s *Store) Uncleaned(ctx context.Context, workItemID int64) ([]Test, error) {
	rows, err := s.pool.Query(ctx, selectTest+`
		WHERE c.ended_at IS NOT NULL AND NOT cleaned AND e.work_item_id = $1 ORDER BY c.id`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTest)
}

// Cleaned saves that the branches of a test are gone.
func (s *Store) Cleaned(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE candidates SET cleaned = true WHERE id = $1`, id)
	return err
}

// Queued is a pull request in the queue.
type Queued struct {
	EntryID, WorkItemID int64
	Repair              bool
	At                  time.Time // when it entered the queue
}

// Queue returns the pull requests in the queue of the repository of an item, in the order of arrival.
func Queue(ctx context.Context, tx pgx.Tx, workItemID int64) ([]Queued, error) {
	rows, err := tx.Query(ctx, `
		SELECT e.id, e.work_item_id, repair, e.created_at FROM queue_entries e JOIN work_items w ON w.id = e.work_item_id
		WHERE ended_at IS NULL AND w.repo_id = (SELECT repo_id FROM work_items WHERE id = $1) ORDER BY e.created_at, e.id`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Queued])
}

// ContinueQueue asks for work on everything that is in the queue or that left branches. It is meant for the start of the
// engine.
func (s *Store) ContinueQueue(ctx context.Context) error {
	return s.Locked(ctx, func(tx pgx.Tx) error {
		request := func(kind Kind) func(context.Context, pgx.Tx, int64) error {
			return func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestLater(ctx, tx, id, kind, 0) }
		}
		if err := forEach(ctx, tx, request(RunTest), `SELECT work_item_id FROM queue_entries WHERE ended_at IS NULL`); err != nil {
			return err
		}
		return forEach(ctx, tx, request(CleanUp), `
			SELECT work_item_id FROM candidates c JOIN queue_entries e ON e.id = entry_id WHERE c.ended_at IS NOT NULL AND NOT cleaned`)
	})
}
