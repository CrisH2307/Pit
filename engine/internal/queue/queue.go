package queue

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// State is what the queue says about an open pull request.
type State struct {
	Since   time.Time   // when an approver queued it. Zero: it is not in the queue.
	Left    string      // why it is not in the queue any more: a result of an entry, or empty
	Reason  string      // more about that, in Pit's own words
	URL     string      // the run that decided
	Test    *store.Test // Nil: it waits for its turn.
	Missing []string    // what somebody must repair
	Waiting []string    // what Pit still does
	Accept  []string    // what an approver must accept
	Code    string      // for the command. Empty if something is missing, if Pit is not ready, or if it is in the queue.

	Item  domain.Item // what these facts are about
	entry int64
}

// Look compares a pull request with the rules, as the database knows them now. If it is in the queue and something is
// different from what the approver saw, it leaves the queue. Call LockClauses first.
func Look(ctx context.Context, tx pgx.Tx, workItemID int64, q *policy.Queue) (*State, error) {
	c, err := store.ReadCandidate(ctx, tx, workItemID)
	if err != nil {
		return nil, err
	}
	if !c.IsPR {
		return nil, nil
	}
	e, err := store.LastEntry(ctx, tx, workItemID)
	if err != nil {
		return nil, err
	}
	now, missing, waiting := check(c, q)
	s := &State{Missing: missing, Waiting: waiting, Accept: show(now.Accept), Item: c.Item}
	if size(s.Accept) > maxAccept { // Nobody can accept what the comment does not show.
		s.Accept, missing = nil, append(missing, "The list of what an approver must accept is too long for a comment.")
		s.Missing = missing
	}
	if e != nil && e.Result == "" {
		var seen facts
		if err := json.Unmarshal([]byte(e.Facts), &seen); err != nil {
			return nil, fmt.Errorf("read queue entry %d: %w", e.ID, err)
		}
		if c.State == domain.Open && len(missing) == 0 && seen.covers(now) {
			s.Since, s.entry = e.At, e.ID
			t, err := store.OpenTest(ctx, tx, workItemID)
			if err == nil && t != nil && t.EntryID == e.ID {
				s.Test = t
			}
			return s, err
		}
		if err := store.EndEntry(ctx, tx, e.ID, store.EntryChanged, "", ""); err != nil {
			return nil, err
		}
		e.Result, e.Reason, e.URL = store.EntryChanged, "", ""
	}
	if c.State != domain.Open {
		return nil, nil
	}
	if e != nil {
		s.Left, s.Reason, s.URL = e.Result, e.Reason, e.URL
	}
	if c.Pull == nil {
		if err := store.RequestFiles(ctx, tx, workItemID); err != nil {
			return nil, err
		}
	}
	if len(missing)+len(waiting) > 0 {
		return s, nil
	}
	text, err := json.Marshal(now)
	if err != nil {
		return nil, err
	}
	s.Code, err = store.QueueCode(ctx, tx, workItemID, string(text))
	return s, err
}

// GitHub reads a pull request.
type GitHub interface {
	Item(ctx context.Context, number int) (domain.Item, error)
	Files(ctx context.Context, number int, at domain.Head) (github.Files, error)
}

// ReadFiles saves which files a pull request changes, and its text if the first scan did not read it. It has its own
// job, so that a list that GitHub cannot give does not stop the comment.
func ReadFiles(gh GitHub, db *store.Store) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		snap, err := db.Snapshot(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		if snap.State != domain.Open {
			return func(pgx.Tx) error { return nil }, nil
		}
		html, unread := "", snap.HTML == "" && snap.Body != "" // It can also be a text that shows nothing.
		if unread {
			now, err := gh.Item(ctx, snap.Number)
			if err != nil {
				return nil, err
			}
			if now.Body != snap.Body {
				return nil, &github.Wait{For: 30 * time.Second, Reason: "the pull request changed"}
			}
			html = now.HTML
		}
		f, err := gh.Files(ctx, snap.Number, snap.Head)
		if err != nil {
			return nil, err
		}
		return func(tx pgx.Tx) error {
			if unread {
				if newest, err := store.SaveHTML(ctx, tx, j.WorkItemID, snap.Seq, html); err != nil || !newest {
					return err
				}
			}
			p := store.Pull{Head: snap.Head, Fork: f.Fork, Files: f.Names, Complete: f.Complete}
			if err := store.SavePull(ctx, tx, j.WorkItemID, p); err != nil {
				return err
			}
			return store.Request(ctx, tx, j.WorkItemID, store.Comment)
		}, nil
	}
}

const (
	queueForm = "Copy the command from this comment. Its code stands for the commit and for everything that the comment shows."
	holdForm  = "Write `/pit hold <reason>` on a pull request that is in the queue."
	maxReason = 500
)

// Commands is what an approver can write. Without a queue in the policy file, the commands say so.
func Commands(q *policy.Queue) map[string]command.Func {
	known := map[string]command.Func{"queue": enter(q, false), "ack": enter(q, true), "hold": hold(q)}
	if q == nil {
		for name := range known {
			known[name] = func(context.Context, pgx.Tx, command.Call) (string, error) {
				return "The queue is off, because the policy file has no `queue`.", nil
			}
		}
	}
	return known
}

// enter puts a pull request into the queue. With accept, the approver also accepts what is missing.
func enter(q *policy.Queue, accept bool) command.Func {
	return func(ctx context.Context, tx pgx.Tx, c command.Call) (string, error) {
		code, reason, _ := strings.Cut(c.Args, " ")
		switch {
		case !c.Now.IsPR:
			return "Only a pull request can be in the queue.", nil
		case c.Now.State != domain.Open:
			return "Nothing was queued, because this pull request is not open.", nil
		case code == "" || accept == (reason == ""):
			return "Nothing was queued. " + queueForm, nil
		case len(reason) > maxReason:
			return fmt.Sprintf("Nothing was queued, because the reason is longer than %d bytes.", maxReason), nil
		}
		if err := store.LockClauses(ctx, tx); err != nil {
			return "", err
		}
		s, err := Look(ctx, tx, c.WorkItemID, q)
		if err != nil {
			return "", err
		}
		switch {
		case s == nil || s.Item.Head != c.Now.Head || s.Item.Body != c.Now.Body && !slices.Equal(domain.Links(s.Item.HTML), domain.Links(c.Now.HTML)):
			return "Nothing was queued, because the pull request changed a moment ago. Look at it again when this comment shows the new commit.", nil
		case s.entry != 0:
			return "This pull request is in the queue already.", nil
		case len(s.Missing) > 0:
			return "Nothing was queued, because something is missing. See the list in this comment.", nil
		case len(s.Waiting) > 0:
			return "Nothing was queued, because Pit is not ready. See the list in this comment.", nil
		case !strings.EqualFold(code, s.Code):
			return "Nothing was queued, because this is not the newest code. Something changed, so read this comment again.", nil
		case len(s.Accept) > 0 && !accept:
			return "Nothing was queued, because an approver must accept the list in this comment. Use the command with `ack`.", nil
		}
		if err := store.Enqueue(ctx, tx, c.WorkItemID, s.Code, c.Actor, reason); err != nil {
			return "", err
		}
		return fmt.Sprintf("Queued the commit `%.7s`.", s.Item.HeadSHA), nil
	}
}

func hold(q *policy.Queue) command.Func {
	return func(ctx context.Context, tx pgx.Tx, c command.Call) (string, error) {
		switch {
		case c.Args == "":
			return "Nothing was done. " + holdForm, nil
		case len(c.Args) > maxReason:
			return fmt.Sprintf("Nothing was done, because the reason is longer than %d bytes.", maxReason), nil
		}
		if err := store.LockClauses(ctx, tx); err != nil {
			return "", err
		}
		s, err := Look(ctx, tx, c.WorkItemID, q)
		if err != nil {
			return "", err
		}
		if s == nil || s.entry == 0 {
			return "This pull request is not in the queue.", nil
		}
		return "Took this pull request out of the queue.", store.EndEntry(ctx, tx, s.entry, store.EntryHeld, c.Actor, c.Args)
	}
}
