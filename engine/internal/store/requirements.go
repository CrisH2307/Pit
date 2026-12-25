package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Requirement is what Pit read out of one text of an issue. It has clauses or a reason why there are none.
type Requirement struct {
	TextHash  string
	ByAI      bool // Otherwise a person wrote the clauses.
	Reason    string
	Again     bool // Pit tries this text again later.
	Questions []string
	Present   []string // the fields that the AI found
	Clauses   []string
	Replaces  []Clause // these retire when the clauses of this requirement become active

	// The store sets the rest.
	ID       int64
	Code     string // what an approver writes. Empty if there are no clauses.
	Approved bool
	Active   bool
	Retired  []int // the positions of the clauses that do not count any more
}

// Clause is one clause of any issue.
type Clause struct {
	domain.ClauseRef
	Text          string
	RequirementID int64
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// requirement returns the requirement that counts for an issue, or nil. This is the active one, or else the newest.
func requirement(ctx context.Context, q querier, workItemID int64) (*Requirement, error) {
	return loadRequirement(ctx, q, `work_item_id = $1 ORDER BY activated_at IS NOT NULL DESC, revision DESC LIMIT 1`, workItemID)
}

func loadRequirement(ctx context.Context, q querier, where string, id int64) (*Requirement, error) {
	r := &Requirement{}
	err := q.QueryRow(ctx, `
		SELECT id, text_hash, by_ai, reason, again, questions, present, coalesce(code, ''),
			approved_at IS NOT NULL, activated_at IS NOT NULL,
			ARRAY(SELECT text FROM clauses WHERE requirement_id = r.id ORDER BY position),
			ARRAY(SELECT position FROM clauses WHERE requirement_id = r.id AND retired_at IS NOT NULL ORDER BY position)
		FROM requirements r WHERE `+where, id).
		Scan(&r.ID, &r.TextHash, &r.ByAI, &r.Reason, &r.Again, &r.Questions, &r.Present, &r.Code,
			&r.Approved, &r.Active, &r.Clauses, &r.Retired)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read a requirement of %d: %w", id, err)
	}
	rows, err := q.Query(ctx, `
		SELECT number, position, text, c.requirement_id
		FROM replacements p
		JOIN clauses c ON c.requirement_id = old_id AND c.position = old_position
		JOIN requirements o ON o.id = old_id
		JOIN work_items w ON w.id = o.work_item_id
		WHERE p.requirement_id = $1 ORDER BY number, position`, r.ID)
	if err != nil {
		return nil, err
	}
	r.Replaces, err = pgx.CollectRows(rows, scanClause)
	return r, err
}

func scanClause(row pgx.CollectableRow) (c Clause, err error) {
	err = row.Scan(&c.Issue, &c.Position, &c.Text, &c.RequirementID)
	return c, err
}

// Requirement returns the requirement that counts for an issue, or nil. Drafting reports if Pit reads this issue at
// all. It does not read issues whose text did not change since Pit's first scan.
func (s *Store) Requirement(ctx context.Context, workItemID int64) (r *Requirement, drafting bool, err error) {
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = 'draft')`,
		workItemID).Scan(&drafting); err != nil {
		return nil, false, err
	}
	r, err = requirement(ctx, s.pool, workItemID)
	return r, drafting, err
}

// SaveRequirement stores a new revision. If it says the same as the newest one, that one stays, together with its
// code and its approval, and the result is false. The same holds if the text has an approval already, or if the text
// is not the newest one any more. It must run inside Finish.
func SaveRequirement(ctx context.Context, tx pgx.Tx, workItemID int64, r Requirement) (isNew bool, err error) {
	if err := LockClauses(ctx, tx); err != nil {
		return false, err
	}
	if same, err := SameText(ctx, tx, workItemID, &r, nil); err != nil || !same {
		return false, err
	}
	old, err := requirement(ctx, tx, workItemID)
	if err != nil || old != nil && (old.Active || old.Approves(r.TextHash) || old.says(r)) {
		return false, err
	}
	var code *string
	if r.Reason == "" {
		c := strings.ToLower(rand.Text()[:8])
		code = &c
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO requirements (work_item_id, revision, text_hash, by_ai, reason, again, questions, present, code)
		SELECT $1, coalesce(max(revision), 0) + 1, $2, $3, $4, $5, coalesce($6::text[], '{}'), coalesce($7::text[], '{}'), $8
		FROM requirements WHERE work_item_id = $1
		RETURNING id`, workItemID, r.TextHash, r.ByAI, r.Reason, r.Again, r.Questions, r.Present, code).Scan(&r.ID)
	if err == nil {
		_, err = tx.Exec(ctx, `
			INSERT INTO clauses (requirement_id, position, text)
			SELECT $1, position, text FROM unnest($2::text[]) WITH ORDINALITY AS c (text, position)`, r.ID, r.Clauses)
	}
	for _, c := range r.Replaces {
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO replacements VALUES ($1, $2, $3)`, r.ID, c.RequirementID, c.Position)
		}
	}
	if err == nil {
		err = openAgain(ctx, tx, workItemID)
	}
	if err != nil {
		return false, fmt.Errorf("save the clauses of item %d: %w", workItemID, err)
	}
	return true, nil
}

// Counts reports if there is a clause at a position and nobody has retired it.
func (r *Requirement) Counts(position int) bool {
	return position >= 1 && position <= len(r.Clauses) && !slices.Contains(r.Retired, position)
}

// Approves reports if an approver accepted this text. Then a new draft cannot change what they accepted.
func (r *Requirement) Approves(textHash string) bool { return r.Approved && r.TextHash == textHash }

// says reports if two requirements have the same content.
func (r *Requirement) says(o Requirement) bool {
	return r.TextHash == o.TextHash && r.ByAI == o.ByAI && r.Reason == o.Reason && r.Again == o.Again &&
		slices.Equal(r.Questions, o.Questions) && slices.Equal(r.Present, o.Present) &&
		slices.Equal(r.Clauses, o.Clauses) && slices.Equal(r.Replaces, o.Replaces)
}

// ActiveClause returns a clause of the same repository, or nil if it is not active.
func (s *Store) ActiveClause(ctx context.Context, workItemID int64, ref domain.ClauseRef) (*Clause, error) {
	return ActiveClause(ctx, s.pool, workItemID, ref)
}

// ActiveClause does the same inside a transaction.
func ActiveClause(ctx context.Context, q querier, workItemID int64, ref domain.ClauseRef) (*Clause, error) {
	rows, err := q.Query(ctx, `
		SELECT number, position, text, requirement_id
		FROM clauses c JOIN requirements r ON r.id = c.requirement_id JOIN work_items w ON w.id = r.work_item_id
		WHERE repo_id = (SELECT repo_id FROM work_items WHERE id = $1) AND number = $2 AND position = $3
			AND activated_at IS NOT NULL AND retired_at IS NULL`, workItemID, ref.Issue, ref.Position)
	if err != nil {
		return nil, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanClause)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

// DraftAgain asks for a new draft of each open issue that has no clauses for its current text. It is meant for the
// start of the engine, because a changed setting or a new version of Pit can be what was missing.
func (s *Store) DraftAgain(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT s.work_item_id, title, html, coalesce(text_hash, ''), coalesce(reason, '')
			FROM (SELECT DISTINCT ON (work_item_id) * FROM snapshots ORDER BY work_item_id, seq DESC) s
			JOIN jobs j ON j.work_item_id = s.work_item_id AND j.kind = 'draft'
			LEFT JOIN (SELECT DISTINCT ON (work_item_id) * FROM requirements ORDER BY work_item_id, revision DESC) r
				ON r.work_item_id = s.work_item_id
			WHERE s.state = 'open' ORDER BY s.work_item_id`)
		if err != nil {
			return err
		}
		var items []int64
		var id int64
		var title, html, hash, reason string
		if _, err := pgx.ForEachRow(rows, []any{&id, &title, &html, &hash, &reason}, func() error {
			if reason != "" || hash != domain.TextHash(title, html) {
				items = append(items, id)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, id := range items {
			if err := RequestLater(ctx, tx, id, Draft, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

// forEach does something for every item that a query returns. The order is fixed.
func forEach(ctx context.Context, tx pgx.Tx, do func(context.Context, pgx.Tx, int64) error, query string, args ...any) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	slices.Sort(items)
	for _, id := range slices.Compact(items) {
		if err := do(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}
