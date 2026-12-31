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
	Since   time.Time    // when an approver queued it. Zero: it is not in the queue.
	Left    string       // why it is not in the queue any more: a result of an entry, or empty
	Reason  string       // more about that, in Pit's own words
	URL     string       // the run that decided
	Test    *store.Test  // Nil: it waits for its turn.
	Pause   *store.Pause // Nil: the queue works.
	Repair  bool         // It goes first and repairs the target branch.
	Landed  string       // the merge commit, if Pit merged it or an earlier commit of it
	Whole   bool         // Landed has its newest commit.
	Missing []string     // what somebody must repair
	Waiting []string     // what Pit still does
	Accept  []string     // what an approver must accept
	Code    string       // for the command. Empty if something is missing, if Pit is not ready, or if it is in the queue.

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
	t, err := store.OpenTest(ctx, tx, workItemID)
	if err != nil {
		return nil, err
	}
	if t != nil && t.WorkItemID != workItemID {
		t = nil
	}
	if t != nil && t.Landing { // Nothing about the pull request can stop it now.
		return &State{Since: e.At, Test: t, Item: c.Item, entry: t.EntryID}, nil
	}
	if c.Pull == nil && c.State == domain.Open {
		if err := store.RequestFiles(ctx, tx, workItemID); err != nil {
			return nil, err
		}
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
			s.Since, s.entry, s.Repair, s.Test = e.At, e.ID, e.Repair, t
			s.Pause, err = store.Paused(ctx, tx, workItemID)
			return s, err
		}
		if err := store.EndEntry(ctx, tx, e.ID, store.EntryChanged, "", ""); err != nil {
			return nil, err
		}
		e.Result, e.Reason, e.URL = store.EntryChanged, "", ""
	}
	landed := e != nil && e.Result == store.EntryLanded
	switch {
	case landed && (c.State == domain.Merged || c.State == domain.Open && c.HeadSHA == e.HeadSHA):
		return &State{Left: e.Result, Landed: e.MergeSHA, Whole: c.HeadSHA == e.HeadSHA, Item: c.Item}, nil
	case c.State == domain.Merged && c.BaseBranch == c.Target:
		return &State{Item: c.Item}, nil
	case c.State != domain.Open:
		return nil, nil
	}
	if landed {
		s.Landed = e.MergeSHA
	}
	if e != nil {
		s.Left, s.Reason, s.URL = e.Result, e.Reason, e.URL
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

func entryFacts(ctx context.Context, tx pgx.Tx, entryID int64) (f facts, err error) {
	text, err := store.Facts(ctx, tx, entryID)
	if err == nil {
		err = json.Unmarshal([]byte(text), &f)
	}
	if err != nil {
		return f, fmt.Errorf("read queue entry %d: %w", entryID, err)
	}
	return f, nil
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
	known := map[string]command.Func{"queue": enter(q, false), "ack": enter(q, true), "hold": hold(q), "resume": resume}
	if q == nil {
		for name := range known {
			known[name] = func(context.Context, pgx.Tx, command.Call) (string, bool, error) {
				return "The queue is off, because the policy file has no `queue`.", false, nil
			}
		}
	}
	return known
}

// enter puts a pull request into the queue. With accept, the approver also accepts what is missing.
func enter(q *policy.Queue, accept bool) command.Func {
	return func(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
		code, reason, _ := strings.Cut(c.Args, " ")
		switch {
		case !c.Now.IsPR:
			return "Only a pull request can be in the queue.", false, nil
		case c.Now.State != domain.Open:
			return "Nothing was queued, because this pull request is not open.", false, nil
		case code == "repair" && !accept && reason == "":
			return repair(ctx, tx, c, q)
		case code == "" || accept == (reason == ""):
			return "Nothing was queued. " + queueForm, false, nil
		case len(reason) > maxReason:
			return fmt.Sprintf("Nothing was queued, because the reason is longer than %d bytes.", maxReason), false, nil
		}
		if err := store.LockClauses(ctx, tx); err != nil {
			return "", false, err
		}
		s, err := Look(ctx, tx, c.WorkItemID, q)
		if err != nil {
			return "", false, err
		}
		switch {
		case s == nil || s.Item.Head != c.Now.Head || s.Item.Body != c.Now.Body && !slices.Equal(domain.Links(s.Item.HTML), domain.Links(c.Now.HTML)):
			return "Nothing was queued, because the pull request changed a moment ago. Look at it again when this comment shows the new commit.", false, nil
		case s.entry != 0:
			return "This pull request is in the queue already.", false, nil
		case len(s.Missing) > 0:
			return "Nothing was queued, because something is missing. See the list in this comment.", false, nil
		case len(s.Waiting) > 0:
			return "Nothing was queued, because Pit is not ready. See the list in this comment.", false, nil
		case !strings.EqualFold(code, s.Code):
			return "Nothing was queued, because this is not the newest code. Something changed, so read this comment again.", false, nil
		case len(s.Accept) > 0 && !accept:
			return "Nothing was queued, because an approver must accept the list in this comment. Use the command with `ack`.", false, nil
		}
		if err := store.Enqueue(ctx, tx, c.WorkItemID, s.Code, c.Actor, reason, c.Created); err != nil {
			return "", false, err
		}
		return fmt.Sprintf("Queued the commit `%.7s`.", s.Item.HeadSHA), true, nil
	}
}

func hold(q *policy.Queue) command.Func {
	return func(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
		switch {
		case c.Args == "":
			return "Nothing was done. " + holdForm, false, nil
		case len(c.Args) > maxReason:
			return fmt.Sprintf("Nothing was done, because the reason is longer than %d bytes.", maxReason), false, nil
		}
		if err := store.LockClauses(ctx, tx); err != nil {
			return "", false, err
		}
		s, err := Look(ctx, tx, c.WorkItemID, q)
		if err != nil {
			return "", false, err
		}
		if s == nil || s.entry == 0 {
			return "This pull request is not in the queue.", false, nil
		}
		if s.Test != nil && s.Test.Landing {
			return "It is too late. Pit is merging this pull request now.", false, nil
		}
		return "Took this pull request out of the queue.", true, store.EndEntry(ctx, tx, s.entry, store.EntryHeld, c.Actor, c.Args)
	}
}

// repair lets a pull request of the queue go on, although the target branch fails its own workflows.
func repair(ctx context.Context, tx pgx.Tx, c command.Call, q *policy.Queue) (string, bool, error) {
	if err := store.LockClauses(ctx, tx); err != nil {
		return "", false, err
	}
	s, err := Look(ctx, tx, c.WorkItemID, q)
	if err != nil {
		return "", false, err
	}
	switch {
	case s == nil || s.entry == 0:
		return "Nothing was done. Put this pull request into the queue first.", false, nil
	case s.Pause == nil || s.Pause.Reason != store.Broken:
		return "Nothing was done, because the queue is not paused by a broken target branch.", false, nil
	}
	if err := store.MarkRepair(ctx, tx, s.entry); err != nil {
		return "", false, err
	}
	return "This pull request goes first, to repair the target branch.", true, store.Request(ctx, tx, c.WorkItemID, store.RunTest)
}

func resume(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
	if c.Args != "" {
		return "Nothing was done. Write only `/pit resume`.", false, nil
	}
	if err := store.LockClauses(ctx, tx); err != nil {
		return "", false, err
	}
	switch paused, err := store.Resume(ctx, tx, c.WorkItemID, c.Actor); {
	case err != nil:
		return "", false, err
	case !paused:
		return "The queue is not paused.", false, nil
	}
	return "The queue goes on.", true, nil
}
