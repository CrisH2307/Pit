package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Call describes one planned call to the AI. The first three fields say what is asked and how. The same question
// is not paid twice. After a change of the settings it is a new question.
type Call struct {
	Settings, PromptVersion, InputHash string

	Model      string
	WorkItemID int64
	ByApprover bool  // The call uses the budget of the approvers.
	Compare    bool  // It compares clauses or proposes rules. Otherwise it drafts them.
	Cost       int64 // the highest possible cost, in millionths of a US dollar
}

// The limits that do not depend on the budget.
const (
	callsPerInput = 2 // The second one is for a bad answer or a crash. A comparison or a proposal gets two new ones each day.
	textsPerDay   = 5 // for one issue

	// Comparisons for one issue. A stranger could change their issue again and again.
	comparesPerDay       = 20
	othersComparesPerDay = 3
)

// TooExpensive is the reason if one call can cost more than the budget for a day. A shorter question can be possible.
const TooExpensive = "one analysis of this text can cost more than the AI budget for a day"

// Reservation says if a call may start. Exactly one of ID, Output and Reason is set.
type Reservation struct {
	ID     int64         // The call may start. It must end with EndCall.
	Output string        // The answer is already known.
	Reason string        // The call may not start.
	Again  time.Duration // When it makes sense to ask again. Zero means never for this text.
}

// aiLock is any fixed number. It makes reservations wait for each other, so that two of them cannot use the same
// money.
const aiLock = 7_481_002

// ReserveCall takes the highest possible cost of a call from the budget before the call starts. At most a tenth
// of the monthly budget is used per day (UTC), and at most half of that for texts of people who are not approvers.
func (s *Store) ReserveCall(ctx context.Context, c Call, monthly int64) (r Reservation, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, aiLock); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			SELECT output FROM analyses
			WHERE input_hash = $1 AND settings = $2 AND prompt_version = $3 AND state = 'done' LIMIT 1`,
			c.InputHash, c.Settings, c.PromptVersion).Scan(&r.Output)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		var calls int
		var last string
		var running bool
		if err := tx.QueryRow(ctx, `
			SELECT count(*), coalesce((array_agg(reason ORDER BY id DESC))[1], ''),
				coalesce(bool_or(state = 'running' AND created_at > now() - interval '2 minutes'), false)
			FROM analyses
			WHERE input_hash = $1 AND settings = $2 AND prompt_version = $3 AND state <> 'refused'
				AND (NOT $4 OR created_at >= date_trunc('day', now(), 'UTC'))`,
			c.InputHash, c.Settings, c.PromptVersion, c.Compare).Scan(&calls, &last, &running); err != nil {
			return err
		}
		if calls >= callsPerInput {
			switch r.Reason = last; {
			case running: // an earlier call for the same text, perhaps of another issue
				r.Reason, r.Again = "the analysis of this text is still running", time.Minute
			case last == "":
				r.Reason = "Pit stopped during the analysis"
			}
			if c.Compare && r.Again == 0 {
				return tx.QueryRow(ctx, `SELECT date_trunc('day', now(), 'UTC') + interval '24 hours' - now()`).Scan(&r.Again)
			}
			return nil
		}

		var month, day, others int64
		var texts, compares int
		var tomorrow time.Duration
		// Refused calls have the cost 0.
		if err := tx.QueryRow(ctx, `
			WITH today AS (SELECT date_trunc('day', now(), 'UTC') AS start)
			SELECT coalesce(sum(coalesce(cost, reserved)), 0)::bigint,
				coalesce(sum(coalesce(cost, reserved)) FILTER (WHERE created_at >= start), 0)::bigint,
				coalesce(sum(coalesce(cost, reserved)) FILTER (WHERE created_at >= start AND NOT by_approver), 0)::bigint,
				count(DISTINCT input_hash) FILTER (
					WHERE created_at >= start AND work_item_id = $1 AND input_hash <> $2 AND state <> 'refused' AND NOT compare),
				count(*) FILTER (WHERE created_at >= start AND work_item_id = $1 AND state <> 'refused' AND compare),
				(SELECT start + interval '24 hours' - now() FROM today)
			FROM analyses, today WHERE created_at >= date_trunc('month', now(), 'UTC')`, c.WorkItemID, c.InputHash).
			Scan(&month, &day, &others, &texts, &compares, &tomorrow); err != nil {
			return err
		}
		perDay := monthly / 10
		mine := perDay // what this author may use per day
		mayCompare := comparesPerDay
		if !c.ByApprover {
			mine, mayCompare = perDay/2, othersComparesPerDay
		}
		r.Again = tomorrow
		switch {
		case c.Cost > mine:
			r.Reason, r.Again = TooExpensive, 0
		case month+c.Cost > monthly:
			r.Reason = "the AI budget for this month is used up"
		case day+c.Cost > perDay:
			r.Reason = "the AI budget for today is used up"
		case !c.ByApprover && others+c.Cost > mine:
			r.Reason = "the AI budget for people who are not approvers is used up for today"
		case c.Compare && compares >= mayCompare:
			r.Reason = "this issue was compared too often today"
		case !c.Compare && texts >= textsPerDay:
			r.Reason = "this text changed too often today"
		default:
			r.Again = 0
			return tx.QueryRow(ctx, `
				INSERT INTO analyses (work_item_id, settings, model, prompt_version, input_hash, by_approver, reserved, compare)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
				c.WorkItemID, c.Settings, c.Model, c.PromptVersion, c.InputHash, c.ByApprover, c.Cost, c.Compare).Scan(&r.ID)
		}
		return nil
	})
	if err != nil {
		return Reservation{}, fmt.Errorf("reserve an AI call: %w", err)
	}
	return r, nil
}

// CallResult is how a call ended. Exactly one of Output and Reason is set.
type CallResult struct {
	Output     string
	Reason     string
	Refused    bool   // The server did no work. The call costs nothing and does not count.
	AnsweredBy string // the model that the server named
	Cost       *int64 // Nil: not known, so the reserved cost counts.
}

// EndCall saves the result of a call.
func (s *Store) EndCall(ctx context.Context, id int64, r CallResult) error {
	state := "done"
	switch {
	case r.Refused:
		state, r.Cost = "refused", new(int64)
	case r.Reason != "":
		state = "not_run"
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE analyses SET state = $2, output = $3, reason = $4, answered_by = $5, cost = $6
		WHERE id = $1 AND state = 'running'`, id, state, r.Output, r.Reason, r.AnsweredBy, r.Cost)
	if err == nil && tag.RowsAffected() == 0 {
		err = errors.New("it is not running")
	}
	if err != nil {
		return fmt.Errorf("save AI call %d: %w", id, err)
	}
	return nil
}
