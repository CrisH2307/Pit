package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Proposal holds rules that the AI found in the README and in old issues. They count only after a person copied them
// into an issue and an approver accepted that.
type Proposal struct {
	ID     int64
	Input  string   // the texts for the AI. Empty until Pit has read them.
	Read   []string // the names of these texts
	Reason string   // why there are no rules
	Rules  []Rule
	Done   bool // Otherwise Pit still works on it. If there is a reason, it tries again later.
}

// Rule is one proposed rule, with the words that it comes from.
type Rule struct{ Text, Source, Quote string }

// Propose asks for new rules. An older proposal of the same issue does not count any more.
func Propose(ctx context.Context, tx pgx.Tx, workItemID int64) error {
	if _, err := tx.Exec(ctx, `INSERT INTO proposals (work_item_id) VALUES ($1)`, workItemID); err != nil {
		return fmt.Errorf("save a proposal for item %d: %w", workItemID, err)
	}
	return RequestLater(ctx, tx, workItemID, ProposeRules, 0) // An older job may be waiting for the next try.
}

// Proposal returns the newest proposal of an issue, or nil.
func (s *Store) Proposal(ctx context.Context, workItemID int64) (*Proposal, error) {
	var p Proposal
	var rules, sources, quotes []string
	err := s.pool.QueryRow(ctx, `
		SELECT id, input, read, reason, rules, sources, quotes, done_at IS NOT NULL
		FROM proposals WHERE work_item_id = $1 ORDER BY id DESC LIMIT 1`, workItemID).
		Scan(&p.ID, &p.Input, &p.Read, &p.Reason, &rules, &sources, &quotes, &p.Done)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the proposal of item %d: %w", workItemID, err)
	}
	for i := range rules {
		p.Rules = append(p.Rules, Rule{rules[i], sources[i], quotes[i]})
	}
	return &p, nil
}

// SaveProposal stores what is new in a proposal. It must run inside Finish.
func SaveProposal(ctx context.Context, tx pgx.Tx, p Proposal) error {
	rules, sources, quotes := []string{}, []string{}, []string{}
	for _, r := range p.Rules {
		rules, sources, quotes = append(rules, r.Text), append(sources, r.Source), append(quotes, r.Quote)
	}
	_, err := tx.Exec(ctx, `
		UPDATE proposals SET input = $2, read = coalesce($3::text[], '{}'), reason = $4, rules = $5, sources = $6, quotes = $7,
			done_at = CASE WHEN $8 THEN now() END
		WHERE id = $1`, p.ID, p.Input, p.Read, p.Reason, rules, sources, quotes, p.Done)
	if err != nil {
		return fmt.Errorf("save proposal %d: %w", p.ID, err)
	}
	return nil
}

// Closed is a closed issue of the same repository.
type Closed struct {
	Number int
	Author string
}

// ClosedIssues returns the closed issues, newest first. Those whose clauses became active are left out, because Pit
// knows their rules already.
func (s *Store) ClosedIssues(ctx context.Context, workItemID int64) ([]Closed, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT number, author
		FROM work_items w
		CROSS JOIN LATERAL (SELECT * FROM snapshots WHERE work_item_id = w.id ORDER BY seq DESC LIMIT 1) s
		WHERE repo_id = (SELECT repo_id FROM work_items WHERE id = $1) AND NOT is_pr AND state = 'closed'
			AND NOT EXISTS (SELECT FROM requirements WHERE work_item_id = w.id AND activated_at IS NOT NULL)
		ORDER BY number DESC`, workItemID)
	if err != nil {
		return nil, fmt.Errorf("read the closed issues: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Closed])
}
