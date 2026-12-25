package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// Git makes merge commits, moves the target branch and reads the runs of workflows.
type Git interface {
	Branch(ctx context.Context, name string) (sha string, err error)
	CreateBranch(ctx context.Context, name, sha string) error
	DeleteBranch(ctx context.Context, name string) error
	Merge(ctx context.Context, temporary, base, head, message string) (sha string, err error)
	Runs(ctx context.Context, branch, sha string) ([]github.Run, error)
	Contains(ctx context.Context, sha, old string) (bool, error)
	MoveBranch(ctx context.Context, name, sha string) error
	Item(ctx context.Context, number int) (domain.Item, error)
	CheckRepo(ctx context.Context) error
}

const (
	testEvery  = 15 * time.Second // between two looks at the runs
	cleanAgain = 6 * time.Hour    // until the next try to delete a branch
	maxMakes   = 3                // how often GitHub may refuse one step before a test ends
)

const (
	needContents = "Does the App have the permission Contents: Read and write?"
)

type result = func(pgx.Tx) error

// Test merges the pull requests of the queue with the target branch, one at a time and in the order of domain.Next, and lets
// the workflows test the result. Each job does one step. Only the job of the pull request whose turn it is goes on.
// There must be only one runner for it.
func Test(gh Git, db *store.Store, q *policy.Queue) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		n, err := turn(ctx, db, j.WorkItemID, q)
		if err != nil {
			return nil, err
		}
		again := func(wait time.Duration, save result) (result, error) {
			return func(tx pgx.Tx) error {
				if err := save(tx); err != nil {
					return err
				}
				return store.Repeat(ctx, tx, j, wait)
			}, nil
		}
		nothing := func(pgx.Tx) error { return nil }
		switch {
		case n.workItemID == 0:
			return nothing, nil
		case n.workItemID != j.WorkItemID:
			return func(tx pgx.Tx) error { return store.Request(ctx, tx, n.workItemID, store.RunTest) }, nil
		case n.test == nil && !n.ready:
			return again(testEvery, nothing)
		}
		if n.test != nil && n.test.Landing {
			save, wait, err := land(ctx, gh, n.test)
			if err != nil {
				return nil, slow(ctx, err)
			}
			return again(wait, save)
		}
		base, err := gh.Branch(ctx, n.state.Item.BaseBranch)
		if err != nil {
			v := verdict{Result: store.Error, Reason: "GitHub did not let Pit read the target branch. " + needContents}
			switch {
			case !refused(ctx, j, err):
				return nil, slow(ctx, fmt.Errorf("read the target branch: %w", err))
			case n.test != nil:
				return again(0, end(ctx, n.test, v))
			}
			return again(0, leave(ctx, n.workItemID, n.state.entry, v))
		}
		if n.test == nil {
			return again(0, func(tx pgx.Tx) error { return begin(ctx, tx, j.WorkItemID, base, q) })
		}
		if n.test.BaseSHA != base {
			return again(0, end(ctx, n.test, verdict{Result: store.Dropped, Reason: "The target branch moved."}))
		}
		if !slices.Equal(n.test.Workflows, q.Workflows) {
			return again(0, end(ctx, n.test, verdict{Result: store.Dropped, Reason: "The policy file names other workflows now."}))
		}
		save, wait, err := step(ctx, gh, db, j, n, q)
		if err != nil {
			return nil, slow(ctx, err)
		}
		return again(wait, save)
	}
}

// Clean deletes the branches of the tests of a pull request that are over. If GitHub does not want that, Pit tries it
// again much later, because each try counts as a write.
func Clean(gh Git, db *store.Store) jobs.Handler {
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		old, err := db.Uncleaned(ctx, j.WorkItemID)
		if err != nil {
			return nil, err
		}
		left := false
		for _, t := range old {
			err := gh.DeleteBranch(ctx, t.Temporary)
			if err == nil {
				err = gh.DeleteBranch(ctx, t.Branch)
			}
			if later := (*github.Wait)(nil); ctx.Err() != nil || errors.As(err, &later) {
				return nil, slow(ctx, err)
			}
			if err != nil {
				left = true
				continue
			}
			if err := db.Cleaned(ctx, t.ID); err != nil {
				return nil, err
			}
		}
		return func(tx pgx.Tx) error {
			if !left {
				return nil
			}
			return store.Repeat(ctx, tx, j, cleanAgain)
		}, nil
	}
}

// slow turns the end of the time for a job into a wait. Otherwise a network that hangs counts as a failure.
func slow(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &github.Wait{For: time.Minute, Reason: "GitHub was too slow"}
	}
	return err
}

// now says whose turn it is.
type now struct {
	workItemID int64 // 0: the queue is empty.
	state      *State
	test       *store.Test // Nil: there is no test yet.
	ready      bool        // A new test can start.
}

// turn ends the open test if its pull request left the queue. Then it looks who is next. A pull request for which Pit
// still does something lets the others go first.
func turn(ctx context.Context, db *store.Store, workItemID int64, q *policy.Queue) (n now, err error) {
	err = db.Locked(ctx, func(tx pgx.Tx) error {
		t, err := store.OpenTest(ctx, tx, workItemID)
		if err != nil {
			return err
		}
		if t != nil && t.Landing {
			n = now{t.WorkItemID, nil, t, false}
			return nil
		}
		if t != nil {
			var s *State
			if q != nil {
				if s, err = Look(ctx, tx, t.WorkItemID, q); err != nil {
					return err
				}
			}
			if s != nil && s.entry == t.EntryID {
				n = now{t.WorkItemID, s, t, false}
				return nil
			}
			if err := end(ctx, t, verdict{Result: store.Dropped, Reason: "The pull request left the queue."})(tx); err != nil {
				return err
			}
		}
		if q == nil { // The owner turned the queue off. The entries wait until it is on again.
			return nil
		}
		waiting, err := store.Queue(ctx, tx, workItemID)
		if err != nil {
			return err
		}
		pause, err := store.Paused(ctx, tx, workItemID)
		if err != nil {
			return err
		}
		var ready []domain.Entry
		states := map[int64]now{}
		for _, e := range waiting {
			s, err := Look(ctx, tx, e.WorkItemID, q)
			if err != nil {
				return err
			}
			if s == nil || s.entry != e.EntryID {
				continue
			}
			if len(s.Waiting) == 0 && (pause == nil || pause.Reason == store.Broken && e.Repair) {
				ready = append(ready, domain.Entry{ID: e.EntryID, Queued: e.At})
				states[e.EntryID] = now{e.WorkItemID, s, nil, true}
			}
			if n.workItemID == 0 {
				n = now{e.WorkItemID, s, nil, false}
			}
		}
		if next, ok := domain.Next(ready, time.Now()); ok {
			if n, ok = states[next.ID]; !ok {
				return fmt.Errorf("domain.Next returned entry %d, which is not in the list", next.ID)
			}
			// An earlier command can still put another pull request in front.
			earlier, err := store.EarlierCommand(ctx, tx, workItemID, next.Queued)
			if err != nil {
				return err
			}
			n.ready = !earlier
		}
		return nil
	})
	return n, err
}

// begin saves a new test, if the pull request is still in the queue.
func begin(ctx context.Context, tx pgx.Tx, workItemID int64, base string, q *policy.Queue) error {
	s, err := Look(ctx, tx, workItemID, q)
	if err != nil || s == nil || s.entry == 0 || len(s.Waiting) > 0 || s.Pause != nil && !s.Repair {
		return err
	}
	if err := store.StartTest(ctx, tx, store.Queued{EntryID: s.entry, WorkItemID: workItemID}, s.Item, base, q.Workflows); err != nil {
		return err
	}
	return store.Request(ctx, tx, workItemID, store.Comment)
}

// refused reports if GitHub refused the same step so often that another try is of no use. An outage does not count.
func refused(ctx context.Context, j *store.Job, err error) bool {
	var later *github.Wait
	return ctx.Err() == nil && !errors.As(err, &later) && j.Attempts+1 >= maxMakes
}

// step does the next thing for the open test. It returns how long to wait before the one after it.
func step(ctx context.Context, gh Git, db *store.Store, j *store.Job, n now, q *policy.Queue) (save result, wait time.Duration, err error) {
	t := n.test
	giveUp := func(err error, reason string) (result, time.Duration, error) {
		if !refused(ctx, j, err) {
			return nil, 0, err
		}
		return end(ctx, t, verdict{Result: store.Error, Reason: reason}), 0, nil
	}
	switch {
	case t.MergeSHA == "":
		// An earlier try can have stopped in the middle.
		if err := gh.DeleteBranch(ctx, t.Temporary); err != nil {
			return giveUp(err, "GitHub did not let Pit delete a branch whose name starts with `pit-tmp/`")
		}
		sha, err := gh.Merge(ctx, t.Temporary, t.BaseSHA, t.HeadSHA, message(n.state.Item))
		switch {
		case errors.Is(err, github.ErrConflict):
			return end(ctx, t, verdict{Result: store.Conflict, Reason: "it has a text conflict with the target branch"}), 0, nil
		case errors.Is(err, github.ErrNothingNew):
			return end(ctx, t, verdict{Result: store.Error, Reason: "the target branch has all its commits already"}), 0, nil
		case err != nil:
			return giveUp(err, "GitHub did not let Pit make the merge commit. "+needContents)
		}
		return func(tx pgx.Tx) error { return store.TestMade(ctx, tx, t.ID, sha) }, 0, nil
	case !t.Started:
		sha, err := gh.Branch(ctx, t.Branch)
		if errors.Is(err, github.ErrNotFound) {
			sha, err = t.MergeSHA, gh.CreateBranch(ctx, t.Branch, t.MergeSHA)
		}
		if err != nil {
			return giveUp(err, "GitHub did not let Pit create a branch whose name starts with `pit/`. "+needContents)
		}
		if sha != t.MergeSHA {
			return end(ctx, t, verdict{Result: store.Error, Reason: "somebody else changed the branch of the test"}), 0, nil
		}
		return func(tx pgx.Tx) error {
			if err := store.TestStarted(ctx, tx, t.ID); err != nil {
				return err
			}
			return store.Request(ctx, tx, t.WorkItemID, store.Comment)
		}, testEvery, nil
	}
	timeout := time.Duration(*q.TimeoutMinutes) * time.Minute
	runs, err := gh.Runs(ctx, t.Branch, t.MergeSHA)
	if err != nil {
		return giveUp(err, "GitHub did not tell Pit how the workflows ended. Does the App have the permission Actions: Read-only?")
	}
	v := judge(runs, q.Workflows, t.Age, timeout)
	switch {
	case v.Passed:
		return prepare(ctx, gh, db, n, t.Passed, func(tx pgx.Tx) (*State, error) { return Look(ctx, tx, t.WorkItemID, q) })
	case v.Result == "":
		return func(pgx.Tx) error { return nil }, testEvery, nil
	case v.Result == store.Fail && !t.Repair:
		// The pull request is not to blame if the target branch fails too.
		ok, known, url, err := healthy(ctx, gh, t)
		switch {
		case err != nil && !refused(ctx, j, err):
			return nil, 0, err
		case known && !ok:
			return func(tx pgx.Tx) error {
				if err := store.PauseQueue(ctx, tx, t.WorkItemID, store.Pause{Reason: store.Broken, SHA: t.BaseSHA, URL: url}); err != nil {
					return err
				}
				return end(ctx, t, verdict{Result: store.Dropped, Reason: "The target branch fails too.", URL: v.URL})(tx)
			}, 0, nil
		case !known:
			v.Reason += ", and Pit does not know if the target branch passes it"
		}
	}
	return end(ctx, t, v), 0, nil
}

// message holds only numbers, because a title could tell GitHub Actions not to start.
func message(pr domain.Item) string {
	text := fmt.Sprintf("Merge pull request #%d\n", pr.Number)
	for _, issue := range domain.Links(pr.HTML) {
		text += fmt.Sprintf("\nRequirement: #%d", issue)
	}
	return strings.TrimSpace(text)
}

// end saves why a test ended. The pull request stays in the queue only if the test does not count or if it gets its one
// more try.
func end(ctx context.Context, t *store.Test, v verdict) result {
	return func(tx pgx.Tx) error {
		before, err := store.Errors(ctx, tx, t.EntryID)
		if err != nil {
			return err
		}
		if err := store.EndTest(ctx, tx, t, v.Result, v.Reason, v.URL); err != nil {
			return err
		}
		if v.Result != store.Dropped && !(v.Again && before == 0) {
			return leave(ctx, t.WorkItemID, t.EntryID, v)(tx)
		}
		return store.Request(ctx, tx, t.WorkItemID, store.Comment)
	}
}

// leave takes a pull request out of the queue and shows why.
func leave(ctx context.Context, workItemID, entryID int64, v verdict) result {
	return func(tx pgx.Tx) error {
		if err := store.EndEntry(ctx, tx, entryID, v.Result, "", v.Reason); err != nil {
			return err
		}
		return store.Request(ctx, tx, workItemID, store.Comment)
	}
}
