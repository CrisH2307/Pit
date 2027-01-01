package approval_test

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/approval"
	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/draft"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/intake"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

const boss = "boss" // the only approver

type pit struct {
	*testing.T
	fake   *githubtest.Server
	sql    *pgxpool.Pool
	poller *intake.Poller
	runner *jobs.Runner
}

// start runs Pit without an AI on an empty repository. The first scan is done.
func start(t *testing.T) *pit {
	url := testdb.URL(t)
	log := slog.New(slog.DiscardHandler)
	db, err := store.Open(t.Context(), url, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	sql, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sql.Close)
	fake := githubtest.New(t)
	gh, err := github.New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	isApprover := func(login string) bool { return login == boss }
	p := &pit{
		T: t, fake: fake, sql: sql,
		poller: &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log},
		runner: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
			store.Refresh:     intake.Refresh(gh, db),
			store.Comment:     comment.Write(gh, db, nil),
			store.Check:       comment.Check,
			store.Draft:       draft.Run(db, nil, isApprover),
			store.RunCommands: command.Run(gh, db, isApprover, approval.Commands, log),
		}},
	}
	p.sync()
	return p
}

func (p *pit) exec(sql string) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), sql); err != nil {
		p.Fatal(err)
	}
}

// sync brings the database and the comments up to date with GitHub.
func (p *pit) sync() {
	p.Helper()
	if err := p.poller.Poll(p.Context(), true); err != nil {
		p.Fatal(err)
	}
	for range 500 {
		p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind <> 'draft'`)
		worked, err := p.runner.Once(p.Context())
		if err != nil {
			p.Fatal(err)
		}
		if !worked {
			return
		}
	}
	p.Fatal("the jobs never end")
}

func (p *pit) open(isPR bool, body string) int {
	n := p.fake.Open("Title", isPR)
	p.edit(n, body)
	return n
}

func (p *pit) edit(n int, body string) {
	p.fake.Edit(n, func(it *domain.Item) { it.Body = body })
	p.sync()
}

// issue opens an issue with its own clauses.
func (p *pit) issue(more string, clauses ...string) int {
	return p.open(false, more+"\n# Requirements\n- "+strings.Join(clauses, "\n- "))
}

func (p *pit) merge(n int, branch string) {
	p.fake.Edit(n, func(it *domain.Item) { it.State, it.BaseBranch = domain.Merged, branch })
	p.sync()
}

func (p *pit) say(n int, author, text string) {
	p.fake.AddComment(n, author, text)
	p.sync()
}

// text returns Pit's comment.
func (p *pit) text(n int) string {
	p.Helper()
	for _, c := range p.fake.Comments(n) {
		if c.Author == githubtest.Bot {
			return c.Body
		}
	}
	p.Fatalf("no comment on %d", n)
	return ""
}

func (p *pit) reacted(n int, want string) {
	p.Helper()
	if got := p.fake.Reaction(n); got != want {
		p.Fatalf("the newest command on %d has the reaction %q, want %q", n, got, want)
	}
}

func (p *pit) shows(n int, parts ...string) {
	p.Helper()
	text := p.text(n)
	for _, part := range parts {
		if !strings.Contains(text, part) {
			p.Fatalf("the comment on %d has no %q:\n%s", n, part, text)
		}
	}
}

var codeInText = regexp.MustCompile("`/pit approve ([a-z2-7]{8})[ `]")

func (p *pit) code(n int) string {
	p.Helper()
	m := codeInText.FindStringSubmatch(p.text(n))
	if m == nil {
		p.Fatalf("no code in the comment on %d:\n%s", n, p.text(n))
	}
	return m[1]
}

func (p *pit) approve(n int, more string) { p.Helper(); p.say(n, boss, "/pit approve "+p.code(n)+more) }

// active returns all clauses that count, like "1.1 text".
func (p *pit) active() string {
	p.Helper()
	var s string
	if err := p.sql.QueryRow(p.Context(), `
		SELECT coalesce(string_agg(number || '.' || position || ' ' || text, ', ' ORDER BY number, position), '')
		FROM clauses c JOIN requirements r ON r.id = requirement_id JOIN work_items w ON w.id = work_item_id
		WHERE activated_at IS NOT NULL AND retired_at IS NULL`).Scan(&s); err != nil {
		p.Fatal(err)
	}
	return s
}

func (p *pit) mustHave(want string) {
	p.Helper()
	if got := p.active(); got != want {
		p.Fatalf("active clauses: %q, want %q", got, want)
	}
}

const main = githubtest.DefaultBranch

func TestAC30_MergeActivatesOnlyApprovedClauses(t *testing.T) {
	p := start(t)
	one := p.issue("", "a", "b")
	draft := p.issue("", "nobody approved this")
	pr := p.open(true, fmt.Sprintf("Requirement: #%d, #%d", one, draft))
	p.shows(one, "DRAFT", "#1.2  b")
	p.shows(pr, "Requirement #1: a draft", "Requirement #2: a draft")
	p.approve(one, "")
	p.shows(one, "APPROVED", "Last command: Approved the draft")
	p.reacted(one, "+1")
	p.shows(pr, "Requirement #1: approved")
	p.mustHave("")
	p.merge(pr, main)
	p.mustHave("1.1 a, 1.2 b")
	p.shows(one, "ACTIVE", "#1.2  b")
	p.shows(pr, "Requirement #1: active", "had no approval at the merge")
	p.shows(draft, "DRAFT")

	// The new issue replaces one of the two clauses.
	next := p.issue("Supersedes: #1.2", "c")
	p.shows(next, "#4.1  c", "Replaces #1.2: b")
	p.approve(next, "")
	p.mustHave("1.1 a, 1.2 b")
	p.merge(p.open(true, "Requirement: #4"), main)
	p.mustHave("1.1 a, 4.1 c")
	p.shows(one, "#1.1  a", "#1.2  RETIRED: b")

	for _, r := range p.fake.Requests() {
		if strings.Contains(r, "/git/") || strings.Contains(r, "/merge") {
			t.Fatalf("Pit used a branch: %s", r)
		}
	}
}

// If Pit stops in the middle, the new clause is not active and the old one is not retired.
func TestAC30_ReplacementIsOneStep(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "old"), " baseline")
	next := p.issue("Supersedes: #1.1", "new")
	p.approve(next, "")
	pr := p.open(true, "Requirement: #2")
	p.exec(`CREATE FUNCTION fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'stop'; END $$`)
	p.exec(`CREATE TRIGGER fail BEFORE UPDATE ON clauses FOR EACH ROW EXECUTE FUNCTION fail()`)
	p.merge(pr, main)
	p.mustHave("1.1 old")
	p.exec(`DROP TRIGGER fail ON clauses`)
	p.exec(`UPDATE jobs SET state = 'pending', attempts = 0 WHERE state = 'failed'`)
	p.sync()
	p.mustHave("2.1 new")
}

func TestAC30_WhatActivatesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		branch string
		before func(p *pit) // after the approval and before the merge
		want   string       // in the comment on the pull request
	}{
		"other branch":  {"Requirement: #1", "feature", nil, "another branch than the target branch"},
		"edited issue":  {"Requirement: #1", main, func(p *pit) { p.clause(1, "other") }, "a draft that nobody approved yet"},
		"no link":       {"It closes #1", main, nil, "names no requirement"},
		"hidden link":   {"<!-- Requirement: #1 -->", main, nil, "names no requirement"},
		"link in code":  {"```\nRequirement: #1\n```", main, nil, "names no requirement"},
		"quoted link":   {"> Requirement: #1", main, nil, "names no requirement"},
		"wrong number":  {"Requirement: #99", main, nil, "#99: not found"},
		"pull request":  {"Requirement: #2", main, nil, "#2: not found"},
		"only a clause": {"Requirement: #1.1", main, nil, "names no requirement"},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approve(p.issue("", "a"), "")
			pr := p.open(true, tc.body)
			if tc.before != nil {
				tc.before(p)
			}
			p.merge(pr, tc.branch)
			p.mustHave("")
			p.shows(pr, tc.want)
			// The link is fixed now.
			p.edit(pr, "Requirement: #1")
			p.mustHave("")
		})
	}
}

// clause replaces the text of an issue with one clause.
func (p *pit) clause(n int, text string) { p.edit(n, "# Requirements\n- "+text) }

func TestApprovalIsForOneText(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	old := p.code(n)
	pr := p.open(true, "Requirement: #1")
	// The issue changes on GitHub, and the command comes before Pit sees the new text.
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "# Requirements\n- evil" })
	p.say(n, boss, "/pit approve "+old)
	p.shows(n, "DRAFT", "evil", "because the issue changed after this draft")
	if p.code(n) == old {
		t.Fatal("two texts have the same code")
	}
	p.say(n, boss, "/pit approve "+old)
	p.shows(n, "DRAFT", "not the code of the newest draft")

	p.approve(n, "")
	p.shows(n, "APPROVED")
	p.edit(n, "# Requirements\n- evil <!-- a note -->") // The visible text is the same.
	p.shows(n, "APPROVED")
	p.clause(1, "a")
	p.shows(n, "DRAFT")
	p.clause(1, "evil") // The approval does not come back.
	p.shows(n, "DRAFT")
	p.shows(pr, "a draft that nobody approved yet")
	p.merge(pr, main)
	p.mustHave("")
}

func TestAC26_StrangerChangesNothing(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), " baseline")
	n := p.issue("", "b")
	before := p.text(n)
	p.say(n, "stranger", "/pit approve "+p.code(n)+" baseline")
	p.say(n, "stranger", "/pit retire #1.1 because")
	p.mustHave("1.1 a")
	if p.text(n) != before {
		t.Fatalf("the comment changed: %s", p.text(n))
	}
}

func TestAC33_BaselineNeedsNoPullRequest(t *testing.T) {
	p := start(t)
	n := p.issue("Label: baseline", "a") // Pit never reads labels.
	p.mustHave("")
	p.approve(n, " baseline")
	p.mustHave("1.1 a")
	p.clause(1, "b")
	p.shows(n, "ACTIVE", "#1.1  a", "An edit of this issue does not change them")
	p.mustHave("1.1 a")
	p.say(n, boss, "/pit approve aaaaaaaa")
	p.shows(n, "were already active")
	p.reacted(n, "confused")
	p.mustHave("1.1 a")
}

func TestApprovalAfterTheMerge(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	pr := p.open(true, "Requirement: #1")
	p.merge(pr, main)
	p.shows(pr, "had no approval at the merge")
	p.approve(n, "")
	p.mustHave("")
	p.shows(n, "pull request #2 was merged before that", " baseline`")
	m := regexp.MustCompile("write `(/pit approve [a-z2-7]{8} baseline)`").FindStringSubmatch(p.text(n))
	p.say(n, boss, m[1])
	p.mustHave("1.1 a")
	// The first command was not enough, so it must not look like a success.
	var got []string
	for _, c := range p.fake.Comments(n) {
		got = append(got, c.Reactions...)
	}
	if !slices.Equal(got, []string{"confused", "+1"}) {
		t.Fatalf("reactions = %q", got)
	}
}

func TestTwoPullRequestsForOneIssue(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), "")
	first, second := p.open(true, "Requirement: #1"), p.open(true, "- requirement: #1.")
	p.merge(first, main)
	p.merge(second, main)
	p.mustHave("1.1 a")
	p.shows(second, "#1: active")
}

func TestReplacing(t *testing.T) {
	p := start(t)
	p.issue("", "a", "b")
	early := p.issue("Supersedes: #1.1", "c")
	p.shows(early, "Not analysed", "#1.1, which is not an active clause", "tries again later")
	p.approve(1, " baseline")
	p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
	p.sync()
	p.shows(early, "Replaces #1.1: a")
	other := p.issue("supersedes: #1.2 #1.1", "d")
	p.approve(early, "")
	p.approve(other, " baseline")
	p.shows(other, "requirement #2 already replaces one of the same clauses")
	p.mustHave("1.1 a, 1.2 b")
	p.say(1, boss, "/pit retire #1.1 old")
	p.edit(early, "# Requirements\n- c") // Its approval is out of date, so it does not block the other one.
	p.approve(other, " baseline")
	p.shows(other, "clause #1.1 is not active any more")
	p.mustHave("1.2 b")
}

// The state of the issue is the same after each step, so only the words show that the comment is current.
func TestPullRequestFollowsTheRules(t *testing.T) {
	p := start(t)
	n := p.issue("", "old rule", "second rule")
	pr := p.open(true, "Requirement: #1")
	if strings.Contains(p.text(pr), "old rule") {
		t.Fatal("a draft is shown")
	}
	p.approve(n, " baseline")
	p.shows(pr, "#1: active", "#1.1  old rule", "#1.2  second rule")
	p.say(n, boss, "/pit retire #1.2 not needed")
	p.shows(pr, "#1: active", "#1.1  old rule")
	if strings.Contains(p.text(pr), "second rule") {
		t.Fatal(p.text(pr))
	}
	next := p.issue("Supersedes: #1.1", "new rule")
	p.approve(next, "")
	other := p.open(true, fmt.Sprintf("Requirement: #%d", next))
	p.shows(other, "new rule", "Replaces #1.1 after the merge: old rule")
}

func TestRetire(t *testing.T) {
	p := start(t)
	n := p.issue("", "a", "b")
	p.approve(n, " baseline")
	for text, answer := range map[string]string{
		"/pit retire":          "Write `/pit retire",
		"/pit retire #1.1":     "Write `/pit retire",
		"/pit retire 1.1 old":  "Write `/pit retire",
		"/pit retire #1.3 old": "#1.3 is not an active clause",
		"/pit retire #1.1 " + strings.Repeat("x", 501): "longer than 500",
	} {
		p.say(n, boss, text)
		p.shows(n, "Nothing was retired", answer)
		p.mustHave("1.1 a, 1.2 b")
	}
	other := p.issue("", "c")
	p.say(other, boss, "/pit retire #1.1 not needed any more")
	p.reacted(other, "+1")
	p.shows(other, "Clause #1.1 is retired")
	p.shows(n, "ACTIVE", "#1.1  RETIRED: a")
	p.mustHave("1.2 b")
	var reason string
	if err := p.sql.QueryRow(t.Context(), `SELECT retired_reason FROM clauses WHERE retired_at IS NOT NULL`).Scan(&reason); err != nil || reason != "not needed any more" {
		t.Fatalf("reason %q, %v", reason, err)
	}
	p.say(other, boss, "/pit retire #1.1 again")
	p.reacted(other, "confused")
	p.shows(other, "not an active clause")
	p.say(other, boss, "/pit retire #1.2 old")
	p.shows(n, "RETIRED** requirement #1", "No clause counts")
}

func TestApproveAnswers(t *testing.T) {
	p := start(t)
	n, pr := p.issue("", "a"), p.open(true, "")
	empty := p.open(false, "no list and no AI")
	code := p.code(n)
	for _, tc := range []struct {
		number       int
		text, answer string
	}{
		{n, "/pit approve", "Write `/pit approve"},
		{n, "/pit approve " + code + " now", "Write `/pit approve"},
		{n, "/pit approve " + code + " baseline now", "Write `/pit approve"},
		{pr, "/pit approve " + code, "Approve on the issue"},
		{empty, "/pit approve " + code, "has no draft"},
	} {
		p.say(tc.number, boss, tc.text)
		p.shows(tc.number, tc.answer)
	}
	p.mustHave("")
	p.say(n, boss, "/pit approve "+strings.ToUpper(code)+" Baseline")
	p.mustHave("1.1 a")
}

// Two changes at the same moment decide one after the other.
func TestChangesWaitForEachOther(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), " baseline")
	next := p.issue("", "b")
	pr := p.open(true, "Requirement: #2")
	code := p.code(next)
	for name, change := range map[string]func(){
		"approve": func() { p.say(next, boss, "/pit approve "+code) },
		"retire":  func() { p.say(next, boss, "/pit retire #1.1 old") },
		"merge":   func() { p.merge(pr, main) },
	} {
		hold, err := p.sql.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hold.Exec(t.Context(), `SELECT pg_advisory_xact_lock(7481003)`); err != nil {
			t.Fatal(err)
		}
		var done sync.WaitGroup
		done.Go(change)
		waits := false
		for range 200 {
			if err := p.sql.QueryRow(t.Context(), `
				SELECT EXISTS (SELECT FROM pg_locks WHERE locktype = 'advisory' AND objid = 7481003 AND NOT granted)`).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			if waits {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		hold.Rollback(t.Context())
		done.Wait()
		if !waits {
			t.Errorf("%s does not wait", name)
		}
	}
}

// The merge comes after the edit, but before Pit has a draft of the new text.
func TestMergeBeforeTheNewDraft(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), "")
	pr := p.open(true, "Requirement: #1")
	delete(p.runner.Handlers, store.Draft)
	p.clause(1, "b")
	p.shows(1, "Rechecking")
	p.shows(pr, "the approval is out of date")
	p.merge(pr, main)
	p.mustHave("")
}

func TestLinksOfAMergedPullRequestStay(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), "")
	p.issue("", "b")
	pr := p.open(true, "Requirement: #1")
	p.merge(pr, main)
	p.edit(pr, "Requirement: #2")
	p.shows(pr, "Requirement #1: active")
	if strings.Contains(p.text(pr), "#2") {
		t.Fatalf("a new link after the merge: %s", p.text(pr))
	}
}

func TestOldApprovalDoesNotBlockAReplacement(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), " baseline")
	first, second := p.issue("Supersedes: #1.1", "b"), p.issue("Supersedes: #1.1", "c")
	p.approve(first, "")
	p.approve(second, "")
	p.shows(second, "requirement #2 already replaces")
	p.clause(first, "other")
	p.approve(second, " baseline")
	p.mustHave("3.1 c")
}

func TestClosedAndOpenAgainStaysApproved(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	p.approve(n, "")
	for _, state := range []domain.State{domain.Closed, domain.Open} {
		p.fake.Edit(n, func(it *domain.Item) { it.State = state })
		p.sync()
		p.shows(n, "APPROVED")
	}
}

// Pit sees the approval and the merge in the same poll. The real order counts.
func TestApproveAndMergeInOnePoll(t *testing.T) {
	for i := range 4 {
		approvedFirst, commandJobFirst := i%2 == 0, i/2 == 0
		p := start(t)
		n := p.issue("", "a")
		if commandJobFirst {
			p.say(n, boss, "/pit hello") // Now the job for the commands of this issue is older than the one of the merge.
		}
		pr := p.open(true, "Requirement: #1")
		text := "/pit approve " + p.code(n)
		if approvedFirst {
			p.fake.AddComment(n, boss, text)
		}
		p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Merged })
		if !approvedFirst {
			p.fake.AddComment(n, boss, text)
		}
		p.sync()
		if approvedFirst {
			p.mustHave("1.1 a")
			p.shows(n, "ACTIVE")
			p.shows(pr, "Requirement #1: active")
		} else {
			p.mustHave("")
			p.shows(n, "APPROVED")
			p.shows(pr, "had no approval at the merge")
			p.approve(n, " baseline")
			p.mustHave("1.1 a")
		}
	}
}

func TestEditAndMergeInOnePoll(t *testing.T) {
	p := start(t)
	pr := p.open(true, "Requirement: #2") // Its job runs before the one of the issue.
	n := p.issue("", "a")
	p.approve(n, "")
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "# Requirements\n- evil" })
	p.merge(pr, main)
	p.mustHave("")
	p.shows(n, "DRAFT", "evil")
}

func TestPullRequestThatWasLostIsNotMergedAgain(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	pr := p.open(true, "Requirement: #1")
	p.merge(pr, main)
	p.approve(n, "")
	p.exec(`INSERT INTO snapshots (work_item_id, seq, is_pr, state, title, body, html, author, head_sha, base_branch)
		SELECT work_item_id, seq + 1, is_pr, 'gone', title, body, html, author, head_sha, base_branch
		FROM snapshots WHERE state = 'merged'`)
	p.sync()
	p.mustHave("")
}

// A draft of an older text comes late. It must not replace the approved one.
func TestLateDraftOfAnOldText(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	late := p.runner.Handlers[store.Draft]
	var save func(pgx.Tx) error
	p.runner.Handlers[store.Draft] = func(_ context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		var err error
		save, err = late(t.Context(), j)
		return func(pgx.Tx) error { return nil }, err
	}
	p.clause(n, "b")
	p.runner.Handlers[store.Draft] = late
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "\n# Requirements\n- a" })
	p.sync()
	p.approve(n, "")
	if err := pgx.BeginFunc(t.Context(), p.sql, save); err != nil {
		t.Fatal(err)
	}
	p.sync()
	p.exec(`UPDATE jobs SET state = 'pending', wanted_rev = wanted_rev + 1 WHERE kind = 'comment'`)
	p.sync()
	p.shows(n, "APPROVED", "#1.1  a")
}

func TestNewDraftDoesNotEndAnApproval(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), " baseline")
	n := p.issue("Supersedes: #1.1", "b")
	p.approve(n, "")
	p.say(1, boss, "/pit retire #1.1 old")
	for _, state := range []domain.State{domain.Closed, domain.Open} {
		p.fake.Edit(n, func(it *domain.Item) { it.State = state })
		p.sync()
	}
	p.shows(n, "APPROVED")
	p.merge(p.open(true, "Requirement: #2"), main)
	p.mustHave("2.1 b")
}

// The approved clauses were written by an AI, which is not there any more. Opening the issue again must not end the approval.
func TestApprovalStaysWithoutTheAI(t *testing.T) {
	p := start(t)
	n := p.issue("", "a")
	p.exec(`UPDATE requirements SET by_ai = true`)
	p.approve(n, "")
	for _, state := range []domain.State{domain.Closed, domain.Open} {
		p.fake.Edit(n, func(it *domain.Item) { it.State = state })
		p.sync()
	}
	p.shows(n, "APPROVED")
}

func TestDeletedIssueDoesNotBlockAReplacement(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a"), " baseline")
	first, second := p.issue("Supersedes: #1.1", "b"), p.issue("Supersedes: #1.1", "c")
	p.approve(first, "")
	p.fake.Delete(first)
	p.sync()
	p.approve(second, " baseline")
	p.mustHave("3.1 c")
}

func TestUnreadableSupersedes(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", "a", "b"), " baseline")
	n := p.issue("Supersedes: #1.1 and #1.2", "c")
	p.shows(n, "Not analysed", "cannot read the line that begins with Supersedes")
}
