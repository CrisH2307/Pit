package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// openWithHead selects the open pull requests of the same repository whose newest commit is $2. Pit leaves those
// without a comment job alone, because they are older than its first scan.
const openWithHead = `
	SELECT w.id FROM work_items w
	CROSS JOIN LATERAL (SELECT is_pr, state, head_sha FROM snapshots WHERE work_item_id = w.id ORDER BY seq DESC LIMIT 1) s
	WHERE w.repo_id = (SELECT repo_id FROM work_items WHERE id = $1) AND is_pr AND state = 'open' AND head_sha = $2 AND $2 <> ''
		AND EXISTS (SELECT FROM jobs WHERE work_item_id = w.id AND kind = 'comment')
	ORDER BY w.number`

// FirstWithHead reports if a pull request is the one whose line its newest commit shows. A line belongs to a commit, so
// two open pull requests with the same commit share it. If both wrote it, they would never stop.
func (s *Store) FirstWithHead(ctx context.Context, workItemID int64, sha string) (first bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT coalesce((`+openWithHead+` LIMIT 1) = $1, false)`, workItemID, sha).Scan(&first)
	return first, err
}

// RequestBoxes asks for the line of each open pull request with this commit, because one that closed can leave the line
// to another. A line that GitHub always refuses gets no new tries here. Otherwise the look after each write would try
// it forever.
func RequestBoxes(ctx context.Context, tx pgx.Tx, workItemID int64, sha string) error {
	box := func(ctx context.Context, tx pgx.Tx, id int64) error { return RequestUnlessFailed(ctx, tx, id, Box) }
	return forEach(ctx, tx, box, openWithHead, workItemID, sha)
}
