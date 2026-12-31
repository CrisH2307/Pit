// Package comment keeps one comment of Pit on each issue and pull request.
//
// GitHub cannot write a comment "only if nothing changed". So a worker that lost its job can still write late.
// Pit repairs this: each run looks at what is really on GitHub, and each write is checked again later.
package comment

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// GitHub is the part of GitHub that this package uses. Comments returns only comments of the App itself.
type GitHub interface {
	Comments(ctx context.Context, number int) ([]github.Comment, error)
	CreateComment(ctx context.Context, number int, body string) error
	EditComment(ctx context.Context, id int64, body string) error
	DeleteComment(ctx context.Context, id int64) error
	React(ctx context.Context, id int64, content string) error
}

const (
	// writeTime is the lease time that must be left before a write. The runner also stops each job before its
	// lease ends.
	writeTime = 15 * time.Second
	// checkAfter is longer than a lease, so every worker that had the job before has stopped.
	checkAfter = store.Lease + 30*time.Second
	maxRounds  = 5
)

// Write makes the comment on GitHub show what the database knows. Without rules, there is no merge queue.
func Write(gh GitHub, db *store.Store, rules *policy.Queue) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		// Read these first, so that the comment shows the answer before the command gets its reaction.
		reactions, err := db.WaitingReactions(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		view, err := load(ctx, db, j.WorkItemID, rules)
		if err != nil {
			return nil, err
		}
		if view.State == domain.Gone {
			return func(pgx.Tx) error { return nil }, nil
		}
		wrote, higher, err := converge(ctx, gh, view, func() error {
			return db.BeforeWrite(ctx, j, writeTime, checkAfter)
		})
		if err != nil {
			return nil, err
		}
		if higher == 0 {
			if err := react(ctx, gh, db, reactions); err != nil {
				return nil, err
			}
		}
		return func(tx pgx.Tx) error {
			if higher > 0 {
				// Not higher+1. Two engines with separate databases would then raise the number forever.
				if err := store.Renumber(ctx, tx, j.WorkItemID, higher); err != nil {
					return err
				}
				return store.Request(ctx, tx, j.WorkItemID, store.Comment)
			}
			if view.IsPR && view.State == domain.Open {
				// A line that GitHub always refuses must not get new tries from the look that each write asks for.
				if err := store.RequestUnlessFailed(ctx, tx, j.WorkItemID, store.Box); err != nil {
					return err
				}
			}
			if wrote { // Count the wait from the end of the job.
				return store.RequestLater(ctx, tx, j.WorkItemID, store.Check, checkAfter)
			}
			return nil
		}, nil
	}
}

// react puts the waiting reactions on the commands. Each one is noted at once, so a stop in the middle repeats at most
// one, and GitHub ignores a second one that is the same.
func react(ctx context.Context, gh GitHub, db *store.Store, list []store.WaitingReaction) error {
	for _, r := range list {
		err := gh.React(ctx, r.CommentID, string(r.Reaction))
		var wait *github.Wait
		if errors.As(err, &wait) || ctx.Err() != nil {
			return err
		}
		// GitHub can refuse, for example because the command was deleted. The comment has the answer, so Pit gives up.
		if err := db.Reacted(ctx, r.CommentID); err != nil {
			return err
		}
	}
	return nil
}

// Check asks for another look at a comment. If all is well, that look writes nothing and the work ends. A comment
// job that stopped as failed stays stopped. Otherwise a comment that GitHub refuses would be tried forever.
func Check(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
	return func(tx pgx.Tx) error { return store.RequestUnlessFailed(ctx, tx, j.WorkItemID, store.Comment) }, nil
}

// converge looks at GitHub and repairs one thing, until a look finds nothing to repair. If GitHub shows a higher
// revision than the database, it writes nothing and returns that revision.
func converge(ctx context.Context, gh GitHub, v View, mayWrite func() error) (wrote bool, higher int, err error) {
	want := Text(v)
	created := false
	for range maxRounds {
		all, err := gh.Comments(ctx, v.Number)
		if err != nil {
			return wrote, 0, err
		}
		var mine []github.Comment // oldest first
		for _, c := range all {
			if item, revision := marker(c.Body); item == v.Number {
				mine = append(mine, c)
				higher = max(higher, revision)
			}
		}
		if higher > v.Seq {
			return wrote, higher, nil
		}

		var repair func() error
		switch {
		case len(mine) == 0 && (v.State != domain.Open && v.Answer == "" || created):
			// Pit does not start a comment on something that is closed, except to answer a command. And if GitHub does not show a new comment yet,
			// a second one would be wrong. The later check looks again.
		case len(mine) == 0:
			repair = func() error { created = true; return gh.CreateComment(ctx, v.Number, want) }
		case len(mine) > 1:
			repair = func() error { return gh.DeleteComment(ctx, mine[len(mine)-1].ID) }
		case mine[0].Body != want:
			repair = func() error { return gh.EditComment(ctx, mine[0].ID, want) }
		}
		if repair == nil {
			return wrote, 0, nil
		}
		if err := mayWrite(); err != nil {
			return wrote, 0, err
		}
		wrote = true
		// Not found means that somebody deleted the comment in this moment. The next round sees that.
		if err := repair(); err != nil && !(len(mine) > 0 && errors.Is(err, github.ErrNotFound)) {
			return wrote, 0, err
		}
	}
	return wrote, 0, fmt.Errorf("the comment on item %d keeps changing", v.Number)
}

var markerLine = regexp.MustCompile(`^<!-- pit item=(\d+) revision=(\d+) -->`)

// maxRevision is more than Pit can reach. A higher one was typed by a person.
const maxRevision = 1_000_000_000

// marker reads the hidden first line of a comment. The item is 0 if there is none.
func marker(body string) (item, revision int) {
	m := markerLine.FindStringSubmatch(body)
	if m == nil {
		return 0, 0
	}
	item, _ = strconv.Atoi(m[1])
	revision, err := strconv.Atoi(m[2])
	if err != nil || revision > maxRevision {
		revision = 0 // The text is then wrong and gets repaired.
	}
	return item, revision
}
