package comment_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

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

type pit struct {
	*testing.T
	fake   *githubtest.Server
	sql    *pgxpool.Pool
	poller *intake.Poller
	runner *jobs.Runner
	drafts *jobs.Runner
}

// start runs Pit with an empty database on a GitHub server.
func start(t *testing.T, fake *githubtest.Server) *pit {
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
	gh, err := github.New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	return &pit{
		T: t, fake: fake, sql: sql,
		poller: &intake.Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log},
		runner: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
			store.Refresh: intake.Refresh(gh, db),
			store.Comment: comment.Write(gh, db, nil),
			store.Check:   comment.Check,
		}},
		drafts: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{
			store.Draft: draft.Run(db, nil, func(string) bool { return false }),
		}},
	}
}

func (p *pit) exec(sql string) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), sql); err != nil {
		p.Fatal(err)
	}
}

func (p *pit) poll() {
	p.Helper()
	if err := p.poller.Poll(p.Context(), true); err != nil {
		p.Fatal(err)
	}
}

// once runs one job, but no draft.
func (p *pit) once() bool { return p.run(p.runner) }

func (p *pit) run(r *jobs.Runner) bool {
	p.Helper()
	worked, err := r.Once(p.Context())
	if err != nil {
		p.Error(err)
	}
	return worked
}

// work runs all jobs that are due. With later, it also runs those that wait.
func (p *pit) work(later bool) {
	p.Helper()
	for range 200 {
		if later {
			p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
		}
		if !p.once() && !p.run(p.drafts) {
			return
		}
	}
	p.Fatal("the jobs never end")
}

func (p *pit) mine(number int) (own []githubtest.Comment) {
	for _, c := range p.fake.Comments(number) {
		if c.Author == githubtest.Bot {
			own = append(own, c)
		}
	}
	return own
}

// mustHaveOne checks that there is one comment and that it shows the newest snapshot.
func (p *pit) mustHaveOne(number int) githubtest.Comment {
	p.Helper()
	own := p.mine(number)
	if len(own) != 1 {
		p.Fatalf("item %d has %d comments of Pit, want 1: %+v", number, len(own), own)
	}
	var id int64
	if err := p.sql.QueryRow(p.Context(), `SELECT id FROM work_items WHERE number = $1`, number).Scan(&id); err != nil {
		p.Fatal(err)
	}
	snap, err := p.runner.Store.Snapshot(p.Context(), id)
	if err != nil {
		p.Fatal(err)
	}
	r, drafting, err := p.runner.Store.Requirement(p.Context(), id)
	if err != nil {
		p.Fatal(err)
	}
	links, err := p.runner.Store.Links(p.Context(), id)
	if err != nil {
		p.Fatal(err)
	}
	if want := comment.Text(comment.View{Snapshot: snap, Drafting: drafting, Requirement: r, Links: links}); own[0].Body != want {
		p.Fatalf("the comment is not current\n got %q\nwant %q", own[0].Body, want)
	}
	return own[0]
}

func title(s string) func(*domain.Item) { return func(it *domain.Item) { it.Title = s } }

func TestAC29_PollingAloneLeadsToOneComment(t *testing.T) {
	fake := githubtest.New(t)
	for range 200 {
		fake.Open("old", false)
	}
	p := start(t, fake)
	p.poll()
	p.work(true)
	for n := 1; n <= 200; n++ {
		if len(p.fake.Comments(n)) != 0 {
			t.Fatalf("Pit wrote on the old issue %d", n)
		}
	}
	n := fake.Open("new", false)
	pr := fake.Open("new pull request", true)
	p.poll()
	p.work(false)
	p.mustHaveOne(n)
	if c := p.mustHaveOne(pr); !strings.Contains(c.Body, "head `") {
		t.Fatalf("the comment does not name the head: %s", c.Body)
	}
}

func TestAC12_RepeatedJobsLeaveOneCurrentComment(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", false)
	for i := range 5 {
		p.fake.Edit(n, title(fmt.Sprint("title ", i)))
		p.poll()
		p.work(true)
		p.mustHaveOne(n)
	}
	writes := p.writes()
	p.exec(`UPDATE jobs SET state = 'pending', wanted_rev = wanted_rev + 1`)
	p.poll()
	p.work(true)
	if more := p.writes() - writes; more != 0 {
		t.Fatalf("Pit wrote %d times without a change", more)
	}
}

func (p *pit) writes() (n int) {
	for _, r := range p.fake.Requests() {
		if !strings.HasPrefix(r, "GET") && strings.Contains(r, "comments") {
			n++
		}
	}
	return n
}

// The connection breaks at each request in turn, before or after GitHub did the work.
func TestAC12_CrashAtEachStep(t *testing.T) {
	for _, after := range []bool{false, true} {
		for step := range 8 {
			t.Run(fmt.Sprintf("step %d, after %v", step, after), func(t *testing.T) {
				p := start(t, githubtest.New(t))
				p.poll()
				n := p.fake.Open("one", false)
				p.poll()
				requests := 0
				p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
					if requests++; requests != step+1 {
						return false
					}
					if after && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
						p.fake.Do(httpDiscard{}, r)
					}
					w.WriteHeader(http.StatusBadGateway)
					return true
				})
				p.work(true)
				p.mustHaveOne(n)
				p.fake.Fault(nil)
				p.fake.Edit(n, title("two"))
				p.poll()
				p.work(true)
				p.mustHaveOne(n)
			})
		}
	}
}

type httpDiscard struct{}

func (httpDiscard) Header() http.Header         { return http.Header{} }
func (httpDiscard) Write(b []byte) (int, error) { return len(b), nil }
func (httpDiscard) WriteHeader(int)             {}

// The old worker already passed its lease check. Its request reaches GitHub after the new worker is done.
func TestAC12_OldWorkerWritesLate(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			p := start(t, githubtest.New(t))
			p.poll()
			n := p.fake.Open("one", false)
			p.poll()
			if method == http.MethodPatch { // The comment exists, and now an edit is due.
				p.work(true)
				p.fake.Edit(n, title("two"))
				p.poll()
			}
			if !p.once() { // refresh
				t.Fatal("no refresh job")
			}

			held, release := make(chan struct{}), make(chan struct{})
			var taken atomic.Bool
			p.fake.Before(func(r *http.Request) {
				if r.Method == method && strings.Contains(r.URL.Path, "/comments") && !taken.Swap(true) {
					close(held)
					<-release
				}
			})
			var old sync.WaitGroup
			old.Go(func() { p.once() })
			<-held
			p.fake.Edit(n, title("three"))
			p.poll()
			p.exec(`UPDATE jobs SET lease_until = now() - interval '1 second' WHERE state = 'running'`)
			// Another engine has its own connection and its own limits.
			other := *p
			other.runner = second(t, p)
			other.work(false)
			p.mustHaveOne(n)
			close(release)
			old.Wait()
			first := p.mine(n)[0].ID
			if own := p.mine(n); method == http.MethodPost && len(own) < 2 {
				t.Fatalf("the late write did not happen: %+v", own)
			}
			p.work(true)
			if c := p.mustHaveOne(n); c.ID != first {
				t.Fatalf("Pit kept comment %d, want the oldest one, %d", c.ID, first)
			}
		})
	}
}

// A worker that lost its job while it was reading must not write at all.
func TestWorkerWithoutItsLeaseDoesNotWrite(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", false)
	p.poll()
	p.once() // refresh
	p.fake.Before(func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/1/comments") {
			p.exec(`UPDATE jobs SET lease_until = now() + interval '5 seconds' WHERE state = 'running'`)
		}
	})
	p.once()
	if own := p.mine(n); len(own) != 0 {
		t.Fatalf("the worker wrote with almost no lease left: %+v", own)
	}
}

// A maintainer deletes the comment between Pit's look and its edit.
func TestCommentDeletedDuringTheEdit(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", false)
	p.poll()
	p.work(true)
	p.fake.Edit(n, title("two"))
	p.poll()
	p.fake.Before(func(r *http.Request) {
		if r.Method == http.MethodPatch {
			p.fake.Before(nil)
			p.fake.RemoveComment(p.mine(n)[0].ID)
		}
	})
	for p.once() { // without a second try
	}
	p.mustHaveOne(n)
}

func TestNewCommentIsVisibleLate(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", true) // It has no draft that edits the comment again.
	p.poll()
	p.fake.Before(func(r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			p.fake.DelayComments(1)
		}
	})
	p.work(true)
	p.mustHaveOne(n)
	if w := p.writes(); w != 1 {
		t.Fatalf("Pit wrote %d times, want 1", w)
	}
}

// If Pit cannot recognise its own comments, it must stop and not write one after the other.
func TestUnknownOwnName(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", false)
	p.poll()
	p.fake.WriteAs("another-name[bot]")
	p.work(true)
	if all := p.fake.Comments(n); len(all) != 1 {
		t.Fatalf("Pit wrote %d comments, want 1", len(all))
	}
}

func TestCheckIsRequestedEvenIfTheJobFailsAfterTheWrite(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	p.fake.Open("one", false)
	p.poll()
	p.once() // refresh
	wrote := false
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if wrote {
			w.WriteHeader(http.StatusBadGateway)
		}
		wrote = wrote || r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/1/comments")
		return wrote && r.Method == http.MethodGet
	})
	p.once()
	var n int
	if err := p.sql.QueryRow(t.Context(), `SELECT count(*) FROM jobs WHERE kind = 'check' AND state = 'pending'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if !wrote || n != 1 {
		t.Fatalf("wrote: %v, check jobs: %d, want 1", wrote, n)
	}
}

// Two engines with separate databases are not supported, but they must not write forever.
func TestTwoEnginesComeToRest(t *testing.T) {
	fake := githubtest.New(t)
	a, b := start(t, fake), start(t, fake)
	a.poll()
	b.poll()
	n := fake.Open("one", false)
	for i := range 3 {
		fake.Edit(n, title(fmt.Sprint(i)))
		a.poll()
		a.work(true)
	}
	b.poll()
	b.work(true)
	writes := a.writes()
	for range 5 {
		for _, p := range []*pit{a, b} {
			p.exec(`UPDATE jobs SET state = 'pending', wanted_rev = wanted_rev + 1 WHERE kind = 'check'`)
			p.work(true)
		}
	}
	if more := a.writes() - writes; more != 0 {
		t.Fatalf("two engines wrote %d more times without a change", more)
	}
}

func TestStrangeRevisionIsRepaired(t *testing.T) {
	for _, revision := range []string{"2147483647", "99999999999999999999"} {
		p := start(t, githubtest.New(t))
		p.poll()
		n := p.fake.Open("one", false)
		p.fake.AddComment(n, githubtest.Bot, "<!-- pit item=1 revision="+revision+" -->\nedited by a person")
		p.poll()
		p.work(true)
		p.mustHaveOne(n)
	}
}

func second(t *testing.T, p *pit) *jobs.Runner {
	gh, err := github.New(p.fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	gh.WriteGap = 0
	r := *p.runner
	r.Handlers = map[store.Kind]jobs.Handler{
		store.Refresh: intake.Refresh(gh, r.Store), store.Comment: comment.Write(gh, r.Store, nil), store.Check: comment.Check,
	}
	return &r
}

func TestAC12_LostDatabase(t *testing.T) {
	fake := githubtest.New(t)
	p := start(t, fake)
	p.poll()
	n := fake.Open("one", false)
	for i := range 3 {
		fake.Edit(n, title(fmt.Sprint(i)))
		p.poll()
		p.work(true)
	}
	before := p.mustHaveOne(n)
	fake.Edit(n, title("changed while Pit was off"))

	p = start(t, fake)
	p.poll()
	p.work(true)
	after := p.mustHaveOne(n)
	if after.ID != before.ID || !strings.Contains(after.Body, "revision=3 ") {
		t.Fatalf("got %+v, want the same comment, and a revision that does not go back from %+v", after, before)
	}
}

func TestOnlyOwnCommentsCount(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("one", false)
	p.fake.AddComment(n, "somebody", "<!-- pit item=1 revision=99 -->\ncopied")
	p.fake.AddComment(n, githubtest.Bot, "<!-- pit item=7 revision=99 -->\nabout something else")
	p.poll()
	p.work(true)
	all := p.fake.Comments(n)
	if len(all) != 3 || !strings.Contains(all[2].Body, "revision=1 ") {
		t.Fatalf("comments = %+v", all)
	}
}

func TestClosedAndDeletedItems(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	shut, talked, gone := p.fake.Open("a", false), p.fake.Open("b", false), p.fake.Open("c", false)
	closed := func(it *domain.Item) { it.State = domain.Closed }
	p.fake.Edit(shut, closed)
	p.poll()
	p.work(true)
	if own := p.mine(shut); len(own) != 0 {
		t.Fatalf("Pit started to talk on a closed issue: %+v", own)
	}
	p.fake.Edit(talked, closed)
	p.fake.Delete(gone)
	p.poll()
	p.work(true)
	if c := p.mustHaveOne(talked); !strings.Contains(c.Body, "closed") {
		t.Fatalf("comment = %s", c.Body)
	}
}

func TestDeletedCommentComesBackWithTheNextChange(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	n := p.fake.Open("a", false)
	p.poll()
	p.work(true)
	p.fake.RemoveComment(p.mine(n)[0].ID)
	p.fake.Edit(n, title("b"))
	p.poll()
	p.work(true)
	p.mustHaveOne(n)
}

func TestCheckWaits(t *testing.T) {
	p := start(t, githubtest.New(t))
	p.poll()
	p.fake.Open("a", false)
	p.poll()
	p.work(false)
	var wait time.Duration
	if err := p.sql.QueryRow(t.Context(), `SELECT run_after - now() FROM jobs WHERE kind = 'check' AND state = 'pending'`).Scan(&wait); err != nil {
		t.Fatal(err)
	}
	if wait < 80*time.Second || wait > 90*time.Second {
		t.Fatalf("the check waits %v, want about 90s", wait)
	}
}
