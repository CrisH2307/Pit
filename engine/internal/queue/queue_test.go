package queue_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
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
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/queue"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

const boss = "boss" // the only approver

// model finds a clash if one text contains "delete" and the other one "keep". It can also give no answer or a fixed one.
type model struct{ reason, output string }

func (m *model) Ask(_ context.Context, q ai.Question) (ai.Answer, error) {
	if m.reason != "" {
		return ai.Answer{Reason: m.reason, Again: time.Hour}, nil
	}
	if m.output != "" {
		return ai.Answer{Output: m.output}, q.Check(m.output)
	}
	type clause struct{ ID, Text string }
	var in struct{ New, Old []clause }
	if err := json.Unmarshal([]byte(q.Input), &in); err != nil {
		return ai.Answer{}, err
	}
	clashes := []map[string]string{}
	for _, n := range in.New {
		for _, o := range in.Old {
			for _, w := range [][2]string{{"delete", "keep"}, {"keep", "delete"}} {
				if strings.Contains(n.Text, w[0]) && strings.Contains(o.Text, w[1]) {
					clashes = append(clashes, map[string]string{"new": n.ID, "old": o.ID, "new_quote": w[0], "old_quote": w[1], "why": "x"})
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
	tests  *jobs.Runner // only for the tests of merges
	gh     *github.Client
	ai     *model
	rules  *policy.Queue
}

// start runs Pit with a queue on a repository with these open pull requests.
func start(t *testing.T, before ...string) *pit {
	url := testdb.URL(t)
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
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
	for _, body := range before {
		fake.Edit(fake.Open("Title", true), func(it *domain.Item) { it.Body = body })
	}
	gh, err := github.New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	isApprover := func(login string) bool { return login == boss }
	rules := &policy.Queue{Workflows: []string{"ci.yml"}, TimeoutMinutes: new(60), ProtectedFiles: []string{"go.mod", "db/schema.sql", "infra/"}}
	commands := queue.Commands(rules)
	maps.Copy(commands, approval.Commands)
	m := &model{}
	p := &pit{
		T: t, fake: fake, db: db, sql: sql, ai: m, rules: rules,
		gh:     gh,
		tests:  &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{store.RunTest: queue.Test(gh, db, rules), store.CleanUp: queue.Clean(gh, db)}},
		poller: &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log},
		runner: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
			store.Refresh:     intake.Refresh(gh, db),
			store.Comment:     comment.Write(gh, db, rules),
			store.Check:       comment.Check,
			store.Draft:       draft.Run(db, nil, isApprover),
			store.Compare:     compare.Run(db, m, isApprover),
			store.RunCommands: command.Run(gh, db, isApprover, commands, log),
			store.ReadFiles:   queue.ReadFiles(gh, db),
		}},
	}
	p.sync()
	return p
}

// sync brings the database and the comments up to date with GitHub. Comparisons that failed stay.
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
		if _, err := p.sql.Exec(p.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind NOT IN ('compare', 'test', 'clean')`); err != nil {
			p.Fatal(err)
		}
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

func (p *pit) open(isPR bool, body string) int {
	p.Helper()
	n := p.fake.Open("Title", isPR)
	p.edit(n, func(it *domain.Item) { it.Body = body })
	return n
}

// issue opens an issue with one clause.
func (p *pit) issue(clause string) int { p.Helper(); return p.open(false, "# Requirements\n- "+clause) }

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

// code returns the code that the comment shows for a command.
func (p *pit) code(n int, name string) string {
	p.Helper()
	m := regexp.MustCompile("`/pit " + name + " ([a-z2-7]{8})").FindStringSubmatch(p.text(n))
	if m == nil {
		p.Fatalf("no code for %s in the comment on %d:\n%s", name, n, p.text(n))
	}
	return m[1]
}

func (p *pit) approved(clause string) int {
	p.Helper()
	n := p.issue(clause)
	p.say(n, "/pit approve "+p.code(n, "approve"))
	return n
}

func (p *pit) one(sql string) (s string) {
	p.Helper()
	if err := p.sql.QueryRow(p.Context(), sql).Scan(&s); err != nil {
		p.Fatal(err)
	}
	return s
}

const (
	in  = "**In the merge queue** since "
	out = "**Out of the merge queue**"
)

func TestQueueAndHold(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.open(true, "Requirement: #1")
	code := p.code(pr, "queue")
	p.say(pr, "/pit queue "+strings.ToUpper(code))
	p.shows(pr, in, "Last command: Queued the commit `")
	p.reacted(pr, "+1")
	p.hides(pr, code)
	p.say(pr, "/pit queue "+code)
	p.shows(pr, "Last command: This pull request is in the queue already.")
	p.reacted(pr, "+1")
	p.say(pr, "/pit hold")
	p.shows(pr, in, "Nothing was done.")
	p.reacted(pr, "confused")
	p.say(pr, "/pit hold we wait for the release")
	p.shows(pr, "Took this pull request out of the queue.", "/pit queue "+code)
	p.reacted(pr, "+1")
	p.hides(pr, in, out)
	if got := p.one(`SELECT actor || ' ' || result || ' ' || ended_by || ' ' || ended_reason FROM queue_entries`); got != "boss held boss we wait for the release" {
		t.Fatalf("entry = %q", got)
	}
	p.say(pr, "/pit hold again")
	p.shows(pr, "This pull request is not in the queue.")
	p.reacted(pr, "confused")
	p.say(pr, "/pit queue "+code)
	p.shows(pr, in)
}

func TestTheCodeIsForOneCommit(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	pr := p.open(true, "Requirement: #1")
	old := p.code(pr, "queue")
	p.fake.Push(pr)
	p.say(pr, "/pit queue "+old)
	p.shows(pr, "Last command: Nothing was queued")
	p.reacted(pr, "confused")
	p.hides(pr, in, old)
	p.say(pr, "/pit queue")
	p.shows(pr, "Last command: Nothing was queued. Copy the command")

	// The commit comes between the last look at the pull request and the command.
	p.fake.AddComment(pr, boss, "/pit queue "+p.code(pr, "queue"))
	if err := p.poller.Poll(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	items := 0
	p.fake.Before(func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pulls/2") {
			if items++; items == 2 { // The first one is the refresh.
				p.fake.PushSilently(pr)
			}
		}
	})
	p.work()
	p.fake.Before(nil)
	p.shows(pr, "Last command: Nothing was queued, because the pull request changed a moment ago.")
}

func TestWhatTakesAPullRequestOut(t *testing.T) {
	for name, change := range map[string]func(p *pit, issue, pr int){
		"commit":        func(p *pit, _, pr int) { p.fake.Push(pr); p.sync() },
		"silent commit": func(p *pit, _, pr int) { p.fake.PushSilently(pr); p.sync() },
		"draft":         func(p *pit, _, pr int) { p.edit(pr, func(it *domain.Item) { it.Draft = true }) },
		"target branch": func(p *pit, _, _ int) { p.poller.Target = "other"; p.sync() },
		"branch":        func(p *pit, _, pr int) { p.edit(pr, func(it *domain.Item) { it.BaseBranch = "other" }) },
		"no requirement": func(p *pit, _, pr int) {
			p.edit(pr, func(it *domain.Item) { it.Body = "Nothing" })
		},
		"another requirement": func(p *pit, _, pr int) {
			n := p.approved("Users can log out")
			p.edit(pr, func(it *domain.Item) { it.Body += strings.Replace("\n\nRequirement: #N", "N", string(rune('0'+n)), 1) })
		},
		"text of the issue": func(p *pit, issue, _ int) {
			p.edit(issue, func(it *domain.Item) { it.Body += " with a phone" })
		},
		"closed issue": func(p *pit, issue, _ int) { p.edit(issue, func(it *domain.Item) { it.State = domain.Closed }) },
		"closed": func(p *pit, _, pr int) {
			p.edit(pr, func(it *domain.Item) { it.State = domain.Closed })
			p.hides(pr, "queue")
			p.edit(pr, func(it *domain.Item) { it.State = domain.Open })
		},
		"new clause without a comparison": func(p *pit, _, pr int) {
			p.ai.reason = "the AI took too long"
			n := p.issue("Something else")
			p.shows(pr, in) // a draft
			p.say(n, "/pit approve "+p.code(n, "approve"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			issue := p.approved("Users can log in")
			pr := p.open(true, "Requirement: #1")
			p.say(pr, "/pit queue "+p.code(pr, "queue"))
			p.shows(pr, in)
			change(p, issue, pr)
			p.shows(pr, out)
			p.hides(pr, in)
			if got := p.one(`SELECT string_agg(result || ended_by, ',') FROM queue_entries`); got != "changed" {
				t.Fatalf("results = %q", got)
			}
		})
	}
}

func TestWhatChangesNothing(t *testing.T) {
	p := start(t)
	issue := p.approved("Users can log in")
	pr := p.open(true, "Requirement: #1")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.edit(pr, func(it *domain.Item) { it.Title, it.Body = "New", "Better words\n\nRequirement: #1" })
	p.shows(pr, in)
	p.approved("Users can log out") // The comparison works.
	p.shows(pr, in)
	p.say(issue, "/pit approve "+p.one(`SELECT code FROM requirements ORDER BY id LIMIT 1`)+" baseline")
	p.shows(issue, "ACTIVE")
	p.shows(pr, in)
}

func TestAC17And18_Warnings(t *testing.T) {
	p := start(t)
	p.approved("Invoices: keep for 7 years")
	p.approved("Users can delete their account")
	pr := p.open(true, "Requirement: #2")
	p.shows(pr, "Pit cannot queue it yet", "- Requirement #2 has the open warning W1.")
	p.hides(pr, "/pit queue", "/pit ack")
	p.say(pr, "/pit queue abcdefgh")
	p.shows(pr, "Nothing was queued, because something is missing.")
	p.say(pr, "/pit dismiss W1 invoices have no name")
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.shows(pr, in)
	// A new warning takes it out.
	p.approved("Accounts: keep for 1 year")
	p.shows(pr, out, "has the open warning W2.")
	if got := p.one(`SELECT dismissed_reason FROM warnings WHERE id = 1`); got != "invoices have no name" {
		t.Fatalf("reason = %q", got)
	}
}

func TestAC11_MissingComparisonNeedsAnAck(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.ai.reason = "the AI took too long"
	p.approved("Users can log out")
	pr := p.open(true, "Requirement: #2")
	p.shows(pr, "an approver must accept this:", "- Requirement #2 was not compared with these clauses: #1.1")
	code := p.code(pr, "ack")
	p.say(pr, "/pit queue "+code)
	p.shows(pr, "Nothing was queued, because an approver must accept the list")
	p.reacted(pr, "confused")
	p.say(pr, "/pit ack "+code)
	p.shows(pr, "Nothing was queued.")
	p.say(pr, "/pit ack "+code+" they have nothing in common")
	p.shows(pr, in)
	p.reacted(pr, "+1")
	if got := p.one(`SELECT reason FROM queue_entries`); got != "they have nothing in common" {
		t.Fatalf("reason = %q", got)
	}
	// Less is missing now. The approver has seen more than that.
	p.ai.reason = ""
	if _, err := p.sql.Exec(t.Context(), `UPDATE jobs SET run_after = now()`); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.shows(pr, in)
	// Something else is missing.
	p.ai.reason = "the AI took too long"
	p.approved("Users can print")
	p.shows(pr, out, "- Requirement #2 was not compared with these clauses: #4.1")
	if p.code(pr, "ack") == code {
		t.Fatal("the code stands for two lists")
	}
}

func TestPitWaitsForARunningComparison(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	compare := p.runner.Handlers[store.Compare]
	delete(p.runner.Handlers, store.Compare)
	n := p.issue("Users can log out")
	p.say(n, "/pit approve "+p.code(n, "approve"))
	pr := p.open(true, "Requirement: #2")
	p.shows(pr, "Pit is not ready.", "- Pit compares requirement #2 with other requirements.")
	p.hides(pr, "/pit queue", "/pit ack")
	p.runner.Handlers[store.Compare] = compare
	p.work()
	p.say(pr, "/pit queue "+p.code(pr, "queue"))
	p.shows(pr, in)
	// A new requirement does not take it out while Pit compares it.
	delete(p.runner.Handlers, store.Compare)
	n = p.issue("Users can print")
	p.say(n, "/pit approve "+p.code(n, "approve"))
	p.shows(pr, in)
	p.runner.Handlers[store.Compare] = compare
	p.work()
	p.shows(pr, in)
}

func TestThePullRequestSeesTheEndOfAComparisonByAnotherIssue(t *testing.T) {
	for reason, want := range map[string]string{"": "/pit queue ", "the AI took too long": "- Requirement #1 was not compared with these clauses: #3.1"} {
		p := start(t)
		p.approved("Users can log in")
		pr := p.open(true, "Requirement: #1")
		compare := p.runner.Handlers[store.Compare]
		delete(p.runner.Handlers, store.Compare)
		n := p.issue("Users can print")
		p.say(n, "/pit approve "+p.code(n, "approve"))
		p.shows(pr, "- Pit compares requirement #1 with other requirements.")
		p.ai.reason = reason
		p.runner.Handlers[store.Compare] = compare
		p.work()
		p.shows(pr, want)
	}
}

func TestFilesThatNeedAnAck(t *testing.T) {
	for name, tc := range map[string]struct {
		files []githubtest.File
		hide  bool
		want  string // Empty: nothing to accept.
	}{
		"other files":      {files: []githubtest.File{{Name: "main.go"}, {Name: "my.go.mod"}, {Name: "x/db/schema.sql"}, {Name: "infra.txt"}, {Name: "x/infra/a"}, {Name: ".githubx"}}},
		"workflow":         {files: []githubtest.File{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: ".github/workflows/ci.yml"}}, want: "- It changes these protected files: .github/workflows/ci.yml"},
		"in a folder":      {files: []githubtest.File{{Name: "tools/go.mod"}}, want: "protected files: tools/go.mod"},
		"other case":       {files: []githubtest.File{{Name: "Go.Mod"}}, want: "protected files: Go.Mod"},
		"path":             {files: []githubtest.File{{Name: "db/schema.sql"}}, want: "protected files: db/schema.sql"},
		"folder":           {files: []githubtest.File{{Name: "infra/x/y"}}, want: "protected files: infra/x/y"},
		"moved away":       {files: []githubtest.File{{Name: "old.txt", Previous: "go.mod"}}, want: "protected files: go.mod"},
		"list is too long": {files: []githubtest.File{{Name: "a"}, {Name: "b"}}, hide: true, want: "GitHub does not list them all"},
		"strange name":     {files: []githubtest.File{{Name: "infra/a\n```\n@everyone"}}, want: `- It changes these protected files: "infra/a\n` + "```" + `\n@everyone"`},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.approved("Users can log in")
			pr := p.fake.Open("Title", true)
			p.fake.Change(pr, tc.files...)
			p.fake.Hide.Store(tc.hide)
			p.edit(pr, func(it *domain.Item) { it.Body = "Requirement: #1" })
			if tc.want == "" {
				p.code(pr, "queue")
				return
			}
			p.shows(pr, tc.want)
			p.say(pr, "/pit ack "+p.code(pr, "ack")+" I read it")
			p.shows(pr, in)
		})
	}
}

func TestRefused(t *testing.T) {
	p := start(t)
	draft := p.issue("Users can log in")
	approved := p.approved("Users can log out")
	retired := p.approved("Users can print")
	p.say(retired, "/pit approve "+p.one(`SELECT code FROM requirements ORDER BY id DESC LIMIT 1`)+" baseline")
	p.say(retired, "/pit retire #3.1 old")

	// Everything that is missing appears at once.
	pr := p.open(true, "Requirement: #1, #2, #3, #99")
	p.fake.Fork(pr)
	p.edit(pr, func(it *domain.Item) { it.BaseBranch = "other" })
	p.shows(pr, "Pit cannot queue it yet", "another branch than the target branch", "in a fork",
		"- Requirement #1 is not approved.", "- Requirement #3 is retired.", "- Requirement #99 was not found.")
	p.hides(pr, "- Requirement #2 ")

	p.edit(approved, func(it *domain.Item) { it.State = domain.Closed })
	p.shows(pr, "- Requirement #2 belongs to a closed issue.")
	p.edit(approved, func(it *domain.Item) { it.State = domain.Open; it.Body += " fast" })
	p.shows(pr, "- Requirement #2 is not approved.")

	other := p.open(true, "No requirement")
	p.shows(other, "- It names no requirement.")
	code := p.code(other, "ack")
	p.edit(other, func(it *domain.Item) { it.Draft = true })
	p.shows(other, "- It is a draft.")
	p.edit(other, func(it *domain.Item) { it.Draft = false })
	p.say(other, "/pit ack abcdefgh a typing mistake")
	p.shows(other, "because this is not the newest code.")
	p.fake.AddComment(other, "stranger", "/pit ack "+code+" a typing mistake")
	p.sync()
	p.hides(other, in)
	p.say(other, "/pit ack "+code+" "+strings.Repeat("x", 501))
	p.shows(other, "longer than 500 bytes")
	p.say(other, "/pit ack "+code+" a typing mistake")
	p.shows(other, in)

	p.say(draft, "/pit queue abcdefgh")
	p.shows(draft, "Only a pull request can be in the queue.")
	p.say(draft, "/pit hold x")
	p.shows(draft, "This pull request is not in the queue.")
}

// Pit has only the number and the commit of a pull request from before its first scan.
func TestPullRequestFromBeforeTheFirstScan(t *testing.T) {
	p := start(t, "Requirement: #3", "<!-- nothing to see -->")
	p.approved("Users can log in")
	for _, pr := range []int{1, 2} {
		if _, err := p.sql.Exec(t.Context(), `INSERT INTO jobs (work_item_id, kind) SELECT id, 'comment' FROM work_items WHERE number = $1`, pr); err != nil {
			t.Fatal(err)
		}
	}
	p.work()
	p.code(1, "queue")
	p.shows(1, "Requirement #3: approved")
	p.shows(2, "- It names no requirement.")
}

func TestShowPulls(t *testing.T) {
	p := start(t, "from before the first scan")
	p.approved("Users can log in")
	pr := p.open(true, "Requirement: #2")
	if _, err := p.sql.Exec(t.Context(), `DELETE FROM pulls`); err != nil {
		t.Fatal(err)
	}
	if err := p.db.ShowPulls(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.code(pr, "queue")
	if n := len(p.fake.Comments(1)); n != 0 {
		t.Fatalf("an old pull request has %d comments", n)
	}
}

func TestOffWithoutThePolicy(t *testing.T) {
	for name, f := range queue.Commands(nil) {
		if answer, worked, err := f(t.Context(), nil, command.Call{}); err != nil || worked || !strings.HasPrefix(answer, "The queue is off") {
			t.Errorf("%s: %q, %v", name, answer, err)
		}
	}
}

func TestPitWaitsForTheFiles(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	delete(p.runner.Handlers, store.ReadFiles)
	pr := p.open(true, "Requirement: #1")
	p.shows(pr, "Pit is not ready.", "- Pit reads which files it changes.")
	p.hides(pr, "/pit queue", "/pit ack")
}

func TestAnswerThatWasPartlyUsableNeedsAnAck(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.ai.output = `{"clashes": [{"new": "#2.1", "old": "#1.1", "new_quote": "not in the text", "old_quote": "log in", "why": "x"}]}`
	p.approved("Users can log out")
	pr := p.open(true, "Requirement: #2")
	p.shows(pr, "- A part of the AI's answer about requirement #2 was not usable.")
	p.code(pr, "ack")
}

func TestNobodyAcceptsWhatTheCommentDoesNotShow(t *testing.T) {
	p := start(t)
	var files []githubtest.File
	for i := range 60 {
		files = append(files, githubtest.File{Name: fmt.Sprintf(".github/a%02d", i)})
	}
	pr := p.fake.Open("Title", true)
	p.fake.Change(pr, append(files, githubtest.File{Name: ".github/workflows/ci.yml"})...)
	p.sync()
	text := strings.Join(strings.Fields(p.text(pr)), " ")
	if !strings.Contains(text, ".github/a59, .github/workflows/ci.yml") {
		t.Fatalf("not everything is there:\n%s", text)
	}
	p.code(pr, "ack")

	for i := range files {
		files[i].Name += strings.Repeat("x", 3000)
	}
	p.fake.Change(pr, files...)
	p.sync()
	p.shows(pr, "- The list of what an approver must accept is too long for a comment.")
	p.hides(pr, "/pit ack", "xxx")
}

func TestLessThanAcceptedStaysInTheQueue(t *testing.T) {
	p := start(t)
	p.ai.reason = "the AI took too long"
	p.approved("Users can log in")
	p.approved("Users can log out")
	three := p.approved("Users can print")
	pr := p.open(true, "Requirement: #1")
	p.shows(pr, "- Requirement #1 was not compared with these clauses: #2.1, #3.1")
	p.say(pr, "/pit ack "+p.code(pr, "ack")+" fine")
	p.edit(three, func(it *domain.Item) { it.State = domain.Closed })
	p.shows(pr, in)
}

func TestFilesFailedForAnOldCommit(t *testing.T) {
	p := start(t)
	p.approved("Users can log in")
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/files") {
			w.WriteHeader(422)
			return true
		}
		return false
	})
	pr := p.open(true, "Requirement: #1")
	p.shows(pr, "Pit reads which files it changes.")
	p.fake.Fault(nil)
	p.say(pr, "/pit hold x") // This is no change, so Pit does not try again.
	p.shows(pr, "Pit reads which files it changes.")
	p.fake.Push(pr)
	p.sync()
	p.code(pr, "queue")
}

// Pit can read the commands of one round in any order. The earlier comment goes first.
func TestTheTimeOfTheCommandDecides(t *testing.T) {
	for _, first := range []int{2, 3} {
		p := start(t)
		p.approved("Users can log in")
		p.open(true, "Requirement: #1")
		p.open(true, "Requirement: #1")
		for _, n := range []int{first, 5 - first} {
			p.fake.AddComment(n, boss, "/pit queue "+p.code(n, "queue"))
		}
		p.sync()
		p.look()
		p.shows(first, "The workflows test")
		p.shows(5-first, "It waits for its turn.")
	}
}

// The earlier command fails at first. The other pull request does not go first, unless the command fails again and again.
func TestAnEarlierCommandThatIsLate(t *testing.T) {
	for attempts, tests := range map[int]string{1: "0", 3: "1"} {
		p := start(t)
		p.approved("Users can log in")
		p.open(true, "Requirement: #1")
		p.open(true, "Requirement: #1")
		p.fake.AddComment(2, boss, "/pit queue "+p.code(2, "queue"))
		p.fake.AddComment(3, boss, "/pit queue "+p.code(3, "queue"))
		if err := p.poller.Poll(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if _, err := p.sql.Exec(t.Context(), `
			UPDATE jobs SET attempts = $1, run_after = now() + interval '1 hour'
			WHERE kind = 'command' AND work_item_id = (SELECT id FROM work_items WHERE number = 2)`, attempts); err != nil {
			t.Fatal(err)
		}
		for worked := true; worked; {
			var err error
			if worked, err = p.runner.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := p.one(`SELECT count(*)::text FROM queue_entries WHERE ended_at IS NULL`); got != "1" {
			t.Fatalf("%s pull requests in the queue", got)
		}
		for range 3 {
			if _, err := p.tests.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := p.one(`SELECT count(*)::text FROM candidates`); got != tests {
			t.Fatalf("after %d failures: %s tests, not %s", attempts, got, tests)
		}
		if attempts == 1 {
			p.work()
			p.look()
			p.shows(2, "The workflows test")
			p.shows(3, "It waits for its turn.")
		}
	}
}
