package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Comparison says how far Pit has compared the clauses of an issue with the clauses of other issues that count.
type Comparison struct {
	Requirement *Requirement // whose clauses are compared, or nil if there is nothing to compare
	Author      string       // of the issue
	Done        int          // how many clauses of other issues were compared
	Unsure      bool         // A part of an AI answer was not usable or had no room for more.
	Left        []Clause     // the clauses that were not compared yet, newest first
	Waiting     bool         // Pit will compare more.
	Reason      string       // why the last try failed, or empty
}

// Comparison returns what Pit has compared for an issue.
func (s *Store) Comparison(ctx context.Context, workItemID int64) (c Comparison, err error) {
	return comparison(ctx, s.pool, workItemID)
}

func comparison(ctx context.Context, q querier, workItemID int64) (c Comparison, err error) {
	rows, err := q.Query(ctx, `
		SELECT not_compared, EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = 'compare' AND state <> 'done'), (SELECT author FROM snapshots WHERE work_item_id = $1 ORDER BY seq DESC LIMIT 1)
		FROM current_requirements r WHERE work_item_id = $1 AND in_use
			AND EXISTS (SELECT FROM clauses WHERE requirement_id = r.id AND retired_at IS NULL)`, workItemID)
	if err != nil {
		return c, err
	}
	inUse := false
	if _, err := pgx.ForEachRow(rows, []any{&c.Reason, &c.Waiting, &c.Author}, func() error { inUse = true; return nil }); err != nil || !inUse {
		return c, err
	}
	if c.Requirement, err = requirement(ctx, q, workItemID); err != nil {
		return c, err
	}
	// Two approved issues need only one comparison. The other one can have done it already. It leaves out the clauses
	// that it replaces.
	rows, err = q.Query(ctx, `
		SELECT o.number, o.position, o.text, o.requirement_id, coalesce(mine.complete, theirs.complete)
		FROM current_clauses o
		LEFT JOIN comparisons mine ON mine.requirement_id = $2 AND old_id = o.requirement_id AND old_position = o.position
		CROSS JOIN LATERAL (
			SELECT count(*) AS clauses, CASE WHEN bool_and(done.complete IS NOT NULL) THEN bool_and(done.complete) END AS complete
			FROM current_clauses m
			LEFT JOIN comparisons done ON done.requirement_id = o.requirement_id AND old_id = $2 AND old_position = m.position
			WHERE m.work_item_id = $1 AND NOT EXISTS (SELECT FROM replacements p
				WHERE p.requirement_id = o.requirement_id AND p.old_id = $2 AND p.old_position = m.position)) theirs
		WHERE o.repo_id = (SELECT repo_id FROM work_items WHERE id = $1) AND o.work_item_id <> $1 AND o.counts
			AND theirs.clauses > 0 AND NOT EXISTS (SELECT FROM replacements p
				WHERE p.requirement_id = $2 AND p.old_id = o.requirement_id AND p.old_position = o.position)
		ORDER BY o.requirement_id DESC, o.position`, workItemID, c.Requirement.ID)
	if err != nil {
		return c, err
	}
	var o Clause
	var complete *bool
	_, err = pgx.ForEachRow(rows, []any{&o.Issue, &o.Position, &o.Text, &o.RequirementID, &complete}, func() error {
		if complete == nil {
			c.Left = append(c.Left, o)
			return nil
		}
		c.Done++
		c.Unsure = c.Unsure || !*complete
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
	mine, other := "one", "two"
	if one.item > two.item {
		one, two, mine, other = two, one, "two", "one"
	}
	// If only one clause of this issue was changed since an earlier warning, this is the same clash in other words. Its
	// warning takes the place of the earlier one. In other cases both stay. Otherwise a new clause could hide the clash of an old one.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE warnings SET closed_at = now()
		WHERE id = (
			SELECT min(w.id) FROM warnings w
			CROSS JOIN LATERAL (
				SELECT ARRAY(SELECT text FROM clauses WHERE requirement_id = r.id) AS texts FROM requirements r
				WHERE work_item_id = %[1]s_item AND EXISTS (SELECT FROM clauses WHERE requirement_id = r.id AND text = %[1]s_text)
				ORDER BY revision DESC LIMIT 1) old
			WHERE one_item = $1 AND two_item = $2 AND closed_at IS NULL AND %[2]s_text = $3 AND %[1]s_text <> ALL($4) AND $5 <> ALL(old.texts)
				AND 1 = (SELECT count(*) FROM unnest(old.texts) t WHERE t <> ALL($4))
				AND 1 = (SELECT count(*) FROM unnest($4::text[]) t WHERE t <> ALL(old.texts)))`, mine, other),
		one.item, two.item, c.Old.Text, r.Clauses, r.Clauses[c.Position-1]); err != nil {
		return err
	}
	// The same words had this warning before.
	tag, err := tx.Exec(ctx, `
		UPDATE warnings SET closed_at = NULL WHERE one_item = $1 AND one_text = $2 AND two_item = $3 AND two_text = $4`,
		one.item, one.text, two.item, two.text)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO warnings (one_item, one_text, one_quote, two_item, two_text, two_quote, why)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		one.item, one.text, one.quote, two.item, two.text, two.quote, storable(c.Why))
	return err
}

// Warning is a possible clash between a clause of an issue and a clause of another issue that counts.
type Warning struct {
	Number int64
	Mine   domain.ClauseRef // The position is 0 if the words of this clause are not there any more.
	Text   string
	Other  Clause
	Why    string

	Dismissed bool
}

// Warnings returns the open and the dismissed warnings of an issue, and the open ones of an earlier text that nobody has
// approved away. It does not return a warning if the clause of the other issue does not count.
func (s *Store) Warnings(ctx context.Context, workItemID int64) ([]Warning, error) {
	return warnings(ctx, s.pool, workItemID)
}

func warnings(ctx context.Context, q querier, workItemID int64) ([]Warning, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT ON (v.id) v.id, r.number, coalesce(m.position, 0), my_text, o.number, o.position, o.text, o.requirement_id, why, dismissed
		FROM (
			SELECT id, why, closed_at, dismissed_at IS NOT NULL AS dismissed, one_text AS my_text, two_item AS other, two_text AS other_text FROM warnings WHERE one_item = $1
			UNION ALL
			SELECT id, why, closed_at, dismissed_at IS NOT NULL, two_text, one_item, one_text FROM warnings WHERE two_item = $1) v
		JOIN current_requirements r ON r.work_item_id = $1 AND (r.in_use OR r.reason <> '')
		JOIN current_clauses o ON o.work_item_id = other AND o.text = other_text AND o.counts
		LEFT JOIN current_clauses m ON m.work_item_id = $1 AND m.text = my_text
		WHERE (m.position IS NOT NULL OR closed_at IS NULL AND NOT dismissed AND r.approved_at IS NULL)
			AND NOT EXISTS (SELECT FROM replacements p WHERE
				p.requirement_id = r.id AND p.old_id = o.requirement_id AND p.old_position = o.position OR
				p.requirement_id = o.requirement_id AND p.old_id = r.id AND p.old_position = m.position)
		ORDER BY v.id, m.position, o.position`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (w Warning, err error) {
		err = row.Scan(&w.Number, &w.Mine.Issue, &w.Mine.Position, &w.Text,
			&w.Other.Issue, &w.Other.Position, &w.Other.Text, &w.Other.RequirementID, &w.Why, &w.Dismissed)
		return w, err
	})
}

// Dismiss stores that an approver does not see a problem in a warning. The answer is false if no comment
// in the repository shows this warning as open, because the approver cannot have read it. A second reason changes nothing.
func Dismiss(ctx context.Context, tx pgx.Tx, workItemID, number int64, actor, reason string) (bool, error) {
	var one, two int64
	err := tx.QueryRow(ctx, `
		SELECT one_item, two_item FROM warnings WHERE id = $2 AND one_item IN (
			SELECT id FROM work_items WHERE repo_id = (SELECT repo_id FROM work_items WHERE id = $1))`, workItemID, number).Scan(&one, &two)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	open := false
	for _, issue := range []int64{one, two} {
		if err == nil && !open {
			var list []Warning
			list, err = warnings(ctx, tx, issue)
			open = slices.ContainsFunc(list, func(w Warning) bool { return w.Number == number && !w.Dismissed })
		}
	}
	if err == nil && open {
		_, err = tx.Exec(ctx, `
			UPDATE warnings SET dismissed_at = now(), dismissed_by = $2, dismissed_reason = $3 WHERE id = $1`,
			number, actor, storable(reason))
	}
	if err != nil {
		return false, fmt.Errorf("dismiss warning %d: %w", number, err)
	}
	if !open {
		return false, nil
	}
	return true, show(ctx, tx, false, one, two)
}

// closeEarlier ends the warnings whose words are not in the text that an approver accepts now.
func closeEarlier(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement) error {
	_, err := tx.Exec(ctx, `
		UPDATE warnings SET closed_at = now()
		WHERE closed_at IS NULL AND (one_item = $1 AND one_text <> ALL($2) OR two_item = $1 AND two_text <> ALL($2))`,
		workItemID, r.Clauses)
	return err
}

// openAgain opens the closed warnings of an issue whose words are back. The comment shows them again, so a later edit
// must not make them disappear by chance.
func openAgain(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE warnings SET closed_at = NULL
		WHERE closed_at IS NOT NULL AND (one_item = $1 OR two_item = $1)
			AND EXISTS (SELECT FROM current_clauses WHERE work_item_id = one_item AND text = one_text)
			AND EXISTS (SELECT FROM current_clauses WHERE work_item_id = two_item AND text = two_text)`, workItemID)
	return err
}

// RequestComparison asks for a comparison of some issues. If their clauses count for others, the open drafts need a
// comparison with them too. A job that has nothing to compare ends at once.
func RequestComparison(ctx context.Context, tx pgx.Tx, issues ...int64) error {
	compare := func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestLater(ctx, tx, id, Compare, 0) }
	return forEach(ctx, tx, compare, `
		SELECT work_item_id FROM current_requirements WHERE work_item_id = ANY($1) AND in_use UNION
		SELECT d.work_item_id FROM current_requirements d JOIN current_requirements mine ON mine.repo_id = d.repo_id
		WHERE mine.work_item_id = ANY($1) AND mine.counts AND d.in_use AND NOT d.counts`, issues)
}

// CompareAgain asks for a comparison of each issue. It is meant for the start of the engine, because a changed setting
// or a new version of Pit can be what was missing.
func (s *Store) CompareAgain(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		compare := func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestLater(ctx, tx, id, Compare, 0) }
		return forEach(ctx, tx, compare, `SELECT work_item_id FROM current_requirements WHERE in_use`)
	})
}
