package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
}

// SaveRequirement stores a new revision. If it says the same as the newest one, that one stays, and the result is
// false. It must run inside Finish.
func SaveRequirement(ctx context.Context, tx pgx.Tx, workItemID int64, r Requirement) (isNew bool, err error) {
	old, err := requirement(ctx, tx, workItemID)
	if err != nil || old != nil && old.says(r) {
		return false, err
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO requirements (work_item_id, revision, text_hash, by_ai, reason, again, questions, present)
		SELECT $1, coalesce(max(revision), 0) + 1, $2, $3, $4, $5, coalesce($6::text[], '{}'), coalesce($7::text[], '{}')
		FROM requirements WHERE work_item_id = $1
		RETURNING id`, workItemID, r.TextHash, r.ByAI, r.Reason, r.Again, r.Questions, r.Present).Scan(&id)
	if err == nil {
		_, err = tx.Exec(ctx, `
			INSERT INTO clauses (requirement_id, position, text)
			SELECT $1, position, text FROM unnest($2::text[]) WITH ORDINALITY AS c (text, position)`, id, r.Clauses)
	}
	if err != nil {
		return false, fmt.Errorf("save the clauses of item %d: %w", workItemID, err)
	}
	return true, nil
}

// says reports if two requirements have the same content.
func (r *Requirement) says(o Requirement) bool {
	return r.TextHash == o.TextHash && r.ByAI == o.ByAI && r.Reason == o.Reason && r.Again == o.Again &&
		slices.Equal(r.Questions, o.Questions) && slices.Equal(r.Present, o.Present) && slices.Equal(r.Clauses, o.Clauses)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// requirement returns the newest revision of an issue, or nil.
func requirement(ctx context.Context, q querier, workItemID int64) (*Requirement, error) {
	r := &Requirement{}
	err := q.QueryRow(ctx, `
		SELECT text_hash, by_ai, reason, again, questions, present,
			ARRAY(SELECT text FROM clauses WHERE requirement_id = r.id ORDER BY position)
		FROM requirements r WHERE work_item_id = $1 ORDER BY revision DESC LIMIT 1`, workItemID).
		Scan(&r.TextHash, &r.ByAI, &r.Reason, &r.Again, &r.Questions, &r.Present, &r.Clauses)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the requirement of item %d: %w", workItemID, err)
	}
	return r, nil
}

// Requirement returns the newest revision of an issue, or nil. Drafting reports if Pit reads this issue at all.
// It does not read issues whose text did not change since Pit's first scan.
func (s *Store) Requirement(ctx context.Context, workItemID int64) (r *Requirement, drafting bool, err error) {
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = 'draft')`,
		workItemID).Scan(&drafting); err != nil {
		return nil, false, err
	}
	r, err = requirement(ctx, s.pool, workItemID)
	return r, drafting, err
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
