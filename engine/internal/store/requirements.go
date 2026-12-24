package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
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

// SaveRequirement stores a new revision. It must run inside Finish.
func SaveRequirement(ctx context.Context, tx pgx.Tx, workItemID int64, r Requirement) error {
	var id int64
	err := tx.QueryRow(ctx, `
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
		return fmt.Errorf("save the clauses of item %d: %w", workItemID, err)
	}
	return nil
}

// Requirement returns the newest revision of an issue, or nil. Drafting reports if Pit reads this issue at all.
// It does not read issues whose text is older than Pit's first scan.
func (s *Store) Requirement(ctx context.Context, workItemID int64) (r *Requirement, drafting bool, err error) {
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM jobs WHERE work_item_id = $1 AND kind = 'draft')`,
		workItemID).Scan(&drafting); err != nil {
		return nil, false, err
	}
	r = &Requirement{}
	err = s.pool.QueryRow(ctx, `
		SELECT text_hash, by_ai, reason, again, questions, present,
			ARRAY(SELECT text FROM clauses WHERE requirement_id = r.id ORDER BY position)
		FROM requirements r WHERE work_item_id = $1 ORDER BY revision DESC LIMIT 1`, workItemID).
		Scan(&r.TextHash, &r.ByAI, &r.Reason, &r.Again, &r.Questions, &r.Present, &r.Clauses)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, drafting, nil
	}
	return r, drafting, err
}

// DraftAgain asks for a new draft of each open issue that has no clauses. It is meant for the start of the engine,
// because a changed setting can be what was missing.
func (s *Store) DraftAgain(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT work_item_id FROM (
				SELECT DISTINCT ON (work_item_id) work_item_id, reason FROM requirements ORDER BY work_item_id, revision DESC
			) newest
			WHERE reason <> '' AND 'open' = (
				SELECT state FROM snapshots s WHERE s.work_item_id = newest.work_item_id ORDER BY seq DESC LIMIT 1)
			ORDER BY work_item_id`)
		if err != nil {
			return err
		}
		items, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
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
