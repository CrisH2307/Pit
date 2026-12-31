package queue

import (
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/github"
)

func TestJudge(t *testing.T) {
	run := func(file, result string, attempt int) github.Run {
		return github.Run{Workflow: file, Result: result, Attempt: attempt}
	}
	good := run("a.yml", "success", 1)
	for name, tc := range map[string]struct {
		runs []github.Run
		age  time.Duration
		want string // passed, open or a result
	}{
		"all passed":                       {[]github.Run{good, run("b.yml", "success", 1)}, 0, "passed"},
		"one is open":                      {[]github.Run{good, run("b.yml", "", 1)}, time.Hour - 1, "open"},
		"one is open for too long":         {[]github.Run{good, run("b.yml", "", 1)}, time.Hour, "error"},
		"one did not start yet":            {[]github.Run{good}, startTime - 1, "open"},
		"one did not start":                {[]github.Run{good}, startTime, "error"},
		"no runs":                          {nil, 0, "open"},
		"another workflow failed":          {[]github.Run{good, run("b.yml", "success", 1), run("c.yml", "failure", 1)}, 0, "passed"},
		"a good run hides no bad one":      {[]github.Run{good, run("b.yml", "success", 1), run("b.yml", "failure", 1)}, 0, "fail"},
		"a bad one ends the wait":          {[]github.Run{run("a.yml", "", 1), run("b.yml", "failure", 1)}, 0, "fail"},
		"its own time limit":               {[]github.Run{good, run("b.yml", "timed_out", 1)}, 0, "fail"},
		"a broken file":                    {[]github.Run{good, run("b.yml", "startup_failure", 1)}, 0, "fail"},
		"failed at the second try too":     {[]github.Run{good, run("b.yml", "failure", 2)}, 0, "fail"},
		"passed at the second try":         {[]github.Run{good, run("b.yml", "success", 2)}, 0, "flaky"},
		"cancelled at the second try":      {[]github.Run{good, run("b.yml", "cancelled", 2)}, 0, "flaky"},
		"a second try is open":             {[]github.Run{good, run("b.yml", "", 2)}, 0, "open"},
		"cancelled":                        {[]github.Run{good, run("b.yml", "cancelled", 1)}, 0, "again"},
		"skipped is no success":            {[]github.Run{good, run("b.yml", "skipped", 1)}, 0, "again"},
		"a result that nobody knows today": {[]github.Run{good, run("b.yml", "new", 1)}, 0, "again"},
		"a failure is more than a cancel":  {[]github.Run{run("a.yml", "cancelled", 1), run("b.yml", "failure", 1)}, 0, "fail"},
	} {
		v := judge(tc.runs, []string{"a.yml", "b.yml"}, tc.age, time.Hour)
		got := v.Result
		switch {
		case v.Passed:
			got = "passed"
		case v.Again:
			got = "again"
		case got == "":
			got = "open"
		}
		if got != tc.want {
			t.Errorf("%s: got %+v, want %s", name, v, tc.want)
		}
	}
}
