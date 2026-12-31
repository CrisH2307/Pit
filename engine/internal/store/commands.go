package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Command is a comment that starts with /pit, as Pit first read it.
type Command struct {
	CommentID int64
	Item      int // number of the issue or pull request
	Actor     string
	Body      string
	Created   time.Time
	Edited    bool // The text may not be the actor's own, so it must not run.
}

// saveCommands stores the new commands as waiting. A command that is already known changes nothing.
func saveCommands(ctx context.Context, tx pgx.Tx, repoID int64, from time.Time, list []Command) error {
	for _, c := range list {
		if c.Created.Before(from) {
			continue // It is from before Pit's first scan.
		}
		id, err := workItem(ctx, tx, repoID, c.Item)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO commands (comment_id, work_item_id, actor, body, created_at, edited)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT DO NOTHING`, c.CommentID, id, c.Actor, c.Body, c.Created, c.Edited)
		if err != nil {
			return fmt.Errorf("save command %d: %w", c.CommentID, err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		// The item can be so new that Pit has no snapshot of it yet.
		for _, kind := range []Kind{Refresh, RunCommands} {
			if err := Request(ctx, tx, id, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

// WaitingCommands returns the commands of an item that did not run yet, oldest first.
func (s *Store) WaitingCommands(ctx context.Context, workItemID int64) ([]Command, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT comment_id, number, actor, body, created_at, edited
		FROM commands c JOIN work_items w ON w.id = c.work_item_id
		WHERE work_item_id = $1 AND outcome IS NULL ORDER BY comment_id`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Command])
}

// Reaction is a small picture that Pit puts on a command. The value is GitHub's name for it.
type Reaction string

const (
	ThumbsUp Reaction = "+1"
	Confused Reaction = "confused"
)

// AnswerCommand completes a command. An empty answer means that Pit ignores it, and then there is no reaction.
// It must run inside Finish, in the same transaction as the effect of the command.
func AnswerCommand(ctx context.Context, tx pgx.Tx, commentID int64, answer string, reaction Reaction) error {
	tag, err := tx.Exec(ctx, `
		UPDATE commands SET outcome = CASE WHEN $2 = '' THEN 'ignored' ELSE 'answered' END, answer = $2, ran_at = now(),
			reaction = NULLIF($3, '')
		WHERE comment_id = $1 AND outcome IS NULL`, commentID, answer, string(reaction))
	if err == nil && tag.RowsAffected() == 0 {
		err = errors.New("it already ran")
	}
	if err != nil {
		return fmt.Errorf("answer command %d: %w", commentID, err)
	}
	return nil
}

// WaitingReaction is a reaction that Pit did not put on its command yet.
type WaitingReaction struct {
	CommentID int64
	Reaction  Reaction
}

// WaitingReactions returns what Pit still has to put on the commands of an item, oldest first. After 10 minutes Pit
// gives up. Otherwise a long outage of the reactions alone would use up the writes that the comments need.
func (s *Store) WaitingReactions(ctx context.Context, workItemID int64) ([]WaitingReaction, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT comment_id, reaction FROM commands
		WHERE work_item_id = $1 AND reaction IS NOT NULL AND ran_at > now() - interval '10 minutes'
		ORDER BY comment_id`, workItemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[WaitingReaction])
}

// Reacted notes that a command needs no reaction any more.
func (s *Store) Reacted(ctx context.Context, commentID int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE commands SET reaction = NULL WHERE comment_id = $1`, commentID)
	return err
}

// EarlierCommand reports if a command in the repository of an item is not from after the given time and did not run yet.
// Pit saves the commands of one round together, but runs them in any order. A command that failed three times does not
// count, so it cannot hold up the queue for long.
func EarlierCommand(ctx context.Context, tx pgx.Tx, workItemID int64, at time.Time) (found bool, err error) {
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM commands c
			JOIN work_items w ON w.id = c.work_item_id
			JOIN jobs j ON j.work_item_id = c.work_item_id AND j.kind = $3
			WHERE outcome IS NULL AND c.created_at <= $2 AND j.state IN ('pending', 'running') AND j.attempts < 3
			  AND w.repo_id = (SELECT repo_id FROM work_items WHERE id = $1))`, workItemID, at, RunCommands).Scan(&found)
	return found, err
}

// LastAnswer returns the newest answer, or nothing.
func (s *Store) LastAnswer(ctx context.Context, workItemID int64) (answer string, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT answer FROM commands WHERE work_item_id = $1 AND outcome = 'answered'
		ORDER BY ran_at DESC, comment_id DESC LIMIT 1`, workItemID).Scan(&answer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return answer, err
}
