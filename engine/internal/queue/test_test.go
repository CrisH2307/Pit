package queue_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/queue"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// look lets the merge queue do its steps until it only waits, without the time between them. Then it writes the comments.
func (p *pit) look() {
	p.Helper()
	for range 20 {
		if _, err := p.sql.Exec(p.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind IN ('test', 'clean')`); err != nil {
			p.Fatal(err)
		}
		if worked, err := p.tests.Once(p.Context()); err != nil {
			p.Fatal(err)
		} else if !worked {
			break
		}
	}
	p.work()
}

// queued opens a pull request and puts it into the queue.
func (p *pit) queued() int {
	p.Helper()
	pr := p.open(true, "Requirement: #1")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.shows(pr, in)
	return pr
}

// finish gives all open runs a result.
func (p *pit) finish(conclusion string) {
	p.fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		for i := range runs {
			if runs[i].Status != "completed" {
				runs[i].Status, runs[i].Conclusion = "completed", conclusion
			}
		}
		return runs
	})
}

// branches returns the branches of Pit.
func (p *pit) branches() (names []string) {
	for name := range p.fake.Branches() {
		if strings.HasPrefix(name, "pit") {
			names = append(names, name)
		}
	}
	return names
}

func (p *pit) older(minutes int) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), `UPDATE candidates SET started_at = started_at - make_interval(mins => $1) WHERE ended_at IS NULL`, minutes); err != nil {
		p.Fatal(err)
	}
}

// last returns the newest pull request.
func (p *pit) last() int { items := p.fake.Items(); return items[len(items)-1].Number }

func (p *pit) results() string {
	p.Helper()
	return p.one(`SELECT coalesce(string_agg(result, ',' ORDER BY id), '') FROM candidates`)
}

func TestTheMergeIsTested(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.shows(pr, "It waits for its turn.")
	p.look()

	names := p.branches()
	if len(names) != 1 || !strings.HasPrefix(names[0], "pit/2-") {
		t.Fatalf("branches = %q", names)
	}
	all := p.fake.Branches()
	sha, main := all[names[0]], all[githubtest.DefaultBranch]
	c := p.fake.Commit(sha)
	if head := p.fake.Items()[1].HeadSHA; !slices.Equal(c.Parents, []string{main, head}) || !strings.Contains(c.Tree, " + tree of "+head) {
		t.Fatalf("commit = %+v", c)
	}
	if c.Message != "Merge pull request #2\n\nRequirement: #1" {
		t.Fatalf("message = %q", c.Message)
	}
	p.shows(pr, in, "The workflows test its merge with the target branch, commit `"+sha[:7])
	p.finish("success")
	p.look()
	if p.main() != sha {
		t.Fatalf("branches = %v", p.fake.Branches())
	}
}

func TestResults(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	for _, tc := range []struct {
		name string
		do   func()
		want string // the result of the last test
		text string
	}{
		{"failure", func() { p.finish("failure") }, "fail", "failed: `ci.yml` failed, and Pit does not know if the target branch passes it ([run](https://github.com/"},
		{"second try", func() {
			p.finish("failure")
			p.fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
				runs[len(runs)-1].Attempt, runs[len(runs)-1].Conclusion = 2, "success"
				return runs
			})
		}, "flaky", "is not reliable: `ci.yml` passed only after somebody started it again"},
		{"cancelled twice", func() {
			p.finish("cancelled")
			p.look()
			p.finish("cancelled")
		}, "error", "says nothing about its content: `ci.yml` was cancelled"},
		{"no run", func() {
			p.fake.EditRuns(func([]githubtest.Run) []githubtest.Run { return nil })
			p.look()
			p.older(6)
		}, "error", "`ci.yml` did not start. Does it run on each push, and do its branches contain `pit/**`?"},
		{"too slow", func() { p.older(59); p.look(); p.older(2) }, "error", "`ci.yml` was not finished after 60 minutes"},
		{"runs are secret", func() {
			p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/actions/runs") {
					w.WriteHeader(403)
					return true
				}
				return false
			})
		}, "error", "permission Actions: Read-only?"},
	} {
		pr := p.queued()
		p.look()
		p.shows(pr, in, "The workflows test")
		tc.do()
		p.look()
		p.fake.Fault(nil)
		p.shows(pr, out, tc.text)
		p.hides(pr, in)
		if got := p.one(`SELECT result FROM candidates ORDER BY id DESC LIMIT 1`); got != tc.want {
			t.Errorf("%s: result = %q", tc.name, got)
		}
		if got := p.one(`SELECT result FROM queue_entries ORDER BY id DESC LIMIT 1`); got != tc.want {
			t.Errorf("%s: result of the entry = %q", tc.name, got)
		}
		p.look()
		if got := p.branches(); len(got) > 0 {
			t.Errorf("%s: branches are left: %q", tc.name, got)
		}
	}
}

func TestOneCancelledRun(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	first := p.branches()
	p.finish("cancelled")
	p.look()
	p.shows(pr, in, "The workflows test")
	if got := p.branches(); len(got) != 1 || got[0] == first[0] {
		t.Fatalf("branches = %q, before %q", got, first)
	}
	p.finish("success")
	p.look()
	p.shows(pr, "**Merged by Pit**")
}

func TestAFailureNeedsAck(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.finish("failure")
	p.look()
	p.shows(pr, out, "The tests of this commit failed before")

	p.fake.Push(pr) // The failure was about another commit.
	p.sync()
	p.hides(pr, "failed before")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.look()
	p.finish("failure")
	p.look()
	p.say(pr, "/pit ack "+p.code(pr, "ack")+" the server was full")
	p.shows(pr, in)
	p.look()
	p.finish("success")
	p.look()
	p.shows(pr, "**Merged by Pit**")
}

func TestATextConflict(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.fake.Conflict(p.fake.Items()[1].HeadSHA)
	p.look()
	p.shows(pr, out, "it cannot be merged: it has a text conflict with the target branch.", "/pit queue ")
	if got := p.branches(); len(got) > 0 {
		t.Fatalf("branches are left: %q", got)
	}
}

func TestNothingToMerge(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	main := p.fake.Branches()[githubtest.DefaultBranch]
	p.fake.Edit(pr, func(it *domain.Item) { it.HeadSHA = main })
	p.sync()
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.look()
	p.shows(pr, out, "the target branch has all its commits already")
}

func TestTheTargetBranchMoves(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	first := p.branches()
	main := p.fake.PushTo(githubtest.DefaultBranch, "from a person")
	p.look()
	p.shows(pr, in, "The workflows test")
	got := p.branches()
	if len(got) != 1 || got[0] == first[0] || p.fake.Commit(p.fake.Branches()[got[0]]).Parents[0] != main {
		t.Fatalf("branches = %q", got)
	}
	if got := p.results(); got != "dropped," {
		t.Fatalf("results = %q", got)
	}
}

// A pull request that leaves the queue in the middle of its test makes room for the next one.
func TestLeaveDuringTheTest(t *testing.T) {
	for name, leave := range map[string]func(p *pit, pr int){
		"hold":   func(p *pit, pr int) { p.say(pr, "/pit hold wait") },
		"commit": func(p *pit, pr int) { p.fake.Push(pr); p.sync() },
		"closed": func(p *pit, pr int) { p.edit(pr, func(it *domain.Item) { it.State = domain.Closed }) },
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approved("Users can log in")
			one, two := p.queued(), p.queued()
			p.look()
			p.shows(two, "It waits for its turn.")
			if got := p.branches(); len(got) != 1 || !strings.HasPrefix(got[0], "pit/2-") {
				t.Fatalf("branches = %q", got)
			}
			leave(p, one)
			p.look()
			p.shows(two, "The workflows test")
			if got := p.branches(); len(got) != 1 || !strings.HasPrefix(got[0], "pit/3-") {
				t.Fatalf("branches = %q", got)
			}
		})
	}
}

// Pit reads the files of the first one again, so the second one goes first.
func TestANotReadyOneLetsOthersGoFirst(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	one, two := p.queued(), p.queued()
	if _, err := p.sql.Exec(t.Context(), `DELETE FROM pulls WHERE work_item_id = (SELECT id FROM work_items WHERE number = $1)`, one); err != nil {
		t.Fatal(err)
	}
	p.look()
	p.shows(two, "The workflows test")
	p.shows(one, "It waits for its turn.")
}

func TestTheQueueIsTurnedOff(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	on := p.tests
	p.tests = &jobs.Runner{Store: p.db, Log: slog.New(slog.DiscardHandler), Handlers: map[store.Kind]jobs.Handler{store.RunTest: queue.Test(p.gh, p.db, nil), store.CleanUp: queue.Clean(p.gh, p.db)}}
	p.look()
	if got := p.branches(); len(got) > 0 {
		t.Fatalf("branches are left: %q", got)
	}
	p.tests = on
	if err := p.db.ContinueQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.look()
	p.shows(pr, in, "The workflows test")
}

// GitHub refuses one kind of request for good. The test must end with a reason.
func TestGitHubRefuses(t *testing.T) {
	for request, want := range map[string]string{
		"GET /git/ref/heads/main": "Does the App have the permission Contents: Read and write?",
		"POST /merges":            "Does the App have the permission Contents: Read and write?",
		"POST /git/commits":       "Does the App have the permission Contents: Read and write?",
		"POST /git/refs":          "Does the App have the permission Contents: Read and write?",
	} {
		t.Run(request, func(t *testing.T) {
			p := start(t)
			p.approved("Users can log in")
			pr := p.queued()
			p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method+" "+strings.TrimPrefix(r.URL.Path, "/repos/"+githubtest.Repo) != request {
					return false
				}
				w.WriteHeader(403)
				return true
			})
			p.look()
			p.fake.Fault(nil)
			p.shows(pr, out, want)
			p.look()
			if got := p.branches(); len(got) > 0 {
				t.Fatalf("branches are left: %q", got)
			}
		})
	}
}

// The branch on which GitHub merged stays for a while. Later, Pit deletes it.
func TestABranchIsLeft(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "DELETE" || !strings.Contains(r.URL.Path, "/pit-tmp/") {
			return false
		}
		w.WriteHeader(403)
		return true
	})
	p.look()
	p.shows(pr, out, "did not let Pit delete a branch whose name starts with `pit-tmp/`")
	if got := p.branches(); len(got) != 1 {
		t.Fatalf("branches = %q", got)
	}
	p.fake.Fault(nil)
	p.look()
	if got := p.branches(); len(got) > 0 {
		t.Fatalf("branches are left: %q", got)
	}
}

func TestAStrangeCommitOnTheBranch(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.fake.Before(func(r *http.Request) {
		if _, name, ok := strings.Cut(r.URL.Path, "/git/ref/heads/pit/"); ok {
			p.fake.PushTo("pit/"+name, "from a person")
		}
	})
	p.look()
	p.fake.Before(nil)
	p.shows(pr, out, "somebody else changed the branch of the test")
}

// An outage says nothing about the pull request, however long it takes.
func TestALongOutage(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "GET" || !strings.Contains(r.URL.Path, "/git/") {
			return false
		}
		w.WriteHeader(503)
		return true
	})
	p.look()
	p.shows(pr, in, "Pit makes a merge commit")
	p.fake.Fault(nil)
	p.look()
	p.shows(pr, in, "The workflows test")

	// Pit was off for longer than the time limit. The first answers after that are missing too.
	p.finish("success")
	p.older(300)
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/actions/runs") {
			w.WriteHeader(502)
			return true
		}
		return false
	})
	p.look()
	p.shows(pr, in, "The workflows test")
	p.fake.Fault(nil)
	p.look()
	p.shows(pr, "**Merged by Pit**")
}

// GitHub never lets Pit delete the branches. This must not use up Pit's writes or hold up the queue.
func TestBranchesThatStay(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	one := p.queued()
	p.look()
	deletes := 0
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "DELETE" || !strings.Contains(r.URL.Path, "/heads/pit/") {
			return false
		}
		deletes++
		w.WriteHeader(403)
		return true
	})
	p.finish("failure")
	for range 10 { // without the wait only for the tests
		if _, err := p.sql.Exec(t.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind = 'test'`); err != nil {
			t.Fatal(err)
		}
		for worked := true; worked; {
			var err error
			if worked, err = p.tests.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	p.work()
	p.shows(one, out)
	if deletes != 1 {
		t.Fatalf("%d requests to delete", deletes)
	}
	two := p.queued()
	if _, err := p.sql.Exec(t.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind = 'test'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.tests.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := p.one(`SELECT count(*)::text FROM candidates WHERE ended_at IS NULL`); got != "1" {
		t.Fatalf("%s open tests", got)
	}
	p.fake.Fault(nil)
	p.look()
	p.shows(two, "The workflows test")
	if got := p.branches(); len(got) != 1 || !strings.HasPrefix(got[0], "pit/3-") {
		t.Fatalf("branches = %q", got)
	}
}

// During a test, the owner adds a workflow. The old test does not count.
func TestThePolicyNamesMoreWorkflows(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.finish("success")
	p.fake.SetWorkflows("ci.yml", "e2e.yml")
	rules := &policy.Queue{Workflows: []string{"ci.yml", "e2e.yml"}, TimeoutMinutes: new(60)}
	p.tests.Handlers[store.RunTest] = queue.Test(p.gh, p.db, rules)
	p.look()
	p.shows(pr, in, "The workflows test")
	p.finish("success")
	p.look()
	p.shows(pr, "**Merged by Pit**")
	if got := p.results(); got != "dropped,landed" {
		t.Fatalf("results = %q", got)
	}
}

// The status 409 is a text conflict only as the answer to a merge.
func TestAnotherConflict(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	count := 0
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/git/commits") {
			return false
		}
		if count++; count > 1 {
			return false
		}
		w.WriteHeader(409)
		return true
	})
	p.look()
	p.shows(pr, in, "The workflows test")
}

// Pit loses its permission in the middle of a test.
func TestTheTargetBranchIsSecret(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/git/ref/heads/"+githubtest.DefaultBranch) {
			return false
		}
		w.WriteHeader(403)
		return true
	})
	p.look()
	p.shows(pr, out, "GitHub did not let Pit read the target branch.")
	if got := p.branches(); len(got) > 0 {
		t.Fatalf("branches are left: %q", got)
	}
}

// A request is lost, or its answer. Pit must find out what happened, and make no second test branch.
func TestEachRequestCanFail(t *testing.T) {
	for _, lost := range []string{"request", "answer"} {
		for n := 1; ; n++ {
			count, seen := 0, map[string]bool{}
			t.Run(fmt.Sprintf("%s %d", lost, n), func(t *testing.T) {
				p := start(t)
				p.approved("Users can log in")
				pr := p.queued()
				p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
					// The same read later is no new case.
					if key := r.Method + r.URL.Path; r.Method == "GET" && seen[key] {
						return false
					} else {
						seen[key] = true
					}
					if count++; count != n {
						return false
					}
					if lost == "answer" {
						p.fake.Do(&silent{header: http.Header{}}, r)
					}
					w.WriteHeader(502)
					return true
				})
				p.look()
				p.finish("success")
				p.look()
				p.fake.Fault(nil)
				p.look()
				p.shows(pr, "**Merged by Pit**")
				if got := p.branches(); len(got) > 0 {
					t.Fatalf("branches are left: %q", got)
				}
				if c := p.fake.Commit(p.main()); c.Message != "Merge pull request #2\n\nRequirement: #1" || p.fake.Commit(c.Parents[0]).Message != "first" {
					t.Fatalf("main = %+v", c)
				}
				if got := p.results(); got != "landed" {
					t.Fatalf("results = %q", got)
				}
			})
			if count < n || t.Failed() {
				break
			}
		}
	}
}

type silent struct{ header http.Header }

func (s *silent) Header() http.Header         { return s.header }
func (s *silent) Write(b []byte) (int, error) { return len(b), nil }
func (s *silent) WriteHeader(int)             {}
