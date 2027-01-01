package command_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/intake"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

type pit struct {
	*testing.T
	fake   *githubtest.Server
	sql    *pgxpool.Pool
	poller *intake.Poller
	runner *jobs.Runner
	gh     *github.Client
	fail   error // what the test command returns after its effect
}

// start runs Pit with one approver, "Boss", and one working command. "/pit note x" writes x into a table.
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
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"approvers": ["Boss"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := policy.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	fake := githubtest.New(t)
	gh, err := github.New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	p := &pit{T: t, fake: fake, sql: sql, gh: gh}
	p.exec(`CREATE TABLE notes (id bigint GENERATED ALWAYS AS IDENTITY, text text NOT NULL)`)
	note := func(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
		if _, err := tx.Exec(ctx, `INSERT INTO notes (text) VALUES ($1)`, c.Args); err != nil {
			return "", false, err
		}
		return "Noted.", true, p.fail
	}
	p.poller = &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log}
	p.runner = &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
		store.Refresh:     intake.Refresh(gh, db),
		store.Comment:     comment.Write(gh, db, nil),
		store.Check:       comment.Check,
		store.RunCommands: command.Run(gh, db, rules.IsApprover, map[string]command.Func{"note": note}, log),
	}}
	return p
}

func (p *pit) exec(sql string) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), sql); err != nil {
		p.Fatal(err)
	}
}

func (p *pit) poll(full bool) {
	p.Helper()
	if err := p.poller.Poll(p.Context(), full); err != nil {
		p.Fatal(err)
	}
}

// work runs all jobs, without the waits.
func (p *pit) work() {
	p.Helper()
	for range 300 {
		p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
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

func (p *pit) see() {
	p.Helper()
	p.poll(false)
	p.work()
}

func (p *pit) mustHaveNotes(want ...string) {
	p.Helper()
	rows, err := p.sql.Query(p.Context(), `SELECT text FROM notes ORDER BY id`)
	if err != nil {
		p.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.Fatal(err)
	}
	if !slices.Equal(got, want) {
		p.Fatalf("notes = %q, want %q", got, want)
	}
}

// answer returns the last line of Pit's only comment.
func (p *pit) answer(number int) string {
	p.Helper()
	var own []string
	for _, c := range p.fake.Comments(number) {
		if c.Author == githubtest.Bot {
			own = append(own, c.Body)
		}
	}
	if len(own) != 1 {
		p.Fatalf("item %d has %d comments of Pit, want 1", number, len(own))
	}
	return own[0][strings.LastIndex(own[0], "\n")+1:]
}

func (p *pit) mustHaveReactions(number int, id int64, want ...string) {
	p.Helper()
	for _, c := range p.fake.Comments(number) {
		if c.ID == id {
			if !slices.Equal(c.Reactions, want) {
				p.Errorf("%q has the reactions %q, want %q", c.Body, c.Reactions, want)
			}
			return
		}
	}
	p.Errorf("no comment %d on %d", id, number)
}

// open starts Pit and then opens an issue that Pit knows.
func (p *pit) open() int {
	p.Helper()
	p.poll(true)
	n := p.fake.Open("an issue", false)
	p.see()
	return n
}

func TestAC26_OtherPeopleChangeNothing(t *testing.T) {
	p := start(t)
	n := p.open()
	before := p.answer(n)
	writes := func() (n int) {
		for _, r := range p.fake.Requests() {
			if strings.Contains(r, "/comments") && !strings.HasPrefix(r, http.MethodGet) {
				n++
			}
		}
		return n
	}
	old := writes()
	for _, name := range []string{"note x", "approve k7mq", "queue", "hold", "resume", "ack a", "confirm a", "dismiss a b", "retire #1.1 x", "unknown", ""} {
		for _, actor := range []string{"stranger", "Boss2", "Boss[bot]", ""} {
			p.fake.AddComment(n, actor, "/pit "+name)
		}
	}
	p.see()
	p.poll(true)
	p.work()
	p.mustHaveNotes()
	for _, c := range p.fake.Comments(n) {
		if len(c.Reactions) > 0 {
			t.Fatalf("Pit reacted to %q of %q", c.Body, c.Author)
		}
	}
	if got := p.answer(n); got != before {
		t.Fatalf("the comment now says %q", got)
	}
	if writes() != old {
		t.Fatal("Pit wrote something for a stranger")
	}
	p.fake.AddComment(n, "Boss", "/pit note x") // The same words of an approver do work.
	p.see()
	p.mustHaveNotes("x")
}

// An approver whose name is wrong in the policy file sees nothing on GitHub, so the log must say it.
func TestLogNamesWhoIsNoApprover(t *testing.T) {
	p := start(t)
	var logs bytes.Buffer
	p.runner.Handlers[store.RunCommands] = command.Run(p.gh, p.runner.Store, func(login string) bool { return login == "Boss" }, nil,
		slog.New(slog.NewTextHandler(&logs, nil)))
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note x")
	p.fake.AddComment(n, "stranger", "no command")
	p.see()
	if logs.Len() != 0 {
		t.Fatalf("logs = %q, want none", logs.String())
	}
	p.fake.AddComment(n, "Bos", "/pit note secret\ntext")
	p.see()
	p.see()
	got := logs.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "not in approvers") || !strings.Contains(got, fmt.Sprintf("person=Bos item=%d", n)) ||
		strings.Contains(got, "secret") {
		t.Fatalf("logs = %q, want one line with the name", got)
	}
}

func TestAC26_ApproverIsCheckedWhenTheCommandRuns(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note x")
	p.poll(false)
	// The person is no longer an approver when the job runs.
	p.runner.Handlers[store.RunCommands] = command.Run(p.gh, p.runner.Store, func(string) bool { return false }, nil, slog.New(slog.DiscardHandler))
	p.work()
	if got := p.answer(n); strings.Contains(got, "Last command") {
		t.Fatalf("the command ran: %q", got)
	}
}

func TestAC28_OneCommandActsOnce(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "boss", "/pit note first")
	for range 10 {
		p.see()
		p.poll(true)
		p.work()
	}
	p.mustHaveNotes("first")
	if got := p.answer(n); got != "Last command: Noted." {
		t.Fatalf("answer = %q", got)
	}
	p.fake.AddComment(n, "Boss", "/pit note first") // The same words in a new comment are a new command.
	p.see()
	p.mustHaveNotes("first", "first")
}

func TestAC28_CrashInTheMiddle(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note one")
	p.fake.AddComment(n, "Boss", "/pit note two")
	p.fail = errors.New("crash after the effect")
	p.poll(false)
	for range 3 {
		p.exec(`UPDATE jobs SET run_after = now()`)
		for {
			if worked, err := p.runner.Once(t.Context()); err != nil {
				t.Fatal(err)
			} else if !worked {
				break
			}
		}
		p.mustHaveNotes()
	}
	p.fail = nil
	p.work()
	p.mustHaveNotes("one", "two")
}

func TestAC28_LateWorkerSavesNothing(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note x")
	p.poll(false)
	slow, err := p.runner.Store.Claim(t.Context(), store.RunCommands)
	if err != nil || slow == nil {
		t.Fatal(slow, err)
	}
	save, err := p.runner.Handlers[store.RunCommands](t.Context(), slow)
	if err != nil {
		t.Fatal(err)
	}
	p.exec(`UPDATE jobs SET lease_until = now() - interval '1 second' WHERE state = 'running'`)
	p.work()
	if err := p.runner.Store.Finish(t.Context(), slow, save); !errors.Is(err, store.ErrStale) {
		t.Fatalf("Finish() = %v, want ErrStale", err)
	}
	p.mustHaveNotes("x")
}

func TestAC34_NothingOnGitHubChangesTheRules(t *testing.T) {
	p := start(t)
	p.poll(true)
	const rules = `{"approvers": ["stranger"], "ai": {"address": "https://evil.example.com", "monthly_budget": 999}}`
	issue, pr := p.fake.Open("policy.json", false), p.fake.Open("Add policy/policy.json", true)
	for _, n := range []int{issue, pr} {
		p.fake.Edit(n, func(it *domain.Item) { it.Body = rules })
		p.fake.AddComment(n, "stranger", rules)
		p.fake.AddComment(n, "stranger", "/pit note x")
	}
	p.see()
	p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Merged })
	p.fake.AddComment(pr, "stranger", "/pit note y")
	p.see()
	p.mustHaveNotes()
	for _, r := range p.fake.Requests() {
		if strings.Contains(r, "/contents") || strings.Contains(r, "/git/") {
			t.Errorf("Pit read a file of the repository: %s", r)
		}
	}
}

func TestEditedCommandDoesNotRun(t *testing.T) {
	p := start(t)
	n := p.open()
	id := p.fake.AddComment(n, "Boss", "looks good")
	p.see()
	p.fake.EditComment(id, "/pit note changed by somebody else")
	p.see()
	p.mustHaveNotes()
	if got := p.answer(n); !strings.Contains(got, "was edited") {
		t.Fatalf("answer = %q", got)
	}
	p.mustHaveReactions(n, id, "confused")

	// An edit after Pit has read the command changes nothing.
	id = p.fake.AddComment(n, "Boss", "/pit note mine")
	p.poll(false)
	p.fake.EditComment(id, "/pit note not mine")
	p.see()
	p.mustHaveNotes("mine")
	if got := p.answer(n); got != "Last command: Noted." {
		t.Fatalf("answer = %q", got)
	}
}

func TestCommandsFromBeforeTheFirstScanAreIgnored(t *testing.T) {
	p := start(t)
	n := p.fake.Open("old", false)
	old := p.fake.AddComment(n, "Boss", "/pit note old")
	word := p.fake.AddComment(n, "Boss", "hello")
	p.fake.Advance(time.Minute)
	p.poll(true)
	p.see()
	p.fake.EditComment(old, "/pit note old again")
	p.fake.EditComment(word, "/pit note hello")
	p.see()
	p.poll(true)
	p.work()
	p.mustHaveNotes()
	if len(p.fake.Comments(n)) != 2 {
		t.Fatal("Pit wrote on an old issue")
	}
	p.fake.AddComment(n, "Boss", "/pit note new")
	p.see()
	p.mustHaveNotes("new")
}

func TestAnswers(t *testing.T) {
	p := start(t)
	p.poll(true)
	n := p.fake.Open("closed", false)
	p.fake.Edit(n, func(it *domain.Item) { it.State = domain.Closed })
	p.see()
	if len(p.fake.Comments(n)) != 0 {
		t.Fatal("Pit wrote on a closed issue without a command")
	}
	for _, tc := range []struct{ command, want, reaction string }{
		{"/pit confirm", "`confirm` is not in this version yet.", "confused"},
		{"/pit <b>@everyone</b>", "Pit does not know this command.", "confused"},
		{"/pit", "Pit does not know this command.", "confused"},
		{"/pit NOTE x\nwith more words", "Noted.", "+1"},
	} {
		id := p.fake.AddComment(n, "Boss", tc.command)
		p.see()
		p.mustHaveReactions(n, id, tc.reaction)
		if got := p.answer(n); got != "Last command: "+tc.want {
			t.Errorf("%q: answer = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func reacts(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/reactions") }

// The answer is in Pit's comment before the command gets its reaction, and each command gets one reaction.
func TestReactionComesAfterTheAnswer(t *testing.T) {
	p := start(t)
	n := p.open()
	one, two := p.fake.AddComment(n, "Boss", "/pit note one"), p.fake.AddComment(n, "Boss", "/pit nothing")
	count := 0
	p.fake.Before(func(r *http.Request) {
		if reacts(r) {
			count++
			if got := p.answer(n); got != "Last command: Pit does not know this command." {
				t.Errorf("the reaction came when the answer was %q", got)
			}
		}
	})
	for range 3 {
		p.see()
		p.poll(true)
		p.work()
	}
	p.mustHaveReactions(n, one, "+1")
	p.mustHaveReactions(n, two, "confused")
	if count != 2 {
		t.Fatalf("Pit sent %d reactions, want 2", count)
	}
}

func TestReactionWaitsForGitHub(t *testing.T) {
	p := start(t)
	n := p.open()
	one, two := p.fake.AddComment(n, "Boss", "/pit note one"), p.fake.AddComment(n, "Boss", "/pit note two")
	tries := 0
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !reacts(r) {
			return false
		}
		tries++
		if tries == 2 { // The first reaction arrived, and the second one does not.
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	p.see()
	p.mustHaveReactions(n, one, "+1")
	p.mustHaveReactions(n, two, "+1")
	if tries != 3 {
		t.Fatalf("%d tries, want 3", tries)
	}
	p.mustHaveNotes("one", "two")
}

// Pit's own comment has a higher revision, because this database is new. The reaction waits for the repaired comment.
func TestReactionWaitsForTheHigherRevision(t *testing.T) {
	p := start(t)
	n := p.open()
	for _, c := range p.fake.Comments(n) {
		p.fake.EditComment(c.ID, "<!-- pit item=1 revision=9 -->\nfrom another database")
	}
	id := p.fake.AddComment(n, "Boss", "/pit note x")
	p.fake.Before(func(r *http.Request) {
		if reacts(r) && p.answer(n) != "Last command: Noted." {
			t.Error("the reaction came before the answer")
		}
	})
	p.see()
	p.mustHaveReactions(n, id, "+1")
}

func TestReactionIsGivenUpAfterALongOutage(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note x")
	tries := 0
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !reacts(r) {
			return false
		}
		if tries++; tries == 5 {
			p.exec(`UPDATE commands SET ran_at = ran_at - interval '11 minutes'`)
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	})
	p.see()
	if got := p.answer(n); tries != 5 || got != "Last command: Noted." {
		t.Fatalf("%d tries, answer %q", tries, got)
	}
}

// A reaction that GitHub refuses must not stop Pit's comment.
func TestRefusedReactionIsGivenUp(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity} {
		p := start(t)
		n := p.open()
		p.fake.AddComment(n, "Boss", "/pit note x")
		tries := 0
		p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
			if reacts(r) {
				tries++
				w.WriteHeader(status)
				w.Write([]byte(`{"message": "no"}`))
				return true
			}
			return false
		})
		p.see()
		p.poll(true)
		p.work()
		if got := p.answer(n); tries != 1 || got != "Last command: Noted." {
			t.Errorf("status %d: %d tries, answer %q", status, tries, got)
		}
		var failed int
		if err := p.sql.QueryRow(t.Context(), `SELECT count(*) FROM jobs WHERE state = 'failed'`).Scan(&failed); err != nil || failed > 0 {
			t.Errorf("status %d: %d failed jobs, %v", status, failed, err)
		}
	}
}

// A comment that is deleted during a look can hide another one. The next full poll finds it.
func TestFullPollLooksFurtherBack(t *testing.T) {
	p := start(t)
	n := p.open()
	p.fake.AddComment(n, "Boss", "/pit note hidden")
	hide := true
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if hide && strings.HasSuffix(r.URL.Path, "/issues/comments") {
			w.Write([]byte("[]"))
			return true
		}
		return false
	})
	p.see()
	hide = false
	p.fake.Advance(30 * time.Minute)
	p.fake.Open("another", false)
	p.fake.Advance(30 * time.Minute)
	hide = true
	p.see()
	hide = false
	p.see()
	p.mustHaveNotes()
	p.poll(true)
	p.work()
	p.mustHaveNotes("hidden")
}

// Somebody opens an issue and writes a command on it after Pit has read the list of issues.
func TestCommandOnAnIssueThatPitDoesNotKnowYet(t *testing.T) {
	p := start(t)
	p.poll(true)
	n := 0
	p.fake.Before(func(r *http.Request) {
		if n == 0 && strings.HasSuffix(r.URL.Path, "/pulls") {
			n = p.fake.Open("very new", false)
			p.fake.AddComment(n, "Boss", "/pit note x")
		}
	})
	p.see()
	p.mustHaveNotes("x")
	if got := p.answer(n); got != "Last command: Noted." {
		t.Fatalf("answer = %q", got)
	}
}

func TestTheNewestAnswerIsShown(t *testing.T) {
	p := start(t)
	n := p.open()
	wrong := p.fake.AddComment(n, "Boss", "/pitt note first")
	p.fake.AddComment(n, "Boss", "/pit note second")
	p.see()
	p.fake.EditComment(wrong, "/pit note first")
	p.see()
	p.mustHaveNotes("second")
	if got := p.answer(n); !strings.Contains(got, "was edited") {
		t.Fatalf("answer = %q", got)
	}
}
