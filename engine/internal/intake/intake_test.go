package intake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

const secret = "webhook test"

type pit struct {
	*testing.T
	fake   *githubtest.Server
	sql    *pgxpool.Pool
	poller *Poller
	runner *jobs.Runner
	hook   *Webhook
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
	return &pit{
		T: t, fake: fake, sql: sql,
		poller: &Poller{GitHub: gh, Store: db, Repo: githubtest.Repo, Log: log},
		runner: &jobs.Runner{Store: db, Log: log, Handlers: map[store.Kind]jobs.Handler{store.Refresh: Refresh(gh, db)}},
		hook:   &Webhook{Store: db, Repo: githubtest.Repo, Secret: secret, Log: log},
	}
}

func (p *pit) exec(sql string) {
	p.Helper()
	if _, err := p.sql.Exec(p.Context(), sql); err != nil {
		p.Fatal(err)
	}
}

func (p *pit) count(sql string) (n int) {
	p.Helper()
	if err := p.sql.QueryRow(p.Context(), sql).Scan(&n); err != nil {
		p.Fatal(err)
	}
	return n
}

func (p *pit) poll(full bool) {
	p.Helper()
	if err := p.poller.Poll(p.Context(), full); err != nil {
		p.Fatal(err)
	}
}

// work runs all jobs, without the waits. It returns how many ran.
func (p *pit) work() (n int) {
	p.Helper()
	for {
		p.exec(`UPDATE jobs SET run_after = now() WHERE state = 'pending'`)
		worked, err := p.runner.Once(p.Context())
		if err != nil {
			p.Fatal(err)
		}
		if !worked {
			return n
		}
		if n++; n > 1000 {
			p.Fatal("the jobs never end")
		}
	}
}

// saved returns the current content in the database, ordered by number.
func (p *pit) saved() []domain.Item {
	p.Helper()
	rows, err := p.sql.Query(p.Context(), `
		SELECT DISTINCT ON (w.number) w.number, is_pr, state, title, body, author, head_sha, base_branch
		FROM work_items w JOIN snapshots s ON s.work_item_id = w.id ORDER BY w.number, seq DESC`)
	if err != nil {
		p.Fatal(err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (it domain.Item, err error) {
		err = row.Scan(&it.Number, &it.IsPR, &it.State, &it.Title, &it.Body, &it.Author, &it.HeadSHA, &it.BaseBranch)
		return it, err
	})
	if err != nil {
		p.Fatal(err)
	}
	return items
}

// mustEqualGitHub compares the database with the server. Deleted items must be marked as gone.
func (p *pit) mustEqualGitHub() {
	p.Helper()
	var saved []domain.Item
	for _, it := range p.saved() {
		if it.State != domain.Gone {
			saved = append(saved, it)
		}
	}
	want := p.fake.Items()
	for i := range min(len(want), len(saved)) {
		if want[i].State != domain.Open && saved[i].HeadSHA == "" {
			want[i].Head = domain.Head{} // The list of closed pull requests has no heads.
		}
	}
	if !slices.Equal(saved, want) {
		p.Fatalf("the database is not equal to GitHub\n got %+v\nwant %+v", saved, want)
	}
}

func (p *pit) deliver(id, event, body string) int {
	r := httptest.NewRequestWithContext(p.Context(), http.MethodPost, "/webhook", strings.NewReader(body))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-GitHub-Delivery", id)
	r.Header.Set("X-GitHub-Event", event)
	w := httptest.NewRecorder()
	p.hook.ServeHTTP(w, r)
	return w.Code
}

func payload(kind string, number int) string {
	return fmt.Sprintf(`{"repository":{"full_name":"owner/repo"},%q:{"number":%d}}`, kind, number)
}

func TestAC1_RepeatedDeliveryStartsOneJob(t *testing.T) {
	p := start(t)
	n := p.fake.Open("one", false)
	p.poll(true)
	p.fake.Edit(n, func(it *domain.Item) { it.Title = "two" })

	send := func() {
		if code := p.deliver("same-id", "issues", payload("issue", n)); code != http.StatusAccepted {
			t.Errorf("status = %d, want 202", code)
		}
	}
	var copies sync.WaitGroup
	for range 10 {
		copies.Go(send)
	}
	copies.Wait()
	if d, j, rev := p.count(`SELECT count(*) FROM deliveries`), p.count(`SELECT count(*) FROM jobs`), p.count(`SELECT max(wanted_rev) FROM jobs`); d != 1 || j != 1 || rev != 1 {
		t.Fatalf("deliveries = %d, jobs = %d, wanted_rev = %d, want 1 of each", d, j, rev)
	}
	if ran := p.work(); ran != 1 {
		t.Fatalf("%d jobs ran, want 1", ran)
	}
	p.mustEqualGitHub()

	send() // GitHub can repeat a delivery much later.
	if ran := p.work(); ran != 0 {
		t.Fatalf("a late copy started %d jobs", ran)
	}
}

func TestAC2_DatabaseBecomesEqualToGitHub(t *testing.T) {
	for range 5 {
		seed := rand.Uint64()
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) { chaos(t, rand.New(rand.NewPCG(seed, 0))) })
	}
}

func chaos(t *testing.T, r *rand.Rand) {
	p := start(t)
	var numbers []int
	var waiting []string // webhook bodies that GitHub has not delivered yet
	edit := func() {
		n := numbers[r.IntN(len(numbers))]
		kind := "issue"
		switch r.IntN(7) {
		case 0:
			isPR := r.IntN(2) == 0
			n = p.fake.Open(fmt.Sprint("new ", r.IntN(100)), isPR)
			numbers = append(numbers, n)
		case 1:
			p.fake.Edit(n, func(it *domain.Item) { it.Title = fmt.Sprint("title ", r.IntN(100)) })
		case 2:
			p.fake.Edit(n, func(it *domain.Item) { it.Body = fmt.Sprint("body ", r.IntN(100)) })
		case 3:
			p.fake.Edit(n, func(it *domain.Item) {
				if it.State = domain.Closed; it.IsPR && r.IntN(2) == 0 {
					it.State = domain.Merged
				}
			})
		case 4:
			p.fake.Edit(n, func(it *domain.Item) {
				if it.State == domain.Closed {
					it.State = domain.Open
				}
			})
		case 5:
			p.fake.Edit(n, func(it *domain.Item) {
				if it.IsPR && it.State == domain.Open {
					it.HeadSHA = fmt.Sprintf("%040x", r.Uint64())
				}
			})
		case 6:
			p.fake.Delete(n)
		}
		waiting = append(waiting, payload(kind, n))
	}
	for range 8 {
		numbers = append(numbers, p.fake.Open("first", r.IntN(2) == 0))
	}

	// Things also change and break while Pit reads.
	var mu sync.Mutex // Requests are handled on other goroutines.
	p.fake.Before(func(*http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.IntN(4) == 0 {
			edit()
		}
	})
	p.fake.Fault(func(w http.ResponseWriter, _ *http.Request) bool {
		if r.IntN(12) == 0 {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	var wait *github.Wait
	for i := range 80 {
		switch r.IntN(6) {
		case 0:
			mu.Lock()
			edit()
			mu.Unlock()
		case 1, 2: // Webhooks come late, in any order, twice or never.
			if len(waiting) > 0 {
				body := waiting[r.IntN(len(waiting))]
				p.deliver(fmt.Sprint(i), "issues", body)
			}
		case 3:
			if err := p.poller.Poll(t.Context(), r.IntN(3) == 0); err != nil && !errors.As(err, &wait) {
				t.Fatal(err)
			}
		case 4:
			if _, err := p.runner.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
		case 5: // A worker dies in the middle of its job.
			if _, err := p.runner.Store.Claim(t.Context(), store.Refresh); err != nil {
				t.Fatal(err)
			}
			p.exec(`UPDATE jobs SET lease_until = now() - interval '1 second' WHERE state = 'running'`)
		}
	}

	// GitHub is healthy and quiet again.
	p.fake.Before(nil)
	p.fake.Fault(nil)
	p.poll(true)
	if _, err := p.poller.Store.RetryFailed(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.work()
	p.mustEqualGitHub()

	// Now there is no difference, so another look starts nothing.
	p.poll(true)
	if ran := p.work(); ran != 0 {
		t.Fatalf("%d jobs ran without a change", ran)
	}
}

// Only the small polls run here, so the saved time must be right. No poll may start later than a change it missed.
func TestSmallPollsMissNothing(t *testing.T) {
	const year = 365 * 24 * time.Hour
	for name, move := range map[string]time.Duration{"clock behind": -20 * year, "clock ahead": 0} {
		t.Run(name, func(t *testing.T) {
			p := start(t)
			p.fake.Advance(move)
			for range 12 {
				p.fake.Open("old", false)
			}
			p.poll(true)
			for round := range 4 {
				for n := 7; n <= 12; n++ {
					p.fake.Edit(n, func(it *domain.Item) { it.Body = fmt.Sprint(round) })
				}
				// Other items change between two pages. The time on the second page is too late for them.
				lists := 0
				p.fake.Before(func(r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/issues") {
						if lists++; lists == 2 {
							for n := 1; n <= 3; n++ {
								p.fake.Edit(n, func(it *domain.Item) { it.Title = fmt.Sprint(round) })
							}
							p.fake.Advance(time.Hour)
						}
					}
				})
				p.poll(false)
				p.fake.Before(nil)
				p.work()
			}
			p.poll(false)
			p.work()
			p.mustEqualGitHub()
		})
	}
}

func TestDeletionDuringTheFirstScan(t *testing.T) {
	p := start(t)
	for range 10 {
		p.fake.Open("old", false)
	}
	lists := 0
	p.fake.Before(func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/issues") {
			if lists++; lists == 2 {
				p.fake.Delete(10) // It was on the first page, so another item slides there.
			}
		}
	})
	p.poll(true)
	p.poll(true)
	p.work()
	p.mustEqualGitHub()
	if n := p.count(`SELECT count(*) FROM jobs j JOIN work_items w ON w.id = work_item_id WHERE number <> 10`); n != 0 {
		t.Fatalf("Pit took %d old items for new ones", n)
	}
}

// A refresh, polls and webhooks work on the same item at the same time.
func TestNoDeadlock(t *testing.T) {
	p := start(t)
	n := p.fake.Open("one", false)
	p.poll(true)
	repo, err := p.poller.Store.Repo(t.Context(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	p.deliver("first", "issues", payload("issue", n))
	j, err := p.runner.Store.Claim(t.Context(), store.Refresh)
	if err != nil || j == nil {
		t.Fatal(j, err)
	}
	var others sync.WaitGroup
	err = p.runner.Store.Finish(t.Context(), j, func(tx pgx.Tx) error { // The job row is locked now.
		others.Go(func() {
			if err := p.poller.Store.SaveDelivery(t.Context(), repo.ID, "second", "issues", n); err != nil {
				t.Error(err)
			}
		})
		time.Sleep(200 * time.Millisecond)
		_, err := store.SaveItem(t.Context(), tx, j.WorkItemID, domain.Item{Number: n, State: domain.Open, Title: "two"})
		return err
	})
	if err != nil {
		t.Error(err)
	}
	others.Wait()
}

func TestRunRepairsAndObeysWaits(t *testing.T) {
	p := start(t)
	deleted, broken := p.fake.Open("deleted", false), p.fake.Open("its job failed", false)
	p.poll(true)
	p.deliver("a", "issues", payload("issue", broken))
	p.exec(`UPDATE jobs SET state = 'failed'`)
	p.fake.Delete(deleted)
	p.poller.Every, p.poller.FullEvery = 5*time.Millisecond, 50*time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { p.poller.Run(ctx) })
	// Each full scan asks again for the deleted item, because no worker runs here.
	p.until(`SELECT (count(*) = 2 AND max(wanted_rev) >= 2)::int FROM jobs WHERE state = 'pending'`)
	stop()
	running.Wait()

	// A request that stop() cut off can still reach the server later. So count on a new server.
	p = start(t)
	p.poll(true)
	p.fake.Fault(func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusBadGateway) // Pit must wait 30 seconds after this.
		return true
	})
	before := len(p.fake.Requests())
	ctx, stop = context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	p.poller.Run(ctx)
	if n := len(p.fake.Requests()) - before; n != 1 {
		t.Fatalf("Pit sent %d requests during an outage, want 1", n)
	}
}

// A person who sets Pit up must see in the log when it reaches GitHub, also after an outage.
func TestRunSaysOnceThatGitHubAnswers(t *testing.T) {
	p := start(t)
	var logs bytes.Buffer
	p.poller.Log = slog.New(slog.NewTextHandler(&logs, nil))
	p.poller.Every, p.poller.FullEvery = time.Millisecond, time.Hour
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	polls := 0
	p.fake.Before(func(r *http.Request) {
		// Every poll asks for the heads once.
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			if polls++; polls == 7 {
				stop()
			}
		}
	})
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if polls != 3 || !strings.HasSuffix(r.URL.Path, "/pulls") {
			return false
		}
		w.WriteHeader(http.StatusNotFound) // An error without a wait.
		return true
	})
	p.poller.Run(ctx)
	if polls != 7 {
		t.Fatalf("Pit polled %d times, want 7", polls)
	}
	var got []string
	for line := range strings.Lines(logs.String()) {
		_, text, _ := strings.Cut(line, "level=")
		got = append(got, strings.Join(strings.Fields(text)[:3], " "))
	}
	want := []string{`INFO msg="connected to`, `ERROR msg="cannot poll`, `INFO msg="connected to`}
	if !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
}

// until waits for a query to give 1.
func (p *pit) until(sql string) {
	p.Helper()
	for range 500 {
		if p.count(sql) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.Fatalf("never true: %s", sql)
}

func TestFirstScanIsQuiet(t *testing.T) {
	p := start(t)
	for i := range 200 {
		n := p.fake.Open(fmt.Sprint("old ", i), i%4 == 0)
		if i%3 == 0 {
			p.fake.Edit(n, func(it *domain.Item) { it.State = domain.Closed })
		}
	}
	// The first try breaks after some pages. Nothing of it may count as finished.
	calls := 0
	p.fake.Fault(func(w http.ResponseWriter, _ *http.Request) bool {
		if calls++; calls > 10 {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})
	if err := p.poller.Poll(t.Context(), true); err == nil {
		t.Fatal("the broken scan gave no error")
	}
	p.fake.Fault(nil)
	p.poll(false) // The first finished scan is always a full one.

	if n := p.count(`SELECT count(*) FROM jobs`); n != 0 {
		t.Fatalf("the first scan started %d jobs, want 0", n)
	}
	p.mustEqualGitHub()

	p.fake.Edit(7, func(it *domain.Item) { it.Title = "changed" })
	p.poll(false)
	if ran := p.work(); ran != 1 {
		t.Fatalf("%d jobs ran after one change, want 1", ran)
	}
	p.mustEqualGitHub()
}

func TestWebhookBeforeFirstScanIsNotLost(t *testing.T) {
	p := start(t)
	n := p.fake.Open("new", false)
	p.deliver("a", "issues", payload("issue", n))
	p.poll(true)
	if ran := p.work(); ran != 1 {
		t.Fatalf("%d jobs ran, want 1", ran)
	}
	p.mustEqualGitHub()
}

func TestPollFindsWhatHasNoUpdateTime(t *testing.T) {
	p := start(t)
	pr, issue := p.fake.Open("pull request", true), p.fake.Open("issue", false)
	for range 9 { // so that the first two are older than the next poll looks
		p.fake.Open("later", false)
	}
	p.poll(true)

	p.fake.PushSilently(pr)
	p.poll(false)
	p.work()
	p.mustEqualGitHub()

	p.fake.Delete(issue)
	p.poll(true)
	p.work()
	saved := p.saved()[1]
	if saved.State != domain.Gone || saved.Title != "issue" {
		t.Fatalf("deleted issue = %+v, want it gone with its old title", saved)
	}
	p.poll(true)
	if ran := p.work(); ran != 0 {
		t.Fatalf("a deleted issue started %d more jobs", ran)
	}
}

func TestRefreshFillsInAnUnknownHead(t *testing.T) {
	p := start(t)
	pr := p.fake.Open("old", true)
	p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Merged })
	p.poll(true) // The list of closed pull requests has no head.
	p.deliver("a", "pull_request", payload("pull_request", pr))
	p.work()
	if got, want := p.saved()[0], p.fake.Items()[0]; got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLostAccessIsNotADeletion(t *testing.T) {
	p := start(t)
	n := p.fake.Open("issue", false)
	p.poll(true)
	p.deliver("a", "issues", payload("issue", n))
	p.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/installation") || strings.HasSuffix(r.URL.Path, "/access_tokens") {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		return true
	})
	if worked, err := p.runner.Once(t.Context()); !worked || err != nil {
		t.Fatal(worked, err)
	}
	if got := p.saved()[0]; got.State != domain.Open {
		t.Fatalf("state = %s, want open", got.State)
	}
	if n := p.count(`SELECT attempts FROM jobs`); n != 1 {
		t.Fatalf("attempts = %d, want 1", n)
	}
}

func TestWebhookRejects(t *testing.T) {
	p := start(t)
	good := payload("issue", 1)
	for name, tc := range map[string]struct {
		change func(r *http.Request)
		body   string
		want   int
	}{
		"no signature":     {func(r *http.Request) { r.Header.Del("X-Hub-Signature-256") }, good, 401},
		"wrong signature":  {func(r *http.Request) { r.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("ab", 32)) }, good, 401},
		"no delivery ID":   {func(r *http.Request) { r.Header.Del("X-GitHub-Delivery") }, good, 400},
		"not JSON":         {func(*http.Request) {}, "x", 400},
		"other method":     {func(r *http.Request) { r.Method = http.MethodGet }, good, 405},
		"other repository": {func(*http.Request) {}, `{"repository":{"full_name":"a/b"},"issue":{"number":1}}`, 202},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook", strings.NewReader(tc.body))
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(tc.body))
			r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			r.Header.Set("X-GitHub-Delivery", "id")
			r.Header.Set("X-GitHub-Event", "issues")
			tc.change(r)
			w := httptest.NewRecorder()
			p.hook.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
	if n := p.count(`SELECT count(*) FROM deliveries`); n != 0 {
		t.Fatalf("%d deliveries were saved, want 0", n)
	}
	if signed([]byte(good), "sha256=", "") {
		t.Fatal("an empty secret accepts everything")
	}
}

func TestStopReturnsTheJob(t *testing.T) {
	p := start(t)
	n := p.fake.Open("issue", false)
	p.poll(true)
	p.deliver("a", "issues", payload("issue", n))
	ctx, stop := context.WithCancel(t.Context())
	p.fake.Before(func(*http.Request) { stop(); time.Sleep(50 * time.Millisecond) })
	p.runner.Run(ctx)
	if n := p.count(`SELECT count(*) FROM jobs WHERE state = 'pending' AND attempts = 0`); n != 1 {
		t.Fatal("the job did not go back to the queue")
	}
}

func TestBaseBranchIsSaved(t *testing.T) {
	p := start(t)
	pr := p.fake.Open("a change", true)
	p.poll(true)
	if got := p.saved()[0].BaseBranch; got != githubtest.DefaultBranch {
		t.Fatalf("base branch = %q", got)
	}
	p.fake.Edit(pr, func(it *domain.Item) { it.BaseBranch = "other" })
	p.poll(false)
	p.work()
	if got := p.saved()[0].BaseBranch; got != "other" {
		t.Fatalf("base branch = %q after it changed", got)
	}
	p.fake.Edit(pr, func(it *domain.Item) { it.State = domain.Merged })
	p.poll(false)
	p.work()
	if got := p.saved()[0]; got.BaseBranch != "other" || got.State != domain.Merged {
		t.Fatalf("after the merge: %+v", got)
	}
}

func TestTargetBranch(t *testing.T) {
	for set, want := range map[string]string{"": githubtest.DefaultBranch, "qa": "qa"} {
		p := start(t)
		p.poller.Target = set
		p.poll(true)
		p.poll(false) // This one does not read the default branch and must keep the old value.
		var got string
		if err := p.sql.QueryRow(t.Context(), `SELECT target_branch FROM repos`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("target branch = %q with the setting %q, want %q", got, set, want)
		}
	}
}

// After an update from an older version, Pit does not know the base branch of any pull request.
func TestPollFillsInAnUnknownBaseBranch(t *testing.T) {
	p := start(t)
	p.fake.Open("a change", true)
	p.poll(true)
	p.exec(`UPDATE snapshots SET base_branch = ''`)
	p.fake.Advance(time.Hour) // The next poll does not list the pull request as changed.
	p.fake.Open("another", false)
	p.poll(false)
	p.fake.Advance(time.Hour)
	p.fake.Open("one more", false)
	p.poll(false)
	p.work()
	if got := p.saved()[0].BaseBranch; got != githubtest.DefaultBranch {
		t.Fatalf("base branch = %q", got)
	}
}

func TestOnlyANewTextOfAnIssueNeedsADraft(t *testing.T) {
	p := start(t)
	p.fake.Open("old", false)
	p.poll(true)
	n, change := p.fake.Open("new", false), p.fake.Open("a change", true)
	drafts := func(want int) {
		t.Helper()
		p.poll(false)
		p.work()
		if got := p.count(`SELECT coalesce(sum(wanted_rev), 0)::int FROM jobs WHERE kind = 'draft'`); got != want {
			t.Fatalf("%d requests for a draft, want %d", got, want)
		}
	}
	drafts(1) // not for the pull request and not for the old issue
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "- [ ] a box" })
	p.fake.Edit(change, func(it *domain.Item) { it.Body = "a text" })
	drafts(2)
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "- [x] a box" })
	drafts(2)
	p.fake.Edit(n, func(it *domain.Item) { it.State = domain.Closed })
	drafts(2)
	p.fake.Edit(1, func(it *domain.Item) { it.Title = "old, but edited" })
	drafts(3)
	p.fake.Edit(n, func(it *domain.Item) { it.State = domain.Open })
	drafts(4) // A setting can have changed while it was closed.
}

// The draft of the old text can wait for the budget of the next day. The new text must not wait with it.
func TestNewTextDoesNotWait(t *testing.T) {
	p := start(t)
	p.poll(true)
	n := p.fake.Open("new", false)
	p.poll(false)
	p.work()
	p.exec(`UPDATE jobs SET state = 'pending', run_after = now() + interval '1 day' WHERE kind = 'draft'`)
	p.fake.Edit(n, func(it *domain.Item) { it.Title = "other" })
	p.poll(false)
	if worked, err := p.runner.Once(t.Context()); !worked || err != nil {
		t.Fatal(worked, err)
	}
	if p.count(`SELECT count(*) FROM jobs WHERE kind = 'draft' AND run_after <= now()`) != 1 {
		t.Fatal("the new text waits")
	}
}

// GitHub can change how it shows a text. A new name of the author is not a change of the item either.
func TestWhatIsNoEdit(t *testing.T) {
	p := start(t)
	n := p.fake.Open("one", false)
	p.fake.Edit(n, func(it *domain.Item) { it.Body = "text" })
	p.poll(true)
	p.fake.Edit(n, func(it *domain.Item) { it.Author = "renamed" })
	p.poll(true)
	p.work()
	if p.count(`SELECT count(*) FROM jobs WHERE kind <> 'refresh'`) != 0 {
		t.Fatal("a new name of the author starts work")
	}
	p.fake.Edit(n, func(it *domain.Item) { it.Title = "two" })
	p.poll(true)
	p.work()
	p.exec(`UPDATE snapshots SET html = '<p>older look</p>'`)
	p.exec(`UPDATE jobs SET state = 'pending', wanted_rev = wanted_rev + 1 WHERE kind = 'refresh'`)
	before := p.count(`SELECT count(*) FROM snapshots`)
	p.work()
	if p.count(`SELECT count(*) FROM snapshots`) != before {
		t.Fatal("the same text is stored again")
	}
}
