package comment_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

// startBox runs Pit with the line in the checks box, and returns its log. The titles are of pull requests that are older
// than the first scan.
func startBox(t *testing.T, old ...string) (*pit, *bytes.Buffer) {
	p := start(t, githubtest.New(t))
	for _, title := range old {
		p.fake.Open(title, true)
	}
	gh, err := github.New(p.fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	var logs bytes.Buffer
	p.runner.Handlers["box"] = comment.Box(gh, p.runner.Store, slog.New(slog.NewTextHandler(&logs, nil)))
	p.poll()
	return p, &logs
}

func (p *pit) head(number int) string {
	for _, it := range p.fake.Items() {
		if it.Number == number {
			return it.HeadSHA
		}
	}
	return ""
}

// line checks that the newest commit has one grey line and returns it.
func (p *pit) line(number int) githubtest.CheckRun {
	p.Helper()
	all := p.fake.CheckRuns(p.head(number))
	if len(all) != 1 || all[0].Name != "Pit" || all[0].Conclusion != "neutral" {
		p.Fatalf("lines %+v, want one grey line of Pit", all)
	}
	return all[0]
}

func (p *pit) lineWrites() (n int) {
	for _, r := range p.fake.Requests() {
		if !strings.HasPrefix(r, "GET ") && strings.Contains(r, "/check-runs") {
			n++
		}
	}
	return n
}

func TestLineFollowsThePullRequest(t *testing.T) {
	p, _ := startBox(t)
	issue, pr := p.fake.Open("rules", false), p.fake.Open("work", true)
	p.poll()
	p.work(true)
	if got := p.line(pr); got.Title != "No requirement linked" || !strings.Contains(got.Summary, "does not block") {
		t.Fatalf("line %+v", got)
	}
	if n := p.lineWrites(); n != 1 {
		t.Fatalf("%d writes for one line, want 1", n)
	}

	first := p.line(pr).ID
	p.fake.Edit(issue, func(it *domain.Item) { it.Body = "## Requirements\n\n- Invoices stay.\n" })
	p.fake.Edit(pr, func(it *domain.Item) { it.Body = "Requirement: #1" })
	p.poll()
	p.work(true)
	if got := p.line(pr); got.ID != first || got.Title != "Requirement #1: not approved yet" {
		t.Fatalf("line %+v, want a new title on line %d", got, first)
	}

	p.fake.Push(pr)
	p.poll()
	p.work(true)
	if got := p.line(pr); got.ID == first {
		t.Fatal("the new commit has no line of its own")
	}
}

func TestLineOnlyOnOpenPullRequests(t *testing.T) {
	p, _ := startBox(t)
	p.fake.Open("an issue", false)
	pr := p.fake.Open("work", true)
	p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Closed })
	p.poll()
	p.work(true)
	if n := p.lineWrites(); n != 0 {
		t.Fatalf("%d writes, want none", n)
	}
}

// An App that was created earlier has no permission for the line. The rest of Pit must not notice it.
func TestWithoutThePermissionOnlyTheLineIsMissing(t *testing.T) {
	for name, method := range map[string]string{"private repository": http.MethodGet, "public repository": http.MethodPost} {
		t.Run(name, func(t *testing.T) {
			p, logs := startBox(t)
			p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != method || !strings.HasSuffix(r.URL.Path, "/check-runs") {
					return false
				}
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"message": "Resource not accessible by integration"}`))
				return true
			})
			one, two := p.fake.Open("one", true), p.fake.Open("two", true)
			p.poll()
			p.work(true)
			p.fake.Edit(one, title("changed"))
			p.poll()
			p.work(true) // It fails if the jobs never end.
			p.mustHaveOne(one)
			p.mustHaveOne(two)
			if n := strings.Count(logs.String(), "Checks: Read and write"); n != 1 {
				t.Fatalf("%d warnings, want 1:\n%s", n, logs)
			}
			if n := p.lineWrites(); n > 1 {
				t.Fatalf("%d writes, want at most 1", n)
			}
			var failed int
			if err := p.sql.QueryRow(t.Context(), `SELECT count(*) FROM jobs WHERE state = 'failed' OR attempts > 0`).Scan(&failed); err != nil || failed != 0 {
				t.Fatalf("%d failed jobs, %v", failed, err)
			}
		})
	}
}

// GitHub can refuse a line for a reason that Pit does not know.
func TestRefusedLineIsNotTriedForever(t *testing.T) {
	p, _ := startBox(t)
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/check-runs") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return true
		}
		return false
	})
	pr := p.fake.Open("work", true)
	p.poll()
	p.work(true)
	p.mustHaveOne(pr)
}

func TestLineOfAnotherAppStays(t *testing.T) {
	p, _ := startBox(t)
	pr := p.fake.Open("work", true)
	other := githubtest.CheckRun{SHA: p.head(pr), Name: "Pit", Conclusion: "success", Title: "other", App: 7}
	p.fake.AddCheckRun(other)
	p.poll()
	p.work(true)
	all := p.fake.CheckRuns(p.head(pr))
	if len(all) != 2 || all[0].Title != "other" || all[1].Conclusion != "neutral" {
		t.Fatalf("lines %+v", all)
	}
}

// A worker that lost its job can write an old text after the new one. The look after each write repairs it.
func TestLateLineIsRepaired(t *testing.T) {
	p, _ := startBox(t)
	pr := p.fake.Open("work", true)
	p.poll()
	p.work(false) // The look waits.
	late := p.line(pr)
	late.Title, late.Conclusion = "old", "success"
	p.fake.AddCheckRun(late)
	p.work(true)
	if got := p.line(pr); got.Title != "No requirement linked" {
		t.Fatalf("line %+v", got)
	}
}

// One branch can have pull requests into two branches. They share the commit and so the line.
func TestTwoPullRequestsWithTheSameCommit(t *testing.T) {
	p, _ := startBox(t)
	one, two := p.fake.Open("one", true), p.fake.Open("two", true)
	sha := p.head(one)
	p.fake.Edit(two, func(it *domain.Item) { it.HeadSHA, it.Body = sha, "Requirement: #9" })
	p.poll()
	p.work(true) // It fails if the jobs never end.
	if got := p.line(one); got.Title != "No requirement linked" {
		t.Fatalf("line %+v, want the one of the first pull request", got)
	}
	p.fake.Edit(one, func(it *domain.Item) { it.State = domain.Closed })
	p.poll()
	p.work(true)
	if got := p.line(two); got.Title != "Requirement #9: not found" {
		t.Fatalf("line %+v, want the one of the second pull request", got)
	}
}

func TestLineIsNotWrittenWithoutTheLease(t *testing.T) {
	p, _ := startBox(t)
	p.fake.Open("work", true)
	p.fake.Before(func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs") {
			p.exec(`UPDATE jobs SET lease_until = now() WHERE kind = 'box'`)
		}
	})
	p.poll()
	for range 20 {
		p.once()
	}
	if n := p.lineWrites(); n != 0 {
		t.Fatalf("%d writes without a lease", n)
	}
}

// Pit leaves pull requests alone that are older than its first scan, until they change.
func TestOldPullRequestWithTheSameCommit(t *testing.T) {
	p, _ := startBox(t, "old")
	sha := p.head(1)
	pr := p.fake.Open("new", true)
	p.fake.Edit(pr, func(it *domain.Item) { it.HeadSHA, it.Body = sha, "Requirement: #9" })
	p.poll()
	p.work(true)
	if n := len(p.mine(1)); n != 0 {
		t.Fatalf("%d comments on the old pull request, want none", n)
	}
	if got := p.line(pr); got.Title != "Requirement #9: not found" {
		t.Fatalf("line %+v, want the one of the new pull request", got)
	}
}
