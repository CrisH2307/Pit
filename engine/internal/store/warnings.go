package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Comparison says how far Pit has compared the clauses of an issue with the clauses of other issues that count.
type Comparison struct {
	Requirement *Requirement // whose clauses are compared, or nil if there is nothing to compare
	Author      string       // of the issue
	Done        int          // how many clauses of other issues were compared
	Unsure      bool         // A part of an AI answer was not usable.
	Left        []Clause     // the clauses that were not compared yet, newest first
	Reason      string       // why the last try failed, or empty
}

// Comparison returns what Pit has compared for an issue.
func (s *Store) Comparison(ctx context.Context, workItemID int64) (c Comparison, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT not_compared, (SELECT author FROM snapshots WHERE work_item_id = $1 ORDER BY seq DESC LIMIT 1)
		FROM current_requirements r WHERE work_item_id = $1 AND in_use
			AND EXISTS (SELECT FROM clauses WHERE requirement_id = r.id AND retired_at IS NULL)`, workItemID)
	if err != nil {
		return c, err
	}
	inUse := false
	if _, err := pgx.ForEachRow(rows, []any{&c.Reason, &c.Author}, func() error { inUse = true; return nil }); err != nil || !inUse {
		return c, err
	}
	if c.Requirement, err = requirement(ctx, s.pool, workItemID); err != nil {
		return c, err
	}
	// Two approved issues need only one comparison. The other one can have done it already.
	rows, err = s.pool.Query(ctx, `
		SELECT o.number, o.position, o.text, o.requirement_id, mine.complete, NOT EXISTS (
			SELECT FROM current_clauses m WHERE m.work_item_id = $1 AND NOT EXISTS (
				SELECT FROM comparisons WHERE requirement_id = o.requirement_id AND old_id = $2 AND old_position = m.position))
		FROM current_clauses o
		LEFT JOIN comparisons mine ON mine.requirement_id = $2 AND old_id = o.requirement_id AND old_position = o.position
		WHERE o.repo_id = (SELECT repo_id FROM work_items WHERE id = $1) AND o.work_item_id <> $1 AND o.counts
			AND NOT EXISTS (SELECT FROM replacements p
				WHERE p.requirement_id = $2 AND p.old_id = o.requirement_id AND p.old_position = o.position)
		ORDER BY o.requirement_id DESC, o.position`, workItemID, c.Requirement.ID)
	if err != nil {
		return c, err
	}
	var o Clause
	var complete *bool
	var byOther bool
	_, err = pgx.ForEachRow(rows, []any{&o.Issue, &o.Position, &o.Text, &o.RequirementID, &complete, &byOther}, func() error {
		if complete == nil && !byOther {
			c.Left = append(c.Left, o)
			return nil
		}
		c.Done++
		c.Unsure = c.Unsure || complete != nil && !*complete
		return nil
	})
	return c, err
}

// Clash is what the AI found. Both quotes are parts of the clauses.
type Clash struct {
	Position           int // of the new clause
	Old                Clause
	NewQuote, OldQuote string
	Why                string
}

// SaveComparison stores the result for a group of old clauses. It reports false if the issue has other clauses now.
// It must run inside Finish.
func SaveComparison(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement, group []Clause, clashes []Clash, complete bool) (bool, error) {
	if ok, err := setReason(ctx, tx, workItemID, r, ""); err != nil || !ok {
		return false, err
	}
	for _, old := range group {
		if _, err := tx.Exec(ctx, `
			INSERT INTO comparisons VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, r.ID, old.RequirementID, old.Position, complete); err != nil {
			return false, fmt.Errorf("save a comparison: %w", err)
		}
	}
	if r.Approved { // The other issues can still say that they were not compared with this one.
		comment := func(ctx context.Context, tx pgx.Tx, id int64) error { return Request(ctx, tx, id, Comment) }
		if err := forEach(ctx, tx, comment, `
			SELECT o.work_item_id FROM comparisons c JOIN current_requirements o ON o.id = old_id
			WHERE requirement_id = $1 AND o.counts`, r.ID); err != nil {
			return false, err
		}
	}
	for _, c := range clashes {
		if err := saveWarning(ctx, tx, workItemID, r, c); err != nil {
			return false, fmt.Errorf("save a warning: %w", err)
		}
	}
	return true, nil
}

// NotCompared stores why a comparison failed.
func NotCompared(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement, reason string) (bool, error) {
	return setReason(ctx, tx, workItemID, r, reason)
}

func setReason(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement, reason string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE requirements SET not_compared = $3
		WHERE id = $2 AND id = (SELECT id FROM current_requirements WHERE work_item_id = $1)`, workItemID, r.ID, reason)
	return err == nil && tag.RowsAffected() == 1, err
}

// side is one of the two clauses of a warning.
type side struct {
	item        int64
	text, quote string
}

func saveWarning(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement, c Clash) error {
	one, two := side{workItemID, r.Clauses[c.Position-1], c.NewQuote}, side{0, c.Old.Text, c.OldQuote}
	if err := tx.QueryRow(ctx, `SELECT work_item_id FROM requirements WHERE id = $1`, c.Old.RequirementID).Scan(&two.item); err != nil {
		return err
	}
	mine := "one"
	if one.item > two.item {
		one, two, mine = two, one, "two"
	}
	args := []any{one.item, one.text, one.quote, two.item, two.text, two.quote, storable(c.Why)}
	// The same words had this warning before.
	tag, err := tx.Exec(ctx, `
		UPDATE warnings SET closed_at = NULL WHERE one_item = $1 AND one_text = $2 AND two_item = $3 AND two_text = $4`,
		one.item, one.text, two.item, two.text)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	// The clause of this issue was reworded, and the clash is still there. The warning keeps its number.
	tag, err = tx.Exec(ctx, fmt.Sprintf(`
		UPDATE warnings SET one_text = $2, one_quote = $3, two_text = $5, two_quote = $6, why = $7
		WHERE id = (
			SELECT min(id) FROM warnings
			WHERE one_item = $1 AND two_item = $4 AND closed_at IS NULL AND %s
				AND %s_text NOT IN (SELECT text FROM current_clauses WHERE work_item_id = %s_item))`,
		map[string]string{"one": "two_text = $5", "two": "one_text = $2"}[mine], mine, mine), args...)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO warnings (one_item, one_text, one_quote, two_item, two_text, two_quote, why)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, args...)
	return err
}

// Warning is a possible clash between a clause of an issue and a clause of another issue that counts.
type Warning struct {
	Number int64
	Mine   domain.ClauseRef // The position is 0 if the words of this clause are not there any more.
	Text   string
	Other  Clause
	Why    string
}

// Warnings returns the open warnings of an issue, and those of an earlier text that nobody has approved away. It does
// not return a warning if the clause of the other issue does not count.
func (s *Store) Warnings(ctx context.Context, workItemID int64) ([]Warning, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (v.id) v.id, r.number, coalesce(m.position, 0), my_text, o.number, o.position, o.text, o.requirement_id, why
		FROM (
			SELECT id, why, closed_at, one_text AS my_text, two_item AS other, two_text AS other_text FROM warnings WHERE one_item = $1
			UNION ALL
			SELECT id, why, closed_at, two_text, one_item, one_text FROM warnings WHERE two_item = $1) v
		JOIN current_requirements r ON r.work_item_id = $1 AND (r.in_use OR r.reason <> '')
		JOIN current_clauses o ON o.work_item_id = other AND o.text = other_text AND o.counts
		LEFT JOIN current_clauses m ON m.work_item_id = $1 AND m.text = my_text
		WHERE (m.position IS NOT NULL OR closed_at IS NULL AND r.approved_at IS NULL)
			AND NOT EXISTS (SELECT FROM replacements p WHERE
				p.requirement_id = r.id AND p.old_id = o.requirement_id AND p.old_position = o.position OR
				p.requirement_id = o.requirement_id AND p.old_id = r.id AND p.old_position = m.position)
		ORDER BY v.id, m.position, o.position`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (w Warning, err error) {
		err = row.Scan(&w.Number, &w.Mine.Issue, &w.Mine.Position, &w.Text,
			&w.Other.Issue, &w.Other.Position, &w.Other.Text, &w.Other.RequirementID, &w.Why)
		return w, err
	})
}

// closeEarlier ends the warnings whose words are not in the text that an approver accepts now.
func closeEarlier(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement) error {
	_, err := tx.Exec(ctx, `
		UPDATE warnings SET closed_at = now()
		WHERE closed_at IS NULL AND (one_item = $1 AND one_text <> ALL($2) OR two_item = $1 AND two_text <> ALL($2))`,
		workItemID, r.Clauses)
	return err
}

// RequestComparison asks for a comparison of an issue. If its clauses count for others, the open drafts need a
// comparison with them too. A job that has nothing to compare ends at once.
func RequestComparison(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	compare := func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestLater(ctx, tx, id, Compare, 0) }
	return forEach(ctx, tx, compare, `
		SELECT work_item_id FROM current_requirements WHERE work_item_id = $1 AND in_use UNION
		SELECT d.work_item_id FROM current_requirements d JOIN current_requirements mine ON mine.repo_id = d.repo_id
		WHERE mine.work_item_id = $1 AND mine.counts AND d.in_use AND NOT d.counts`, workItemID)
}

// CompareAgain asks for a comparison of each issue. It is meant for the start of the engine, because a changed setting
// or a new version of Pit can be what was missing.
func (s *Store) CompareAgain(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		compare := func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestLater(ctx, tx, id, Compare, 0) }
		return forEach(ctx, tx, compare, `SELECT work_item_id FROM current_requirements WHERE in_use`)
	})
}
