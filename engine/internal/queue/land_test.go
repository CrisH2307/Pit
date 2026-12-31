package queue_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

func (p *pit) main() string { return p.fake.Branches()[githubtest.DefaultBranch] }

// passes gives a result to all runs and lets the queue go on.
func (p *pit) passes() { p.Helper(); p.look(); p.finish("success"); p.look() }

func TestLanding(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	tested := p.fake.Branches()[p.branches()[0]]
	p.finish("success")
	p.look()
	if p.main() != tested {
		t.Fatalf("main = %s, want %s", p.main(), tested)
	}
	p.sync()
	p.shows(pr, "**Merged by Pit** with commit `"+tested[:7], "merged")
	p.shows(1, "**Pit: ACTIVE**")
	if got := p.branches(); len(got) > 0 {
		t.Fatalf("branches are left: %q", got)
	}
	if got := p.one(`SELECT string_agg(result, ',') FROM queue_entries`) + " " + p.results(); got != "landed landed" {
		t.Fatalf("results = %q", got)
	}
}

func TestAC24_SupersededClausesRetireWithTheLanding(t *testing.T) {
	p := start(t)
	old := p.approved("Users can log in")
	p.queued()
	p.passes()
	p.sync()
	p.shows(old, "**Pit: ACTIVE**")
	n := p.open(false, "Supersedes: #1.1\n\n# Requirements\n- Users can log in with a phone")
	p.say(n, "/pit approve "+p.code(n, "approve"))
	pr := p.open(true, "Requirement: #3")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.passes()
	if got := p.one(`SELECT string_agg(r.activated_at IS NOT NULL || ' ' || (c.retired_at IS NOT NULL) || ' ' ||
		coalesce((c.retired_at = r.activated_at OR c.retired_at = (SELECT max(activated_at) FROM requirements))::text, '-'), ', ' ORDER BY r.id)
		FROM requirements r JOIN clauses c ON c.requirement_id = r.id`); got != "true true true, true false -" {
		t.Fatal(got)
	}
}

// TestAC5 changes something on GitHub that Pit did not read yet when the tests pass.
func TestAC5_ChangesBeforeTheLanding(t *testing.T) {
	for name, change := range map[string]func(p *pit, pr int){
		"commit":      func(p *pit, pr int) { p.fake.PushSilently(pr) },
		"requirement": func(p *pit, _ int) { p.fake.Edit(1, func(it *domain.Item) { it.Body += " with a phone" }) },
		"closed":      func(p *pit, pr int) { p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Closed }) },
		"draft":       func(p *pit, pr int) { p.fake.Edit(pr, func(it *domain.Item) { it.Draft = true }) },
		"branch":      func(p *pit, pr int) { p.fake.Edit(pr, func(it *domain.Item) { it.BaseBranch = "other" }) },
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approved("Users can log in")
			pr := p.queued()
			p.look()
			main := p.main()
			change(p, pr)
			p.finish("success")
			for range 3 {
				p.look()
			}
			if p.main() != main {
				t.Fatal("it landed")
			}
			if got := p.results(); got != "dropped" {
				t.Fatalf("results = %q", got)
			}
		})
	}
}

func TestAC17_AWarningDuringTheTest(t *testing.T) {
	p := start(t)
	p.approved("Pit must keep all invoices")
	pr := p.queued()
	p.look()
	main := p.main()
	p.approved("Users can delete invoices")
	p.finish("success")
	p.look()
	p.shows(pr, out, "has the open warning W1")
	if p.main() != main {
		t.Fatal("it landed")
	}
}

// The tests passed, but Pit is not ready.
func TestThePassedTestWaits(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	main := p.main()
	if _, err := p.sql.Exec(t.Context(), `DELETE FROM pulls`); err != nil {
		t.Fatal(err)
	}
	p.finish("success")
	p.look() // Only its end reads the files again.
	if p.main() != main {
		t.Fatal("it landed")
	}
	p.shows(pr, in, "passed all workflows")
	p.look()
	if p.main() == main {
		t.Fatal("it did not land")
	}
}

// TestAC4 moves the target branch at the last moment, after Pit read it.
func TestAC4_TheTargetBranchMovesAtTheEnd(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	moved := ""
	p.fake.Before(func(r *http.Request) {
		if r.Method == "PATCH" && strings.Contains(r.URL.Path, "/git/refs/") && moved == "" {
			moved = p.fake.PushTo(githubtest.DefaultBranch, "from a person")
		}
	})
	p.finish("success")
	p.look()
	if p.main() != moved {
		t.Fatalf("main = %s", p.main())
	}
	p.shows(pr, in, "The workflows test")
	p.finish("success")
	p.look()
	c := p.fake.Commit(p.main())
	if c.Parents[0] != moved || p.results() != "dropped,landed" {
		t.Fatalf("%+v, %q", c, p.results())
	}
}

func TestAC31_OnlyTheTargetBranchMoves(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.poller.Target = "qa"
	p.fake.Rewrite("qa", p.main())
	pr := p.open(true, "Requirement: #1")
	p.edit(pr, func(it *domain.Item) { it.BaseBranch = "qa" })
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	main := p.main()
	p.passes()
	if all := p.fake.Branches(); all[githubtest.DefaultBranch] != main || all["qa"] == main {
		t.Fatalf("branches = %v", all)
	}
	if got := p.results(); got != "landed" {
		t.Fatalf("results = %q", got)
	}
}

// TestAC37 adds a commit after Pit decided to land.
func TestAC37_ANewCommitDuringTheLanding(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	head := p.fake.Items()[1].HeadSHA
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") {
			return false
		}
		w.WriteHeader(503)
		return true
	})
	p.finish("success")
	p.look()
	p.shows(pr, "**Pit is merging this pull request.**")
	p.fake.Push(pr)
	p.say(pr, "/pit hold wait")
	p.shows(pr, "It is too late.", "**Pit is merging this pull request.**")
	p.fake.Fault(nil)
	p.look()
	if got := p.fake.Commit(p.main()).Parents[1]; got != head {
		t.Fatalf("landed %s, tested %s", got, head)
	}
	p.sync()
	p.shows(pr, "**Partly merged.**", "/pit queue ")
	p.shows(1, "**Pit: ACTIVE**")
}

func (p *pit) mainFails() {
	main := p.main()
	p.fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		return append(runs, githubtest.Run{ID: 99, Path: ".github/workflows/ci.yml", Event: "push", Branch: githubtest.DefaultBranch,
			SHA: main, Attempt: 1, Status: "completed", Conclusion: "failure"})
	})
}

func TestAC35_TheTargetBranchIsBroken(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	one, two := p.queued(), p.queued()
	p.look()
	p.mainFails()
	p.finish("failure")
	p.look()
	p.shows(one, in, "**The queue is paused**, because the target branch fails its own workflows", "/actions/runs/99")
	p.shows(two, in, "**The queue is paused**")
	p.look()
	if got := p.results(); got != "dropped" {
		t.Fatalf("results = %q", got)
	}
	p.say(two, "/pit queue repair")
	p.shows(two, "goes first")
	p.look()
	p.shows(two, "The workflows test")
	p.shows(one, "**The queue is paused**")
	p.finish("success")
	p.look()
	p.sync()
	p.shows(two, "**Merged by Pit**")
	p.hides(one, "paused")
	p.shows(one, in, "The workflows test")
	if got := p.results(); got != "dropped,landed," {
		t.Fatalf("results = %q", got)
	}
}

func TestARepairThatFails(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.open(true, "Requirement: #1")
	p.say(pr, "/pit queue repair")
	p.shows(pr, "Put this pull request into the queue first.")
	p.reacted(pr, "confused")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.say(pr, "/pit queue repair")
	p.shows(pr, "the queue is not paused by a broken target branch")
	p.reacted(pr, "confused")
	p.look()
	p.mainFails()
	p.finish("failure")
	p.look()
	p.say(pr, "/pit queue repair")
	p.reacted(pr, "+1")
	p.look()
	p.finish("failure")
	p.look()
	p.shows(pr, out, "`ci.yml` failed")
	if got := p.one(`SELECT count(*)::text FROM pauses WHERE ended_at IS NULL`); got != "1" {
		t.Fatalf("%s pauses", got)
	}
}

func TestAHealthyTargetBranch(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	one := p.queued()
	p.look()
	p.finish("failure")
	p.look()
	p.shows(one, out, "Pit does not know if the target branch passes it")
	p.fake.PushTo(githubtest.DefaultBranch, "from a person")
	p.finish("success")
	two := p.queued()
	p.look()
	p.finish("failure")
	p.look()
	p.shows(two, out, "`ci.yml` failed")
	p.hides(two, "does not know")
}

func TestResume(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.say(pr, "/pit resume now")
	p.shows(pr, "Write only `/pit resume`.")
	p.reacted(pr, "confused")
	p.say(pr, "/pit resume")
	p.shows(pr, "The queue is not paused.")
	p.reacted(pr, "+1")
	p.look()
	p.mainFails()
	p.finish("failure")
	p.look()
	p.fake.PushTo(githubtest.DefaultBranch, "a repair")
	p.look()
	p.shows(pr, "**The queue is paused**")
	p.say(1, "/pit resume") // on any issue
	p.shows(1, "The queue goes on.")
	p.reacted(1, "+1")
	p.passes()
	if got := p.results(); got != "dropped,landed" {
		t.Fatalf("results = %q", got)
	}
	if got := p.one(`SELECT ended_by FROM pauses`); got != "boss" {
		t.Fatalf("ended by %q", got)
	}
}

func TestGitHubRefusesTheLanding(t *testing.T) {
	for _, times := range []int{2, 100} {
		p := start(t)
		p.approved("Users can log in")
		pr := p.queued()
		p.look()
		main, count := p.main(), 0
		p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") || count >= times {
				return false
			}
			count++
			w.WriteHeader(422)
			return true
		})
		p.finish("success")
		p.look()
		p.look()
		if times == 2 {
			if p.main() == main || p.results() != "landed" {
				t.Fatalf("results = %q", p.results())
			}
			continue
		}
		p.shows(pr, in, "**The queue is paused**, because GitHub did not let Pit change the target branch.")
		if count != 5 || p.main() != main {
			t.Fatalf("%d requests", count)
		}
	}
}

func TestTheTargetBranchLosesCommits(t *testing.T) {
	for _, to := range []string{"other", ""} {
		p := start(t)
		p.approved("Users can log in")
		p.fake.PushTo("other", "another history")
		pr := p.queued()
		p.look()
		p.fake.Before(func(r *http.Request) {
			if r.Method == "PATCH" && strings.Contains(r.URL.Path, "/git/refs/") {
				p.fake.Rewrite(githubtest.DefaultBranch, p.fake.Branches()[to])
			}
		})
		p.finish("success")
		p.look()
		p.shows(pr, in, "**The queue is paused**, because the target branch lost commits, or it is gone.")
		if got := p.main(); got != p.fake.Branches()[to] {
			t.Fatalf("main = %q", got)
		}
	}
}

func TestMergedWithTheButton(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.edit(pr, func(it *domain.Item) { it.State = domain.Merged })
	p.look()
	p.shows(pr, "**Merged without the queue**")
	p.hides(pr, in)
}

// Somebody pushes on top of the landing before Pit can see its result.
func TestAC6_TheAnswerIsLostAndTheBranchGoesOn(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.queued()
	p.look()
	tested := p.fake.Branches()[p.branches()[0]]
	top := ""
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") {
			return false
		}
		p.fake.Do(&silent{header: http.Header{}}, r)
		w.WriteHeader(502)
		return true
	})
	p.fake.Before(func(r *http.Request) {
		if top == "" && p.main() == tested {
			top = p.fake.PushTo(githubtest.DefaultBranch, "from a person")
		}
	})
	p.finish("success")
	p.look()
	if top == "" || p.main() != top || !slices.Equal(p.fake.Commit(top).Parents, []string{tested}) || p.results() != "landed" {
		t.Fatalf("main = %s, results = %q", p.main(), p.results())
	}
}

// holdLanding stops the move of the target branch with an outage. The returned function ends it.
func (p *pit) holdLanding() (release func()) {
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") {
			return false
		}
		w.WriteHeader(503)
		return true
	})
	return func() { p.fake.Fault(nil) }
}

func TestANewerTextBecomesActiveDuringTheLanding(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.queued()
	p.look()
	p.finish("success")
	release := p.holdLanding()
	p.look()
	p.edit(1, func(it *domain.Item) { it.Body += " with a phone" })
	p.say(1, "/pit approve "+p.code(1, "approve")+" baseline")
	p.shows(1, "**Pit: ACTIVE**", "with a phone")
	release()
	p.look()
	if got := p.results(); got != "landed" {
		t.Fatalf("results = %q", got)
	}
	p.shows(1, "**Pit: ACTIVE**", "with a phone")
}

func TestARepairThatCannotLand(t *testing.T) {
	for _, history := range []bool{false, true} {
		p := start(t)
		p.approved("Users can log in")
		p.fake.PushTo("other", "another history")
		pr := p.queued()
		p.look()
		p.mainFails()
		p.finish("failure")
		p.look()
		p.say(pr, "/pit queue repair")
		p.look()
		want := "GitHub did not let Pit change the target branch"
		if history {
			want = "the target branch lost commits"
			p.fake.Before(func(r *http.Request) {
				if r.Method == "PATCH" && strings.Contains(r.URL.Path, "/git/refs/") {
					p.fake.Rewrite(githubtest.DefaultBranch, p.fake.Branches()["other"])
				}
			})
		}
		p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") {
				return false
			}
			w.WriteHeader(422)
			return true
		})
		p.finish("success")
		p.look()
		p.look()
		p.shows(pr, in, "**The queue is paused**, because "+want)
		if got := p.results(); got != "dropped,dropped" {
			t.Fatalf("results = %q", got)
		}
	}
}

func TestTheIssueOfAnActiveRequirementIsGone(t *testing.T) {
	p := start(t)
	n := p.issue("Users can log in")
	p.say(n, "/pit approve "+p.code(n, "approve")+" baseline")
	p.fake.Delete(n)
	p.queued()
	p.passes()
	p.look()
	p.look()
	if got := p.results(); got != "landed" {
		t.Fatalf("results = %q", got)
	}
}

// After the decision to land, the author names one more requirement.
func TestARequirementThatNobodySaw(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	other := p.approved("Users can log out")
	pr := p.queued()
	p.look()
	p.finish("success")
	release := p.holdLanding()
	p.look()
	p.fake.Edit(pr, func(it *domain.Item) { it.Body += "\n\nRequirement: #2" })
	release()
	p.look()
	p.sync()
	p.shows(pr, "**Merged by Pit**")
	p.shows(1, "**Pit: ACTIVE**")
	p.shows(other, "**Pit: APPROVED**")
}

func TestOneWrongNotFound(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	moved, lost := false, false
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PATCH" {
			moved = true
		}
		if !moved || lost || !strings.HasSuffix(r.URL.Path, "/git/ref/heads/"+githubtest.DefaultBranch) {
			return false
		}
		lost = true
		w.WriteHeader(404)
		return true
	})
	p.finish("success")
	p.look()
	p.sync()
	p.shows(pr, "**Merged by Pit**")
	if got := p.results(); !lost || got != "landed" {
		t.Fatalf("results = %q", got)
	}
}

// Pit merged one commit, and an admin merges the newer ones with the button.
func TestPartlyTested(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.finish("success")
	release := p.holdLanding()
	p.look()
	p.fake.Push(pr)
	release()
	p.look()
	p.edit(pr, func(it *domain.Item) { it.State = domain.Merged })
	p.shows(pr, "**Partly tested.**")
	p.hides(pr, "**Merged by Pit**")
}

// mergeSeenFirst lands the pull request, but the answer of GitHub is lost. The webhook of the merge comes first.
func (p *pit) mergeSeenFirst() {
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "PATCH" || !strings.Contains(r.URL.Path, "/git/refs/") {
			return false
		}
		p.fake.Do(&silent{header: http.Header{}}, r)
		w.WriteHeader(502)
		return true
	})
	for p.fake.Items()[1].State == domain.Open {
		if _, err := p.sql.Exec(p.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind = 'test'`); err != nil {
			p.Fatal(err)
		}
		if _, err := p.tests.Once(p.Context()); err != nil {
			p.Fatal(err)
		}
	}
	p.sync()
}

// During the landing, the approver approves a newer text. This landing was not about it, so only the old text becomes active.
func TestANewerTextIsApprovedDuringTheLanding(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.finish("success")
	release := p.holdLanding()
	p.look()
	p.edit(1, func(it *domain.Item) { it.Body += " with a phone" })
	p.say(1, "/pit approve "+p.code(1, "approve"))
	release()
	p.mergeSeenFirst()
	p.shows(1, "**Pit: APPROVED**", "with a phone")
	p.look()
	p.shows(pr, "**Merged by Pit**")
	p.shows(1, "**Pit: ACTIVE**", "#1.1  Users can log in")
	p.hides(1, "with a phone")
}

// GitHub shows the merge before Pit reads the target branch back.
func TestTheMergeIsSeenFirst(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.queued()
	p.look()
	p.finish("success")
	p.mergeSeenFirst()
	p.shows(pr, "**Pit is merging this pull request.**")
	p.hides(pr, "without the queue")
	p.look()
	p.shows(pr, "**Merged by Pit**")
	p.shows(1, "**Pit: ACTIVE**")
}
