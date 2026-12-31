package queue

import (
	"fmt"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// startTime is how long a workflow may need to start.
const startTime = 5 * time.Minute

// verdict is what the runs say. The zero value means that nobody knows yet.
type verdict struct {
	Passed bool
	Result string // a result of the store, if it did not pass
	Reason string // Pit's own words
	URL    string // the run that decided
	Again  bool   // It is worth one more try.
}

// judge decides after some time with the runs of one commit on one branch. Every run of the named workflows must succeed
// at its first attempt, so that a good run cannot hide a bad one.
func judge(runs []github.Run, workflows []string, age, timeout time.Duration) verdict {
	var flaky, broken, open, missing *verdict
	first := func(v **verdict, one verdict) {
		if *v == nil {
			*v = &one
		}
	}
	for _, w := range workflows {
		found := false
		for _, r := range runs {
			if r.Workflow != w {
				continue
			}
			found = true
			if r.Attempt != 1 && r.Result != "" && r.Result != "success" && r.Result != "failure" {
				// Its first attempt can have failed, so this is no reason for another test.
				first(&flaky, verdict{Result: store.Flaky, URL: r.URL, Reason: fmt.Sprintf("somebody started `%s` again, and it did not pass", w)})
				continue
			}
			switch r.Result {
			case "":
				first(&open, verdict{Result: store.Error, URL: r.URL, Reason: fmt.Sprintf("`%s` was not finished after %d minutes", w, int(timeout.Minutes()))})
			case "failure", "timed_out", "startup_failure":
				return verdict{Result: store.Fail, URL: r.URL, Reason: fmt.Sprintf("`%s` failed", w)}
			case "success":
				if r.Attempt != 1 {
					first(&flaky, verdict{Result: store.Flaky, URL: r.URL, Reason: fmt.Sprintf("`%s` passed only after somebody started it again", w)})
				}
			case "cancelled":
				first(&broken, verdict{Result: store.Error, URL: r.URL, Again: true, Reason: fmt.Sprintf("`%s` was cancelled", w)})
			default:
				first(&broken, verdict{Result: store.Error, URL: r.URL, Again: true, Reason: fmt.Sprintf("`%s` ended without a clear result", w)})
			}
		}
		if !found {
			first(&missing, verdict{Result: store.Error, Reason: fmt.Sprintf(
				"`%s` did not start. Does it run on each push, and do its branches contain `pit/**`?", w)})
		}
	}
	switch {
	case flaky != nil:
		return *flaky
	case broken != nil:
		return *broken
	case missing != nil && age >= startTime:
		return *missing
	case open != nil && age >= timeout:
		return *open
	}
	return verdict{Passed: open == nil && missing == nil && len(workflows) > 0 && len(runs) > 0}
}
