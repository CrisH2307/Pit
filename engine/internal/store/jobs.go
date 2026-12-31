package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kind says what a job does.
type Kind string

const (
	Refresh Kind = "refresh" // read the item from GitHub
	Comment Kind = "comment" // bring Pit's comment up to date
	Check   Kind = "check"   // look at the comment again some time after a write
	Box     Kind = "box"     // bring Pit's line in the checks box of a pull request up to date

	RunCommands Kind = "command" // run the waiting commands of the item
	Draft       Kind = "draft"   // read the clauses out of an issue
	Compare     Kind = "compare" // look for clashes between the clauses of an issue and those of other issues

	ProposeRules Kind = "propose" // find rules in the README and in old issues

	ReadFiles Kind = "files" // read which files a pull request changes, for the queue
	RunTest   Kind = "test"  // test a pull request that is in the queue
	CleanUp   Kind = "clean" // delete the branches of old tests of a pull request
)

// Lease is how long a worker owns a job. After that, another worker may take it.
const Lease = 60 * time.Second

// MaxAttempts is the number of failures in a row before a job stops as failed.
const MaxAttempts = 8

// ErrStale means that the job no longer belongs to this claim. The caller must drop its result.
var ErrStale = errors.New("the job no longer belongs to this worker")

// Job is one claim. Token proves which claim it is.
type Job struct {
	ID         int64
	WorkItemID int64
	Kind       Kind
	Token      int64
	Attempts   int
}

// Request asks for work on an item. Requests for the same item and kind are combined.
// It runs in the caller's transaction, so the request is saved together with its reason.
func Request(ctx context.Context, tx pgx.Tx, workItemID int64, kind Kind) error {
	// A pending job keeps its place in the queue and its start time, because it may be waiting for a rate limit.
	// It also keeps its failures. Otherwise a poll every minute would keep a broken job alive forever.
	// A running job stays with its worker. Finish then sees that wanted_rev has grown.
	_, err := tx.Exec(ctx, `
		INSERT INTO jobs (work_item_id, kind) VALUES ($1, $2)
		ON CONFLICT (work_item_id, kind) DO UPDATE SET
			wanted_rev   = jobs.wanted_rev + 1,
			attempts     = CASE WHEN jobs.state = 'failed' THEN 0 ELSE jobs.attempts END,
			state        = CASE WHEN jobs.state = 'running' THEN 'running' ELSE 'pending' END,
			requested_at = CASE WHEN jobs.state = 'pending' THEN jobs.requested_at ELSE now() END,
			run_after    = CASE WHEN jobs.state = 'pending' THEN jobs.run_after ELSE now() END`,
		workItemID, kind)
	if err != nil {
		return fmt.Errorf("request %s for item %d: %w", kind, workItemID, err)
	}
	return nil
}

// RequestLater asks for work after a wait. A second request moves the start, it does not add a job.
func RequestLater(ctx context.Context, tx pgx.Tx, workItemID int64, kind Kind, wait time.Duration) error {
	if err := Request(ctx, tx, workItemID, kind); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE jobs SET run_after = now() + $3 WHERE work_item_id = $1 AND kind = $2 AND state = 'pending'`,
		workItemID, kind, wait)
	return err
}

// Repeat asks for the same work again after a wait. If there is a newer request already, it changes nothing, so
// the newer one does not have to wait. It must run inside Finish.
func Repeat(ctx context.Context, tx pgx.Tx, j *Job, wait time.Duration) error {
	var done bool
	if err := tx.QueryRow(ctx, `SELECT state = 'done' FROM jobs WHERE id = $1`, j.ID).Scan(&done); err != nil || !done {
		return err
	}
	return RequestLater(ctx, tx, j.WorkItemID, j.Kind, wait)
}

// RequestUnlessFailed asks for work, but does not give a failed job a new start.
func RequestUnlessFailed(ctx context.Context, tx pgx.Tx, workItemID int64, kind Kind) error {
	var failed bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = $2 AND state = 'failed')`,
		workItemID, kind).Scan(&failed)
	if err != nil || failed {
		return err
	}
	return Request(ctx, tx, workItemID, kind)
}

// BeforeWrite must be called just before a job changes something outside the database. It returns ErrStale if
// the job does not belong to this claim for the given time. It also requests a check for later, so the check
// happens even if the worker stops right after the write.
func (s *Store) BeforeWrite(ctx context.Context, j *Job, during, checkAfter time.Duration) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT FROM jobs
				WHERE id = $1 AND token = $2 AND state = 'running' AND lease_until > now() + $3)`,
			j.ID, j.Token, during).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrStale
		}
		return RequestLater(ctx, tx, j.WorkItemID, Check, checkAfter)
	})
}

// Claim takes the job of the given kinds that has waited longest. It returns nil if there is nothing to do.
// All times come from the database, so a wrong clock on this computer does no harm.
func (s *Store) Claim(ctx context.Context, kinds ...Kind) (*Job, error) {
	// An expired lease counts as a failed attempt. Otherwise a job that crashes the engine would run forever.
	rows, err := s.pool.Query(ctx, `
		UPDATE jobs SET state = 'failed', lease_until = NULL, attempts = attempts + 1,
			last_error = 'the worker stopped before it finished'
		WHERE id IN (
			SELECT id FROM jobs
			WHERE state = 'running' AND lease_until < now() AND attempts + 1 >= $1
			FOR UPDATE SKIP LOCKED)
		RETURNING id`, MaxAttempts)
	if err != nil {
		return nil, fmt.Errorf("stop broken jobs: %w", err)
	}
	stopped, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("stop broken jobs: %w", err)
	}
	for _, id := range stopped {
		s.log.Error("job stopped after too many crashes", "job", id)
	}
	var j Job
	err = s.pool.QueryRow(ctx, `
		WITH next AS (
			SELECT id FROM jobs
			WHERE kind = ANY($2)
			  AND (state = 'pending' AND run_after <= now() OR state = 'running' AND lease_until < now())
			ORDER BY requested_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		UPDATE jobs SET
			attempts    = attempts + CASE WHEN state = 'running' THEN 1 ELSE 0 END,
			state       = 'running',
			token       = token + 1,
			claimed_rev = wanted_rev,
			lease_until = now() + $1
		FROM next WHERE jobs.id = next.id
		RETURNING jobs.id, work_item_id, kind, token, attempts`, Lease, kinds).
		Scan(&j.ID, &j.WorkItemID, &j.Kind, &j.Token, &j.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim a job: %w", err)
	}
	return &j, nil
}

// Finish saves the result of a job and completes it, in one transaction. If another worker has taken the
// job, it returns ErrStale and saves nothing. If new requests came in during the work, the job runs again.
func (s *Store) Finish(ctx context.Context, j *Job, save func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Saves come one after another. Each one can ask for work on many items, and two at once could block each other.
		if err := LockClauses(ctx, tx); err != nil {
			return err
		}
		// This also locks the row, so nobody can claim the job before the commit.
		if err := change(ctx, tx, j, `
			done_rev = claimed_rev, attempts = 0, last_error = '', run_after = now(),
			state = CASE WHEN wanted_rev > claimed_rev THEN 'pending' ELSE 'done' END`); err != nil {
			return err
		}
		return save(tx)
	})
}

// Postpone returns a job to the queue without counting a failure, for example at a rate limit.
func (s *Store) Postpone(ctx context.Context, j *Job, wait time.Duration) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return change(ctx, tx, j, `state = 'pending', run_after = now() + $3`, wait)
	})
}

// Fail records a failed attempt. The job runs again after a growing wait, or stops after MaxAttempts.
func (s *Store) Fail(ctx context.Context, j *Job, cause error) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return change(ctx, tx, j, `
			attempts = attempts + 1, last_error = $3, run_after = now() + $4,
			state = CASE WHEN attempts + 1 >= $5 THEN 'failed' ELSE 'pending' END`,
			storable(cause.Error()), backoff(j.Attempts), MaxAttempts)
	})
	if err == nil && j.Attempts+1 >= MaxAttempts {
		s.log.Error("job stopped after too many failures", "job", j.ID, "kind", j.Kind, "error", cause)
	}
	return err
}

// storable makes any text safe for Postgres, which rejects broken UTF-8 and the zero character.
func storable(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s[:min(len(s), 1000)], "?"), "\x00", "?")
}

// RetryFailed gives every failed job a new start. It is meant for the start of the engine and once per hour.
func (s *Store) RetryFailed(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE jobs SET state = 'pending', attempts = 0, run_after = now() WHERE state = 'failed'`)
	if err != nil {
		return 0, fmt.Errorf("retry failed jobs: %w", err)
	}
	return tag.RowsAffected(), nil
}

// change ends a claim. It is the only place that checks the fencing token.
func change(ctx context.Context, tx pgx.Tx, j *Job, set string, args ...any) error {
	tag, err := tx.Exec(ctx,
		`UPDATE jobs SET lease_until = NULL, `+set+` WHERE id = $1 AND token = $2 AND state = 'running'`,
		append([]any{j.ID, j.Token}, args...)...)
	if err != nil {
		return fmt.Errorf("save job %d: %w", j.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	return nil
}

// backoff is the wait after a failure: 10 seconds, then double each time. The last one is about 11 minutes.
func backoff(earlier int) time.Duration {
	return 10 * time.Second << min(earlier, MaxAttempts-2)
}
