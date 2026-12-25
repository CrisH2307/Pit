package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// clauseLock is any fixed number. Everything that changes clauses or asks for work on many items waits for each other,
// because approvals, merges and retirements decide with what the others change.
const clauseLock = 7_481_003

// LockClauses must come before any change of what counts. It holds until the transaction ends.
func LockClauses(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, clauseLock)
	return err
}

// CurrentRequirement returns the requirement that counts for an issue, or nil. Call LockClauses first.
func CurrentRequirement(ctx context.Context, tx pgx.Tx, workItemID int64) (*Requirement, error) {
	return requirement(ctx, tx, workItemID)
}

// Approve stores who approved a requirement and when they wrote the command. The caller must call ClausesChanged.
func Approve(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement, actor string, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE requirements SET approved_by = $2, approved_at = $3 WHERE id = $1`, r.ID, actor, at); err != nil {
		return fmt.Errorf("approve requirement %d: %w", r.ID, err)
	}
	return closeEarlier(ctx, tx, workItemID, r)
}

// OtherReplacement returns the issue whose approved requirement already replaces one of the same clauses, or 0.
func OtherReplacement(ctx context.Context, tx pgx.Tx, r *Requirement) (issue int, err error) {
	err = tx.QueryRow(ctx, `
		SELECT number FROM replacements mine
		JOIN replacements other USING (old_id, old_position)
		JOIN requirements o ON o.id = other.requirement_id
		JOIN work_items w ON w.id = o.work_item_id
		WHERE mine.requirement_id = $1 AND o.id <> $1 AND o.approved_at IS NOT NULL
			AND 'gone' <> (SELECT state FROM snapshots WHERE work_item_id = o.work_item_id ORDER BY seq DESC LIMIT 1)
			AND o.revision = (SELECT max(revision) FROM requirements WHERE work_item_id = o.work_item_id)
			AND o.work_item_id <> (SELECT work_item_id FROM requirements WHERE id = $1)
		ORDER BY number LIMIT 1`, r.ID).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return issue, err
}

// Activate makes the clauses of an approved requirement count, and retires the ones that they replace. It returns the
// issues that changed. The caller must call ClausesChanged for them.
func Activate(ctx context.Context, tx pgx.Tx, workItemID int64, r *Requirement) (changed []int64, err error) {
	if _, err := tx.Exec(ctx, `UPDATE requirements SET activated_at = now() WHERE id = $1`, r.ID); err != nil {
		return nil, fmt.Errorf("activate requirement %d: %w", r.ID, err)
	}
	var number int
	if err := tx.QueryRow(ctx, `SELECT number FROM work_items WHERE id = $1`, workItemID).Scan(&number); err != nil {
		return nil, err
	}
	changed = append(changed, workItemID)
	for _, c := range r.Replaces {
		issue, err := retire(ctx, tx, c, fmt.Sprintf("replaced by #%d", number))
		if err != nil {
			return nil, err
		}
		changed = append(changed, issue)
	}
	return changed, nil
}

// Retire ends an active clause of the same repository. It reports false if there is no such clause.
func Retire(ctx context.Context, tx pgx.Tx, workItemID int64, ref domain.ClauseRef, reason string) (bool, error) {
	c, err := ActiveClause(ctx, tx, workItemID, ref)
	if err != nil || c == nil {
		return false, err
	}
	issue, err := retire(ctx, tx, *c, storable(reason))
	if err != nil {
		return false, err
	}
	return true, ClausesChanged(ctx, tx, issue)
}

// retire returns the ID of the issue of the clause. Its comment must change.
func retire(ctx context.Context, tx pgx.Tx, c Clause, reason string) (issue int64, err error) {
	// A clause can have been retired since the approval. Then its first reason stays.
	if _, err := tx.Exec(ctx, `
		UPDATE clauses SET retired_at = now(), retired_reason = $3
		WHERE requirement_id = $1 AND position = $2 AND retired_at IS NULL`, c.RequirementID, c.Position, reason); err != nil {
		return 0, fmt.Errorf("retire clause %s: %w", c.ClauseRef, err)
	}
	err = tx.QueryRow(ctx, `SELECT work_item_id FROM requirements WHERE id = $1`, c.RequirementID).Scan(&issue)
	return issue, err
}

// ShowRequirement asks for new comments on an issue, on the issues that share a warning with it, and on the pull
// requests that name it. The pull requests of the others show a warning only if both issues were approved.
func ShowRequirement(ctx context.Context, tx pgx.Tx, issue int64) error {
	return show(ctx, tx, false, issue)
}

// ShowEverywhere also asks for new comments on the other issues that say with what they were compared, and on their pull
// requests, if an approver ever accepted one of these issues.
func ShowEverywhere(ctx context.Context, tx pgx.Tx, issues ...int64) error {
	return show(ctx, tx, true, issues...)
}

// ClausesChanged must be called when other clauses count now. Call it once at the end with all issues.
func ClausesChanged(ctx context.Context, tx pgx.Tx, issues ...int64) error {
	if err := RequestComparison(ctx, tx, issues...); err != nil {
		return err
	}
	return ShowEverywhere(ctx, tx, issues...)
}

func show(ctx context.Context, tx pgx.Tx, everywhere bool, issues ...int64) error {
	comment := func(ctx context.Context, tx pgx.Tx, id int64) error { return Request(ctx, tx, id, Comment) }
	return forEach(ctx, tx, comment, `
		WITH approved AS (
			SELECT DISTINCT w.repo_id FROM requirements r JOIN work_items w ON w.id = r.work_item_id
			WHERE w.id = ANY($1) AND r.approved_at IS NOT NULL),
		near AS (
			SELECT unnest($1::bigint[]) AS id UNION
			SELECT two_item FROM warnings WHERE one_item = ANY($1) UNION
			SELECT one_item FROM warnings WHERE two_item = ANY($1)),
		others AS (
			SELECT o.work_item_id FROM current_requirements o WHERE $2 AND o.in_use AND (o.activated_at IS NULL OR o.not_compared <> '')
				AND o.repo_id IN (SELECT repo_id FROM approved))
		SELECT id FROM near UNION SELECT work_item_id FROM others UNION
		SELECT l.work_item_id FROM links l JOIN work_items pr ON pr.id = l.work_item_id
		JOIN work_items w ON w.repo_id = pr.repo_id AND w.number = l.issue
		WHERE w.id = ANY($1) OR w.id IN (SELECT id FROM near) AND w.repo_id IN (SELECT repo_id FROM approved)
			OR w.id IN (SELECT work_item_id FROM others)`, issues, everywhere)
}

// ShowPullsOf asks for new comments on all pull requests that name an approved requirement or the issues of these clauses.
// They can wait for a comparison that failed. A draft delays nobody.
func ShowPullsOf(ctx context.Context, tx pgx.Tx, r *Requirement, left []Clause) error {
	if !r.Approved {
		return nil
	}
	ids := []int64{r.ID}
	for _, c := range left {
		ids = append(ids, c.RequirementID)
	}
	comment := func(ctx context.Context, tx pgx.Tx, id int64) error { return Request(ctx, tx, id, Comment) }
	return forEach(ctx, tx, comment, `
		SELECT DISTINCT l.work_item_id FROM requirements r JOIN work_items w ON w.id = r.work_item_id
		JOIN work_items pr ON pr.repo_id = w.repo_id JOIN links l ON l.work_item_id = pr.id AND l.issue = w.number
		WHERE r.id = ANY($1)`, ids)
}

func saveLinks(ctx context.Context, tx pgx.Tx, workItemID int64, issues []int) error {
	_, err := tx.Exec(ctx, `DELETE FROM links WHERE work_item_id = $1 AND NOT issue = ANY(coalesce($2::int[], '{}'))`, workItemID, issues)
	if err == nil {
		_, err = tx.Exec(ctx, `
			INSERT INTO links (work_item_id, issue) SELECT $1, unnest($2::int[]) ON CONFLICT DO NOTHING`, workItemID, issues)
	}
	if err != nil {
		return fmt.Errorf("save the links of item %d: %w", workItemID, err)
	}
	return nil
}

// Landed is called once, when Pit first sees that a pull request was merged. If this was into the target branch,
// the requirements that it names become active if an approver accepted their current text before that. Now holds what GitHub says about these issues after the
// merge. If Pit itself merged this commit, FinishLanding makes the requirements active, and only the ones that the
// approver saw. It must run inside Finish.
func Landed(ctx context.Context, tx pgx.Tx, workItemID int64, pr domain.Item, now map[int]domain.Item) error {
	if err := LockClauses(ctx, tx); err != nil {
		return err
	}
	seen, byPit, err := landedByPit(ctx, tx, workItemID, pr.HeadSHA)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		UPDATE links l SET landed_at = $3 FROM work_items pr JOIN repos r ON r.id = pr.repo_id
		WHERE pr.id = $1 AND l.work_item_id = pr.id AND r.target_branch = $2 AND $2 <> '' AND (NOT $4 OR issue = ANY(coalesce($5::int[], '{}')))
		RETURNING issue, (SELECT id FROM work_items w WHERE w.repo_id = pr.repo_id AND w.number = issue)`, workItemID, pr.BaseBranch, pr.MergedAt, byPit, seen)
	if err != nil {
		return err
	}
	type link struct {
		Number int
		ID     *int64
	}
	links, err := pgx.CollectRows(rows, pgx.RowToStructByPos[link])
	if err != nil || byPit {
		return err
	}
	var changed []int64
	for _, l := range links {
		current, read := now[l.Number]
		if l.ID == nil || !read || current.State == domain.Gone {
			continue
		}
		r, err := requirement(ctx, tx, *l.ID)
		if err != nil {
			return err
		}
		if r == nil || r.Active || !r.Approved {
			continue
		}
		var late bool // Pit can see the approval first, although the merge was earlier.
		if err := tx.QueryRow(ctx, `SELECT approved_at > $2 FROM requirements WHERE id = $1`, r.ID, pr.MergedAt).Scan(&late); err != nil {
			return err
		} else if late {
			continue
		}
		if same, err := SameText(ctx, tx, *l.ID, r, &current); err != nil {
			return err
		} else if !same {
			continue
		}
		more, err := Activate(ctx, tx, *l.ID, r)
		if err != nil {
			return err
		}
		changed = append(changed, more...)
	}
	if changed == nil {
		return nil
	}
	return ClausesChanged(ctx, tx, changed...)
}

// SameText reports if the issue still has the text that a requirement came from. It uses the newest snapshot. If
// now is given, it is newer than the snapshot.
func SameText(ctx context.Context, q querier, workItemID int64, r *Requirement, now *domain.Item) (bool, error) {
	var title, body, html string
	err := q.QueryRow(ctx, `SELECT title, body, html FROM snapshots WHERE work_item_id = $1 ORDER BY seq DESC LIMIT 1`, workItemID).
		Scan(&title, &body, &html)
	// GitHub can show the same text a little differently later. That is no edit, see SaveItem.
	if now != nil && (now.Title != title || now.Body != body) {
		title, html = now.Title, now.HTML
	}
	return err == nil && r.TextHash == domain.TextHash(title, html), err
}

// LandedPR returns the newest pull request that names an issue and was already merged into the target branch, or 0.
func LandedPR(ctx context.Context, tx pgx.Tx, issue int64) (number int, at time.Time, err error) {
	err = tx.QueryRow(ctx, `
		SELECT pr.number, landed_at FROM links l JOIN work_items pr ON pr.id = l.work_item_id
		JOIN work_items w ON w.repo_id = pr.repo_id AND w.number = l.issue
		WHERE w.id = $1 AND landed_at IS NOT NULL ORDER BY landed_at DESC LIMIT 1`, issue).Scan(&number, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, at, nil
	}
	return number, at, err
}

// Link is an issue that a pull request names.
type Link struct {
	Issue       int
	itemID      int64 // of the issue, if it is known
	Landed      bool
	Known       bool // Pit knows an issue with this number.
	Requirement *Requirement
	SameText    bool      // The requirement is about the current text of the issue.
	Warnings    []Warning // Only if an approver accepted the requirement. Otherwise a draft could fill pull requests with warnings.
}

// Links returns what a pull request names, by number.
func (s *Store) Links(ctx context.Context, workItemID int64) ([]Link, error) {
	return links(ctx, s.pool, workItemID)
}

func links(ctx context.Context, q querier, workItemID int64) ([]Link, error) {
	rows, err := q.Query(ctx, `
		SELECT issue, landed_at IS NOT NULL, (
			SELECT w.id FROM work_items w WHERE w.repo_id = pr.repo_id AND w.number = issue AND NOT coalesce(
				(SELECT is_pr FROM snapshots s WHERE s.work_item_id = w.id ORDER BY seq DESC LIMIT 1), true))
		FROM links l JOIN work_items pr ON pr.id = l.work_item_id WHERE pr.id = $1 ORDER BY issue`, workItemID)
	if err != nil {
		return nil, err
	}
	var list []Link
	var ids []*int64
	var l Link
	var id *int64
	if _, err := pgx.ForEachRow(rows, []any{&l.Issue, &l.Landed, &id}, func() error {
		list, ids = append(list, l), append(ids, id)
		return nil
	}); err != nil {
		return nil, err
	}
	for i := range list {
		if ids[i] == nil {
			continue
		}
		l := &list[i]
		l.Known, l.itemID = true, *ids[i]
		if l.Requirement, err = requirement(ctx, q, *ids[i]); err != nil {
			return nil, err
		}
		if l.Requirement != nil {
			if l.SameText, err = SameText(ctx, q, *ids[i], l.Requirement, nil); err != nil {
				return nil, err
			}
			if l.Requirement.Approved {
				if l.Warnings, err = warnings(ctx, q, *ids[i]); err != nil {
					return nil, err
				}
			}
		}
	}
	return list, nil
}
