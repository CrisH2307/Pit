package compare_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/ai"
	"github.com/CrisH2307/Pit/engine/internal/approval"
	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/compare"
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

type clause struct{ ID, Text string }

type call struct {
	ai.Question
	New, Old []clause
}

// model finds a clash if one text contains "delete" and the other one "keep". It can also give a fixed answer.
type model struct {
	calls   []call
	blind   bool
	answer  *ai.Answer
	largest int // how many old clauses the budget allows. 0 is any number
}

func (m *model) Ask(_ context.Context, q ai.Question) (ai.Answer, error) {
	c := call{Question: q}
	if err := json.Unmarshal([]byte(q.Input), &c); err != nil {
		return ai.Answer{}, err
	}
	if m.largest != 0 && len(c.Old) > m.largest {
		return ai.Answer{Reason: store.TooExpensive}, nil
	}
	m.calls = append(m.calls, c)
	if m.answer != nil {
		if m.answer.Output != "" {
			if err := q.Check(m.answer.Output); err != nil {
				return ai.Answer{Reason: "the AI gave a wrong answer", Again: time.Minute}, nil
			}
		}
		return *m.answer, nil
	}
	clashes := []map[string]string{}
	for _, n := range c.New {
		for _, o := range c.Old {
			for _, w := range [][2]string{{"delete", "keep"}, {"keep", "delete"}} {
				if !m.blind && strings.Contains(n.Text, w[0]) && strings.Contains(o.Text, w[1]) && len(clashes) < 10 {
					clashes = append(clashes, map[string]string{
						"new": n.ID, "old": o.ID, "new_quote": w[0], "old_quote": w[1], "why": "They clash @everyone."})
				}
			}
		}
	}
	b, err := json.Marshal(map[string]any{"clashes": clashes})
	if err != nil {
		return ai.Answer{}, err
	}
	return ai.Answer{Output: string(b)}, q.Check(string(b))
}

type pit struct {
	*testing.T
	fake   *githubtest.Server
	db     *store.Store
	sql    *pgxpool.Pool
	poller *intake.Poller
	runner *jobs.Runner
	ai     *model
}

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
	m := &model{}
	p := &pit{
		T: t, fake: fake, db: db, sql: sql, ai: m,
		poller: &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log},
		runner: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
			store.Refresh:     intake.Refresh(gh, db),
			store.Comment:     comment.Write(gh, db, nil),
			store.Check:       comment.Check,
			store.Draft:       draft.Run(db, nil, isApprover),
			store.Compare:     compare.Run(db, m, isApprover),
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

// sync brings the database and the comments up to date with GitHub. Comparisons that wait for later stay.
func (p *pit) sync() {
	p.Helper()
	if err := p.poller.Poll(p.Context(), true); err != nil {
		p.Fatal(err)
	}
	p.work()
}

func (p *pit) work() {
	p.Helper()
	for range 900 {
		p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind NOT IN ('draft', 'compare')`)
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

func (p *pit) edit(n int, change func(it *domain.Item)) {
	p.Helper()
	p.fake.Edit(n, change)
	p.sync()
}

func list(more string, clauses []string) string {
	return more + "\n# Requirements\n- " + strings.Join(clauses, "\n- ")
}

// issue opens an issue with its own clauses.
func (p *pit) issue(more string, clauses ...string) int {
	p.Helper()
	n := p.fake.Open("Title", false)
	p.edit(n, func(it *domain.Item) { it.Body = list(more, clauses) })
	return n
}

func (p *pit) rewrite(n int, more string, clauses ...string) {
	p.Helper()
	p.edit(n, func(it *domain.Item) { it.Body = list(more, clauses) })
}

func (p *pit) state(n int, s domain.State) {
	p.Helper()
	p.edit(n, func(it *domain.Item) { it.State = s })
}

func (p *pit) say(n int, text string) {
	p.Helper()
	p.fake.AddComment(n, boss, text)
	p.sync()
}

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
	for _, part := range parts {
		if !strings.Contains(p.text(n), part) {
			p.Fatalf("the comment on %d has no %q:\n%s", n, part, p.text(n))
		}
	}
}

func (p *pit) hides(n int, parts ...string) {
	p.Helper()
	for _, part := range parts {
		if strings.Contains(p.text(n), part) {
			p.Fatalf("the comment on %d has %q:\n%s", n, part, p.text(n))
		}
	}
}

var codeInText = regexp.MustCompile("`/pit approve ([a-z2-7]{8})[ `]")

func (p *pit) approve(n int, more string) {
	p.Helper()
	m := codeInText.FindStringSubmatch(p.text(n))
	if m == nil {
		p.Fatalf("no code in the comment on %d:\n%s", n, p.text(n))
	}
	p.say(n, "/pit approve "+m[1]+more)
}

// asked fails if there were not n calls since the last look.
func (p *pit) asked(n int) {
	p.Helper()
	if len(p.ai.calls) != n {
		p.Fatalf("%d calls, want %d: %+v", len(p.ai.calls), n, p.ai.calls)
	}
	p.ai.calls = nil
}

const (
	keep   = "Invoices: keep for 7 years"
	remove = "Users can delete their account"
	warn   = "**Warning W1:** `#2.1` may clash with `#1.1`"
)

func TestAC16_NewIssueAgainstAnActiveClause(t *testing.T) {
	p := start(t)
	one := p.issue("", keep, "Something else")
	p.shows(one, "There is no other active or approved clause")
	p.approve(one, " baseline")
	p.asked(0)
	two := p.issue("", remove)
	p.asked(1)
	p.shows(two, "DRAFT", warn, "```\n#2.1  "+remove+"\n#1.1  "+keep+"\n\nWhy (written by AI): They clash @everyone.\n```", "Compared with 2 active or approved clauses. The AI can miss a clash.")
	p.hides(two, "Not compared", "safe", "no conflict")
	// A draft of a stranger does not reach other issues.
	p.hides(one, "Warning")
	p.approve(two, "")
	p.asked(0)
	p.shows(two, "APPROVED", warn)
	p.shows(one, "**Warning W1:** `#1.1` may clash with `#2.1`")
}

func TestAC16_TwoDrafts(t *testing.T) {
	p := start(t)
	one, two := p.issue("", keep), p.issue("", remove)
	p.asked(0)
	p.approve(one, "")
	p.asked(1) // the draft of the other issue
	p.shows(two, warn)
	p.hides(one, "Warning")
	p.approve(two, "")
	p.asked(0)
	p.shows(one, "**Warning W1:** `#1.1` may clash with `#2.1`")
	p.hides(one, "Not compared")
	p.hides(two, "Not compared")
}

func TestAC11_NoAnswerIsNeverGoodNews(t *testing.T) {
	for name, tc := range map[string]struct {
		answer ai.Answer
		want   string
	}{
		"slow":         {ai.Answer{Reason: "the AI took too long", Again: time.Minute}, "**Not compared** with `#1.1`, because the AI took too long."},
		"no budget":    {ai.Answer{Reason: "the AI budget for today is used up", Again: time.Hour}, "because the AI budget for today is used up."},
		"broken JSON":  {ai.Answer{Output: "All good!"}, "because the AI gave a wrong answer."},
		"wrong number": {ai.Answer{Output: `{"clashes": [{"new": "#2.1", "old": "#9.9", "new_quote": "delete", "old_quote": "keep", "why": "x"}]}`}, "not usable"},
		"wrong quote":  {ai.Answer{Output: `{"clashes": [{"new": "#2.1", "old": "#1.1", "new_quote": "remove", "old_quote": "keep", "why": "x"}]}`}, "not usable"},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approve(p.issue("", keep), " baseline")
			p.ai.answer = &tc.answer
			two := p.issue("", remove)
			p.shows(two, tc.want)
			p.hides(two, "Warning")
			if tc.answer.Again == 0 && tc.answer.Output != "All good!" {
				return
			}
			// Pit tries again, and the text goes away.
			p.ai.answer = nil
			p.exec(`UPDATE jobs SET run_after = now() WHERE kind = 'compare'`)
			p.work()
			p.shows(two, warn)
			p.hides(two, "Not compared", tc.want)
		})
	}
}

func TestWithoutAnAI(t *testing.T) {
	p := start(t)
	p.runner.Handlers[store.Compare] = compare.Run(p.db, nil, func(string) bool { return true })
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.shows(two, "**Not compared** with `#1.1`, because no AI is set up.")
	// The next start has an AI.
	p.runner.Handlers[store.Compare] = compare.Run(p.db, p.ai, func(string) bool { return true })
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.shows(two, warn)
	p.asked(1)
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.asked(0)
}

func TestWarningsDoNotDisappearByChance(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", "First", remove)
	p.shows(two, "**Warning W1:** `#2.2`")
	p.ai.blind = true

	// Only the position changes.
	p.rewrite(two, "", remove)
	p.shows(two, warn)
	p.hides(two, "earlier text")

	// The words change, and the AI does not find the clash again.
	p.rewrite(two, "", "Users may delete their profile")
	p.shows(two, "**W1** was open on an earlier text, and was not found again. Check it before you approve, or dismiss it.\n\n```\nEarlier text: "+remove+"\n#1.1: "+keep+"\n```")
	p.hides(two, "Warning W1")

	// It finds it after the next edit. That is a new warning, because its words are new.
	p.ai.blind = false
	p.rewrite(two, "", "Users may delete all")
	p.shows(two, "Warning W2", "Users may delete all\n#1.1")
	p.hides(two, "earlier text", "W1")

	// The earlier words come back with their number.
	p.rewrite(two, "", remove)
	p.shows(two, warn)
	p.hides(two, "earlier text", "W2")
	p.rewrite(two, "", "Users may delete all")
	p.shows(two, "Warning W2")
	p.hides(two, "earlier text", "W1")

	// While the AI is off, the old warning stays visible.
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.rewrite(two, "", "Users may delete a lot")
	p.shows(two, "**W2** was open on an earlier text. Check it", "Not compared")
	p.hides(two, "not found again")

	// An approver accepts the text.
	p.ai.answer, p.ai.blind = nil, true
	p.exec(`UPDATE jobs SET run_after = now() WHERE kind = 'compare'`)
	p.work()
	p.shows(two, "not found again")
	p.approve(two, "")
	p.hides(two, "W2")
	p.rewrite(two, "", "Another text")
	p.hides(two, "W2")

	// The words that had the warning are back.
	p.rewrite(two, "", "Users may delete all")
	p.shows(two, "Warning W2")
}

func TestWarningThatCameBackStays(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.ai.blind = true
	p.rewrite(two, "", "Another text")
	p.approve(two, "")
	p.hides(two, "W1")
	p.rewrite(two, "", remove)
	p.shows(two, warn)
	p.rewrite(two, "", "Users may delete their profile")
	p.shows(two, "**W1** was open on an earlier text")
}

func TestDecoyDoesNotHideAClash(t *testing.T) {
	for name, clauses := range map[string][]string{
		"below": {"Users can erase their account", "Admins can delete test invoices"},
		"above": {"Admins can delete test invoices", "Users can erase their account"},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approve(p.issue("", keep), " baseline")
			two := p.issue("", remove)
			p.rewrite(two, "", clauses...)
			p.shows(two, "**Warning W", "Admins can delete", "**W1** was open on an earlier text", "Earlier text: "+remove)
			p.hides(two, "Warning W1")
		})
	}
}

func TestUnchangedClauseDoesNotHideAClash(t *testing.T) {
	const other = "Admins can delete invoices"
	answer := func(position int) *ai.Answer {
		return &ai.Answer{Output: fmt.Sprintf(`{"clashes": [{"new": "#2.%d", "old": "#1.1", "new_quote": "delete", "old_quote": "keep", "why": "x"}]}`, position)}
	}
	for name, first := range map[string]*ai.Answer{"both had a warning": nil, "only the changed one had a warning": answer(1)} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approve(p.issue("", keep), " baseline")
			p.ai.answer = first
			two := p.issue("", remove, other)
			p.ai.answer = answer(2)
			p.rewrite(two, "", "Users can erase their account", other)
			p.shows(two, "**W1** was open on an earlier text", "**Warning W2:** `#2.2`")
		})
	}
}

func TestOneNewClauseForTwoOldOnes(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove, "Admins can delete invoices")
	p.rewrite(two, "", "Guests can delete a cart")
	p.shows(two, "**W1** was open", "**W2** was open", "Warning W3")
}

// The comment names every clause, also if the reason is the same as before.
func TestNotComparedIsUpToDate(t *testing.T) {
	p := start(t)
	p.runner.Handlers[store.Compare] = compare.Run(p.db, nil, func(string) bool { return true })
	one := p.issue("", keep)
	p.approve(one, " baseline")
	two := p.issue("", remove)
	p.shows(two, "`#1.1`, because")
	p.approve(p.issue("", "Another"), " baseline")
	p.shows(two, "`#3.1`, `#1.1`, because")
	p.shows(3, "**Not compared** with `#1.1`, because")
	p.say(two, "/pit retire #1.1 not needed")
	p.shows(two, "with `#3.1`, because")
	p.hides(3, "Not compared")
	four := p.issue("", "Approved and then closed")
	p.approve(four, "")
	p.shows(two, "`#4.1`")
	p.state(four, domain.Closed)
	p.hides(two, "`#4.1`")
	p.state(four, domain.Open)
	p.shows(two, "`#4.1`")
	p.rewrite(four, "", "A new draft")
	p.hides(two, "`#4.1`")
}

func TestActiveIssueStaysUpToDate(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, " baseline")
	p.hides(one, "There is no other")
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.approve(p.issue("", "Another"), "")
	p.edit(one, func(it *domain.Item) { it.Title = "New title" })
	p.hides(one, "There is no other", "Not compared") // The other issue says it.
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.shows(one, "**Not compared** with `#2.1`, because the AI is off.")
	p.ai.answer = nil
	p.exec(`UPDATE jobs SET run_after = now() WHERE kind = 'compare' AND work_item_id = (SELECT id FROM work_items WHERE number = 2)`)
	p.work()
	p.hides(one, "There is no other", "Not compared")
}

func TestActiveIssueSaysWhatWaits(t *testing.T) {
	p := start(t)
	for range 3 {
		p.approve(p.issue("", numbers(20)...), " baseline")
	}
	run := p.runner.Handlers[store.Compare]
	delete(p.runner.Handlers, store.Compare)
	four := p.issue("", remove)
	p.approve(four, " baseline")
	p.shows(four, "ACTIVE", "**Not compared yet** with `#3.1`")
	p.runner.Handlers[store.Compare] = run
	p.work()
	p.shows(four, "Compared with 60 active")
	p.hides(four, "Not compared")
}

func TestOldReasonGoesAway(t *testing.T) {
	p := start(t)
	p.runner.Handlers[store.Compare] = compare.Run(p.db, nil, func(string) bool { return true })
	p.approve(p.issue("", "First"), " baseline")
	p.approve(p.issue("", "Second"), " baseline")
	p.runner.Handlers[store.Compare] = compare.Run(p.db, p.ai, func(string) bool { return true })
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.asked(1)
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.approve(p.issue("", "Third"), " baseline")
	p.hides(1, "no AI is set up")
	p.hides(2, "no AI is set up")
}

// An AI server that is busy must not make Pit read all comments again and again.
// reads returns how many comments Pit reads because of a change.
func (p *pit) reads(do func()) int {
	before := len(p.fake.Requests())
	items := map[string]bool{}
	do()
	for _, r := range p.fake.Requests()[before:] {
		if m := comments.FindStringSubmatch(r); m != nil {
			items[m[1]] = true
		}
	}
	return len(items)
}

var comments = regexp.MustCompile(`/issues/(\d+)/comments`)

func TestFailureTouchesOnlyItsOwnComment(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	for range 5 {
		p.issue("", "A draft")
	}
	seven := p.issue("", "Another")
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.approve(p.issue("", "Last"), " baseline")
	p.approve(seven, "")
	if n := p.reads(func() {
		p.exec(`UPDATE jobs SET run_after = now() WHERE kind = 'compare' AND work_item_id = (SELECT id FROM work_items WHERE number = 7)`)
		p.work()
	}); n != 1 {
		t.Errorf("a failure reads %d comments, want 1", n)
	}
	if n := p.reads(func() { p.edit(1, func(it *domain.Item) { it.Title = "New title" }) }); n != 1 {
		t.Errorf("a new title of an active issue reads %d comments", n)
	}
}

func TestIncompleteAnswerShowsOnBothIssues(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, "")
	p.ai.answer = &ai.Answer{Output: `{"clashes": [{"new": "#2.1", "old": "#1.1", "new_quote": "remove", "old_quote": "keep", "why": "x"}]}`}
	two := p.issue("", remove)
	p.approve(two, "")
	p.shows(two, "not usable")
	p.shows(one, "not usable")
}

func TestReplacedClauseNeedsNoSecondComparison(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep, "Another"), " baseline")
	p.approve(p.issue("Supersedes: #1.1", remove), "")
	p.asked(1)
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.asked(0)
}

func TestEditIsNotComparedYet(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	run := p.runner.Handlers[store.Draft]
	delete(p.runner.Handlers, store.Draft)
	p.rewrite(two, "", "New")
	p.shows(two, "Rechecking", warn)
	p.hides(two, "Compared with")
	p.runner.Handlers[store.Draft] = run
	p.work()
	p.shows(two, "Compared with")
}

func TestSmallBudgetMakesSmallerGroups(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", numbers(20)...), " baseline")
	p.ai.largest = 6
	two := p.issue("", remove)
	p.shows(two, "Compared with 20 active")
	p.ai.largest = -1
	p.shows(p.issue("", remove), "because one analysis of this text can cost more")
}

func TestWhatClosesAWarning(t *testing.T) {
	for name, tc := range map[string]struct {
		do   func(p *pit)
		undo func(p *pit)
	}{
		"the old clause retires": {func(p *pit) { p.say(1, "/pit retire #1.1 not needed") }, nil},
		"the new issue supersedes it": {
			func(p *pit) { p.rewrite(2, "Supersedes: #1.1", remove) },
			func(p *pit) { p.rewrite(2, "", remove) }},
		"the new issue is closed": {
			func(p *pit) { p.state(2, domain.Closed) },
			func(p *pit) { p.state(2, domain.Open) }},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approve(p.issue("", keep), " baseline")
			p.issue("", remove)
			p.shows(2, warn)
			tc.do(p)
			p.hides(2, "W1")
			if tc.undo != nil {
				tc.undo(p)
				p.shows(2, warn)
			}
		})
	}
}

func TestSupersededClauseIsNotCompared(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("Supersedes: #1.1", remove)
	p.asked(0)
	p.shows(two, "There is no other active")
}

// One comparison is enough for two approved issues. Both comments must know about it.
func TestTheOtherIssueWasCompared(t *testing.T) {
	p := start(t)
	one, two := p.issue("", "First"), p.issue("", "Second")
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.approve(one, "")
	p.approve(two, "")
	p.state(one, domain.Closed)
	p.state(one, domain.Open)
	p.shows(one, "**Not compared** with `#2.1`")
	p.ai.calls, p.ai.answer = nil, nil
	p.exec(`UPDATE jobs SET run_after = now() WHERE kind = 'compare' AND work_item_id = (SELECT id FROM work_items WHERE number = 2)`)
	p.work()
	p.asked(1)
	p.shows(two, "Compared with 1 active")
	p.shows(one, "Compared with 1 active")
}

func TestApprovedClausesOfAClosedIssue(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, "")
	p.state(one, domain.Closed)
	two := p.issue("", remove)
	p.asked(0)
	p.shows(two, "There is no other")
	p.state(one, domain.Open)
	p.shows(two, warn)
	p.state(one, domain.Closed)
	p.hides(two, "W1", "Compared")
	p.state(one, domain.Open)
	p.shows(two, warn)
	p.fake.Delete(one)
	p.sync()
	p.hides(two, "W1")
}

// The active clauses of a closed issue count. A merge often closes the issue.
func TestActiveClausesOfAClosedIssue(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, "")
	pr := p.fake.Open("Title", true)
	p.edit(pr, func(it *domain.Item) { it.Body = "Requirement: #1" })
	p.state(one, domain.Closed)
	p.edit(pr, func(it *domain.Item) { it.State, it.BaseBranch = domain.Merged, githubtest.DefaultBranch })
	p.shows(one, "ACTIVE")
	three := p.issue("", remove)
	p.shows(three, "**Warning W1:** `#3.1` may clash with `#1.1`")
}

// numbers returns clauses with different texts.
func numbers(n int) (l []string) {
	for i := range n {
		l = append(l, fmt.Sprintf("Rule %d", i))
	}
	return l
}

func TestManyClausesWithAStop(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", append(numbers(19), keep)...), " baseline")
	for range 5 {
		p.approve(p.issue("", numbers(20)...), " baseline")
	}
	p.ai.calls = nil
	n := p.fake.Open("Title", false)
	p.fake.Edit(n, func(it *domain.Item) { it.Body = list("", []string{remove}) })
	if err := p.poller.Poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	for len(p.ai.calls) == 0 {
		if _, err := p.runner.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.work()
	p.shows(n, "Compared with 50 active", "**Not compared** with `#4.11`", "and 50 more, because the AI is off.")
	p.ai.answer = nil
	if err := p.db.CompareAgain(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.shows(n, "Compared with 120 active", "`#7.1` may clash with `#1.20`")
	var sizes []int
	seen := map[string]int{}
	for i, c := range p.ai.calls {
		sizes = append(sizes, len(c.Old))
		for _, o := range c.Old {
			if i != 1 { // the call without an answer
				seen[o.ID]++
			}
		}
	}
	if fmt.Sprint(sizes) != "[50 50 50 20]" || len(seen) != 120 || p.ai.calls[0].Old[0].ID != "#6.1" {
		t.Fatalf("groups %v, %d clauses, first %v", sizes, len(seen), p.ai.calls[0].Old[0])
	}
	for id, times := range seen {
		if times != 1 {
			t.Fatalf("%s was compared %d times", id, times)
		}
	}
	// Only a clause that is new needs a call.
	p.ai.calls = nil
	p.approve(p.issue("", "One more"), " baseline")
	for _, c := range p.ai.calls {
		if c.New[0].ID == "#7.1" && len(c.Old) != 1 {
			t.Fatalf("compared again with %d clauses", len(c.Old))
		}
	}
	p.shows(n, "Compared with 121 active")
}

func TestMoreThanTenWarnings(t *testing.T) {
	p := start(t)
	var rules []string
	for i := range 12 {
		rules = append(rules, fmt.Sprintf("%s, rule %d", keep, i))
	}
	p.approve(p.issue("", rules[:6]...), " baseline")
	p.approve(p.issue("", rules[6:]...), " baseline")
	n := p.issue("", remove)
	p.shows(n, "W10:", "no room for more")
	p.hides(n, "W11", "More warnings")
}

func TestWhoPays(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	n := p.issue("", remove)
	if c := p.ai.calls[0]; c.ByApprover || !c.Compare {
		t.Fatalf("a call for a stranger: %+v", c.Question)
	}
	p.approve(p.issue("", "Another"), " baseline")
	p.ai.calls = nil
	p.ai.answer = &ai.Answer{Reason: "the AI is off", Again: time.Hour}
	p.approve(p.issue("", "A third"), " baseline")
	p.ai.calls, p.ai.answer = nil, nil
	p.approve(n, "")
	if len(p.ai.calls) != 1 || !p.ai.calls[0].ByApprover {
		t.Fatalf("a call after the approval: %+v", p.ai.calls)
	}
}

func TestAnswerForAnOldText(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.exec(`DELETE FROM warnings`)
	var id int64
	if err := p.sql.QueryRow(t.Context(), `SELECT id FROM work_items WHERE number = 2`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	c, err := p.db.Comparison(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	p.rewrite(two, "", "Another text")
	tx, err := p.sql.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	old := store.Clause{ClauseRef: domain.ClauseRef{Issue: 1, Position: 1}, Text: keep, RequirementID: 1}
	ok, err := store.SaveComparison(t.Context(), tx, id, c.Requirement, []store.Clause{old},
		[]store.Clash{{Position: 1, Old: old, NewQuote: "delete", OldQuote: "keep", Why: "x"}}, true)
	if err != nil || ok {
		t.Fatalf("SaveComparison() = %v, %v for an old text", ok, err)
	}
}

func TestAC26_OnlyAnApproverCanDismiss(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.fake.AddComment(two, "stranger", "/pit dismiss W1 because")
	p.sync()
	p.shows(two, warn)
	p.hides(two, "Last command")
	for _, wrong := range []string{"", "W1", "1 no", "W no", "W-1 no", "W99999999999 no", "W2 no", "#1.1 no", "W1 " + strings.Repeat("x", 501)} {
		p.say(two, "/pit dismiss "+wrong)
		p.shows(two, warn, "Last command: Nothing was dismissed")
		p.reacted(two, "confused")
	}
	var refused int
	if err := p.sql.QueryRow(t.Context(), `SELECT count(*) FROM commands WHERE answer LIKE 'Nothing was dismissed%'`).Scan(&refused); err != nil || refused != 9 {
		t.Fatalf("%d refused commands, %v", refused, err)
	}
}

func TestAC28_DismissActsOnce(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, " baseline")
	two := p.issue("", remove)
	p.approve(two, "")
	p.say(two, "/pit dismiss w1 Invoices are not part of the account")
	p.shows(two, "Dismissed by an approver: W1.", "Last command: Warning W1 is dismissed.")
	p.reacted(two, "+1")
	p.hides(two, "Warning W1:")
	p.shows(one, "Dismissed by an approver: W1.")
	p.hides(one, "Warning W1:")
	p.say(one, "/pit dismiss W1 another reason")
	p.shows(one, "because W1 is not an open warning")
	p.sync()
	var by, reason string
	if err := p.sql.QueryRow(t.Context(), `SELECT dismissed_by, dismissed_reason FROM warnings`).Scan(&by, &reason); err != nil {
		t.Fatal(err)
	}
	if by != boss || reason != "Invoices are not part of the account" {
		t.Fatalf("dismissed by %q because %q", by, reason)
	}
}

func TestDismissIsForTheseWords(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.say(two, "/pit dismiss W1 no problem")

	// The same words stay dismissed, also with another model.
	p.exec(`DELETE FROM comparisons`)
	p.rewrite(two, "", "First", remove)
	p.asked(2)
	p.shows(two, "Dismissed by an approver: W1.")
	p.hides(two, "**Warning")

	// Other words are a new warning.
	p.rewrite(two, "", "First", "Users can delete everything")
	p.shows(two, "**Warning W2:** `#2.2`")
	p.hides(two, "**W1**", "Dismissed by")
	p.rewrite(two, "", "First", remove)
	p.shows(two, "Dismissed by an approver: W1.")
}

func TestDismissNeedsAnOpenWarning(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.state(two, domain.Closed)
	p.say(1, "/pit dismiss W1 a typing mistake")
	p.shows(1, "because W1 is not an open warning")
	p.state(two, domain.Open)
	p.shows(two, warn)

	p.ai.blind = true
	p.rewrite(two, "", "Another text")
	p.approve(two, "")
	p.say(two, "/pit dismiss W1 a typing mistake")
	p.shows(two, "because W1 is not an open warning")
	p.rewrite(two, "", remove)
	p.shows(two, warn)

	// Another repository has no W1.
	p.exec(`WITH other AS (INSERT INTO repos (full_name) VALUES ('a/other') RETURNING id)
		INSERT INTO work_items (repo_id, number) SELECT id, 1000 FROM other`)
	tx, err := p.sql.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var other int64
	if err := tx.QueryRow(t.Context(), `SELECT id FROM work_items WHERE number = 1000`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Dismiss(t.Context(), tx, other, 1, boss, "x"); ok || err != nil {
		t.Fatalf("Dismiss() = %v, %v from another repository", ok, err)
	}
}

func TestDismissAnEarlierWarning(t *testing.T) {
	p := start(t)
	p.approve(p.issue("", keep), " baseline")
	two := p.issue("", remove)
	p.ai.blind = true
	p.rewrite(two, "", "Another text")
	p.shows(two, "**W1** was open on an earlier text")
	p.say(two, "/pit dismiss W1 it is gone")
	p.hides(two, "**W1**", "Dismissed by")
}

// pull opens a pull request that names an issue.
func (p *pit) pull(issue int) int {
	n := p.fake.Open("Title", true)
	p.edit(n, func(it *domain.Item) { it.Body = fmt.Sprintf("Requirement: #%d", issue) })
	return n
}

func TestDraftDoesNotTouchOtherPullRequests(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, " baseline")
	for range 3 {
		p.pull(one)
	}
	two := p.issue("", remove)
	if n := p.reads(func() { p.edit(two, func(it *domain.Item) { it.Title = "New title" }) }); n != 2 {
		t.Errorf("a new title of a draft reads %d comments, want those of both issues", n)
	}
}

func TestWarningsOnPullRequests(t *testing.T) {
	p := start(t)
	one := p.issue("", keep)
	p.approve(one, "")
	two := p.issue("", remove)
	first, second := p.pull(one), p.pull(two)
	p.shows(two, "Warning W1")
	p.hides(first, "W1") // The other clause is only a draft.
	p.hides(second, "W1")
	p.approve(two, "")
	p.shows(first, "Requirement #1: approved. Open warnings, see the issue: W1 (`#1.1` and `#2.1`)")
	p.shows(second, "Requirement #2: approved. Open warnings, see the issue: W1 (`#2.1` and `#1.1`)")
	p.state(two, domain.Closed)
	p.hides(first, "W1")
	p.state(two, domain.Open)
	p.shows(first, "W1")
	p.say(one, "/pit dismiss W1 no problem")
	p.hides(first, "W1")
	p.hides(second, "W1")
}
