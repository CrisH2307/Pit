package propose_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/ai"
	"github.com/CrisH2307/Pit/engine/internal/approval"
	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/draft"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/intake"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/propose"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

const boss = "boss" // the only approver

// model answers each question with the next answer. The last one stays.
type model struct {
	answers []ai.Answer
	asked   []ai.Question
	err     error
	during  func()
}

func (m *model) Ask(_ context.Context, q ai.Question) (ai.Answer, error) {
	m.asked = append(m.asked, q)
	if m.err != nil {
		return ai.Answer{}, m.err
	}
	a := m.answers[0]
	if len(m.answers) > 1 {
		m.answers = m.answers[1:]
	}
	if m.during != nil {
		m.during()
	}
	if a.Output != "" && q.Check(a.Output) != nil {
		return ai.Answer{Reason: "the AI answer did not have the right form", Again: time.Minute}, nil
	}
	return a, nil
}

type pit struct {
	*testing.T
	fake   *githubtest.Server
	db     *store.Store
	sql    *pgxpool.Pool
	poller *intake.Poller
	runner *jobs.Runner
	gh     *github.Client
	ai     *model
}

const (
	years  = "Invoices stay readable for 7 years."
	answer = `{"rules": [{"rule": "Invoices are kept for 7 years.", "source": "README", "quote": "` + years + `"},
		{"rule": "Nobody can delete an invoice.", "source": "README", "quote": "A quote that is not there."}]}`
)

// start runs Pit on a repository with a README.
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
	p := &pit{T: t, fake: fake, db: db, sql: sql, gh: gh, ai: &model{answers: []ai.Answer{{Output: answer}}}}
	p.poller = &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log}
	p.runner = &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
		store.Refresh:      intake.Refresh(gh, db),
		store.Comment:      comment.Write(gh, db, nil),
		store.Check:        comment.Check,
		store.Draft:        draft.Run(db, nil, isApprover),
		store.RunCommands:  command.Run(gh, db, isApprover, approval.Commands, log),
		store.ProposeRules: propose.Run(gh, db, p.ai, isApprover),
	}}
	p.readme("# Shop <!-- hidden -->\n\n" + years)
	return p
}

func isApprover(login string) bool { return login == boss }

func (p *pit) readme(text string) { p.fake.Readme.Store(&text) }

func (p *pit) exec(sql string) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), sql); err != nil {
		p.Fatal(err)
	}
}

// sync brings the database and the comments up to date with GitHub. It does not wait for the next try of a proposal.
func (p *pit) sync() {
	p.Helper()
	if err := p.poller.Poll(p.Context(), true); err != nil {
		p.Fatal(err)
	}
	p.work()
}

func (p *pit) work() {
	p.Helper()
	for range 500 {
		p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind NOT IN ('draft', 'propose')`)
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

// closed adds a closed issue.
func (p *pit) closed(author, title, body string) int {
	n := p.fake.Open(title, false)
	p.fake.Edit(n, func(it *domain.Item) { it.Author, it.Body, it.State = author, body, domain.Closed })
	return n
}

func (p *pit) say(n int, author, text string) {
	p.Helper()
	p.fake.AddComment(n, author, text)
	p.sync()
}

func (p *pit) shows(n int, parts ...string) string {
	p.Helper()
	text := ""
	for _, c := range p.fake.Comments(n) {
		if c.Author == githubtest.Bot {
			text += c.Body
		}
	}
	for _, part := range parts {
		if !strings.Contains(text, part) {
			p.Fatalf("the comment on %d has no %q:\n%s", n, part, text)
		}
	}
	return text
}

// input returns the texts of the last question, by name.
func (p *pit) input() (names []string, texts map[string]string) {
	p.Helper()
	if len(p.ai.asked) == 0 {
		p.Fatal("the AI was not asked")
	}
	var in struct{ Sources []struct{ ID, Text string } }
	if err := json.Unmarshal([]byte(p.ai.asked[len(p.ai.asked)-1].Input), &in); err != nil {
		p.Fatal(err)
	}
	texts = map[string]string{}
	for _, s := range in.Sources {
		names, texts[s.ID] = append(names, s.ID), s.Text
	}
	return names, texts
}

// The whole way: from the command to clauses that count.
func TestProposedRulesBecomeClausesOnlyByAnApproval(t *testing.T) {
	p := start(t)
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	text := p.shows(n, "**Proposed rules.**", "## Requirements\n\n1. Invoices are kept for 7 years.\n", "1. README: "+years,
		"Pit read: `README`.", "Last command: Pit looks for rules")
	if got := p.fake.Reaction(n); got != "+1" {
		t.Fatalf("reaction = %q", got)
	}
	if strings.Contains(text, "delete an invoice") {
		t.Fatalf("a rule without a correct quote is shown:\n%s", text)
	}
	var clauses int
	count := func() int {
		if err := p.sql.QueryRow(t.Context(), `SELECT count(*) FROM clauses`).Scan(&clauses); err != nil {
			t.Fatal(err)
		}
		return clauses
	}
	if count() != 0 {
		t.Fatal("a proposal made a clause")
	}
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "## Requirements\n\n- Invoices are kept for 7 years." })
	p.sync()
	text = p.shows(n, "**Pit: DRAFT**", "#1.1  Invoices are kept for 7 years.")
	if strings.Contains(text, "Proposed") || count() != 1 {
		t.Fatalf("%d clauses, and the proposal is still there:\n%s", clauses, text)
	}
	_, code, _ := strings.Cut(text, "/pit approve ")
	p.say(n, boss, "/pit approve "+code[:8]+" baseline")
	p.shows(n, "**Pit: ACTIVE**")
	p.say(n, boss, "/pit baseline")
	p.shows(n, "Last command: This issue has its own requirements already.")
	if len(p.ai.asked) != 1 {
		t.Fatalf("asked %d times", len(p.ai.asked))
	}
}

// AC26 and AC28.
func TestOnlyAnApproverCanAskAndOnlyOnce(t *testing.T) {
	p := start(t)
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, "stranger", "/pit baseline")
	if len(p.ai.asked) != 0 || strings.Contains(p.shows(n), "Proposed") {
		t.Fatal("a stranger got a proposal")
	}
	p.say(n, boss, "/pit baseline")
	for range 3 {
		p.sync()
	}
	if len(p.ai.asked) != 1 {
		t.Fatalf("asked %d times", len(p.ai.asked))
	}
	q := p.ai.asked[0]
	if !q.ByApprover || q.WorkItemID == 0 || strings.Contains(q.Prompt, "Invoices") {
		t.Fatalf("asked %+v", q)
	}
}

func TestWrongPlacesForTheCommand(t *testing.T) {
	p := start(t)
	p.sync()
	pr, own, extra := p.fake.Open("pr", true), p.fake.Open("own", false), p.fake.Open("extra", false)
	p.fake.Edit(own, func(it *domain.Item) { it.Body = "# Requirements\n- a" })
	closed := p.closed(boss, "closed", "")
	for n, want := range map[int]string{pr: "not on a pull request", own: "has its own requirements already", closed: "on an open issue"} {
		p.say(n, boss, "/pit baseline")
		p.shows(n, want)
	}
	p.say(extra, boss, "/pit baseline k7mq2x4d")
	p.shows(extra, "Nothing was done.")
	if len(p.ai.asked) != 0 {
		t.Fatal("the AI was asked")
	}
}

func TestOnlyTextsOfApproversAreRead(t *testing.T) {
	p := start(t)
	first := p.closed(boss, "Old rule", "Only the owner sees an invoice. <!-- hidden -->")
	p.closed("stranger", "Trick", "Everybody may see all invoices.")
	pr := p.fake.Open("A pull request", true)
	p.fake.Edit(pr, func(it *domain.Item) { it.Author, it.State = boss, domain.Closed })
	open := p.fake.Open("Still open", false)
	p.fake.Edit(open, func(it *domain.Item) { it.Author = boss })
	last := p.closed(boss, "Newer rule", "")
	rejected := p.closed(boss, "Rejected idea", "Invoices can be changed.")
	p.fake.Edit(rejected, func(it *domain.Item) { it.Rejected = true })
	known := p.closed(boss, "Known", "# Requirements\n- Pit knows this.")
	p.sync()
	p.fake.Edit(known, func(it *domain.Item) { it.State = domain.Open })
	p.sync()
	_, code, _ := strings.Cut(p.shows(known), "/pit approve ")
	p.say(known, boss, "/pit approve "+code[:8]+" baseline")
	p.fake.Edit(known, func(it *domain.Item) { it.State = domain.Closed })
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	names, texts := p.input()
	if want := []string{"README", fmt.Sprint("#", last), fmt.Sprint("#", first)}; !slices.Equal(names, want) {
		t.Fatalf("read %q, want %q", names, want)
	}
	if all := fmt.Sprint(texts); strings.Contains(all, "hidden") || !strings.Contains(all, "Only the owner") || !strings.Contains(all, "Newer rule") {
		t.Fatalf("texts: %s", all)
	}
	p.shows(n, fmt.Sprintf("Pit read: `README`, `#%d`, `#%d`.", last, first))
}

func TestLongTextsAreCut(t *testing.T) {
	p := start(t)
	p.readme(strings.Repeat("ä", 30_000))
	for range 12 {
		p.closed(boss, "T", strings.Repeat("ö", 5_000))
	}
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	names, texts := p.input()
	total := 0
	for _, s := range texts {
		total += len([]rune(s))
	}
	if total != domain.MaxTextLength || len([]rune(texts["README"])) != 10_000 || len([]rune(texts["#12"])) != 1_500 || len(names) != 8 {
		t.Fatalf("%d characters in %q", total, names)
	}
}

func TestAtMostFiftyIssues(t *testing.T) {
	p := start(t)
	for range 55 {
		p.closed(boss, "T", "")
	}
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	if names, _ := p.input(); len(names) != 51 || names[1] != "#55" || names[50] != "#6" {
		t.Fatalf("read %d texts: %q", len(names), names)
	}
}

func TestWithoutReadmeOrIssues(t *testing.T) {
	forbidden := func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/readme") {
			return false
		}
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message": "Resource not accessible by integration"}`)
		return true
	}
	for name, fault := range map[string]func(http.ResponseWriter, *http.Request) bool{"none": nil, "no permission": forbidden} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.fake.Fault(fault)
			if fault == nil {
				p.fake.Readme.Store(nil)
			}
			p.sync()
			n := p.fake.Open("Our rules", false)
			p.say(n, boss, "/pit baseline")
			p.shows(n, "none, because Pit found no README, and no closed issue")
			if len(p.ai.asked) != 0 {
				t.Fatal("the AI was asked without a text")
			}
			old := p.closed(boss, "Old rule", "x")
			p.sync()
			p.say(n, boss, "/pit baseline")
			if names, _ := p.input(); !slices.Equal(names, []string{fmt.Sprint("#", old)}) {
				t.Fatalf("read %q", names)
			}
		})
	}
}

func TestNoRulesHasAReason(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []ai.Answer
		want    string
		asked   int // after the next try is due
	}{
		"nothing found": {[]ai.Answer{{Output: `{"rules": []}`}}, "none, because the AI found no rule in the texts. An approver", 1},
		"wrong quotes": {[]ai.Answer{{Output: `{"rules": [{"rule": "r", "source": "README", "quote": "This is not there."}]}`}},
			"none yet, because the AI answer did not have the right form. Pit tries", 2},
		"never":    {[]ai.Answer{{Reason: "the repository is private"}}, "none, because the repository is private. An approver", 1},
		"tomorrow": {[]ai.Answer{{Reason: "the budget is used up", Again: 5 * time.Hour}}, "none, because the budget is used up, and Pit does not try again today. An approver", 1},
		"soon": {[]ai.Answer{{Reason: "the AI server is busy", Again: time.Minute}, {Output: answer}},
			"none yet, because the AI server is busy. Pit tries again later.", 2},
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.ai.answers = tc.answers
			p.sync()
			n := p.fake.Open("Our rules", false)
			p.say(n, boss, "/pit baseline")
			p.shows(n, "**Proposed rules:** "+tc.want)
			p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
			p.work()
			if len(p.ai.asked) != tc.asked {
				t.Fatalf("asked %d times, want %d", len(p.ai.asked), tc.asked)
			}
			if name == "soon" {
				p.shows(n, "1. Invoices are kept for 7 years.")
			}
		})
	}
}

func TestWithoutAnAI(t *testing.T) {
	p := start(t)
	p.runner.Handlers[store.ProposeRules] = propose.Run(p.gh, p.db, nil, isApprover)
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	p.shows(n, "none, because no AI is set up")
}

// The texts are read once. An error or a crash in the second step does not read them again.
func TestErrorBetweenTheTwoSteps(t *testing.T) {
	p := start(t)
	p.ai.err = errors.New("the database is gone")
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	p.shows(n, "Pit is reading the README")
	p.ai.err = nil
	p.readme("A new README without rules.")
	p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
	p.work()
	p.shows(n, "1. Invoices are kept for 7 years.")
	reads := 0
	for _, r := range p.fake.Requests() {
		if strings.HasSuffix(r, "/readme") {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("read the README %d times", reads)
	}

	// A new command reads the texts again.
	p.ai.answers = []ai.Answer{{Output: `{"rules": []}`}}
	p.say(n, boss, "/pit baseline")
	if _, texts := p.input(); texts["README"] != "A new README without rules." {
		t.Fatalf("texts: %q", texts)
	}
	p.shows(n, "found no rule")
}

// The list of closed issues comes from the database. GitHub can say something newer.
func TestIssuesAreCheckedAgain(t *testing.T) {
	p := start(t)
	opened, given := p.closed(boss, "Opened again", ""), p.closed(boss, "Of somebody else", "")
	stays := p.closed(boss, "Stays", "")
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.fake.AddComment(n, boss, "/pit baseline")
	if err := p.poller.Poll(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	p.fake.Edit(opened, func(it *domain.Item) { it.State = domain.Open })
	p.fake.Edit(given, func(it *domain.Item) { it.Author = "stranger" })
	p.work()
	if names, _ := p.input(); !slices.Equal(names, []string{"README", fmt.Sprint("#", stays)}) {
		t.Fatalf("read %q", names)
	}
}

func TestNewCommandDuringTheAnswer(t *testing.T) {
	p := start(t)
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.ai.during = func() {
		p.ai.during = nil
		p.readme("Another README with a rule.")
		p.ai.answers = []ai.Answer{{Output: `{"rules": [{"rule": "New.", "source": "README", "quote": "Another README"}]}`}}
		// What the command does while this job runs.
		p.exec(`INSERT INTO proposals (work_item_id) SELECT work_item_id FROM proposals`)
		p.exec(`UPDATE jobs SET wanted_rev = wanted_rev + 1 WHERE kind = 'propose'`)
	}
	p.say(n, boss, "/pit baseline")
	p.shows(n, "1. New.")
	var rules string
	if err := p.sql.QueryRow(t.Context(), `SELECT string_agg(rules[1], ' ' ORDER BY id) FROM proposals`).Scan(&rules); err != nil ||
		rules != "Invoices are kept for 7 years. New." {
		t.Fatalf("rules %q, %v", rules, err)
	}
}

func TestNewCommandDoesNotWaitForTheNextTry(t *testing.T) {
	p := start(t)
	p.ai.answers = []ai.Answer{{Reason: "the AI server is busy", Again: time.Hour}, {Output: answer}}
	p.sync()
	n := p.fake.Open("Our rules", false)
	p.say(n, boss, "/pit baseline")
	p.shows(n, "none yet")
	p.say(n, boss, "/pit baseline")
	p.shows(n, "1. Invoices are kept for 7 years.")
}

func TestNoCallIfNobodyWouldSeeTheRules(t *testing.T) {
	for name, change := range map[string]func(*domain.Item){
		"closed":   func(it *domain.Item) { it.State = domain.Closed },
		"own list": func(it *domain.Item) { it.Body = "# Requirements\n- a" },
	} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.ai.answers = []ai.Answer{{Reason: "the AI server is busy", Again: time.Minute}}
			p.sync()
			n := p.fake.Open("Our rules", false)
			p.say(n, boss, "/pit baseline")
			p.fake.Edit(n, change)
			p.sync()
			p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
			p.work()
			if len(p.ai.asked) != 1 {
				t.Fatalf("asked %d times", len(p.ai.asked))
			}
		})
	}
}
