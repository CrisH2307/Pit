package intake

import (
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
		SELECT DISTINCT ON (w.number) w.number, is_pr, state, title, body, head_sha
		FROM work_items w JOIN snapshots s ON s.work_item_id = w.id ORDER BY w.number, seq DESC`)
	if err != nil {
		p.Fatal(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Item])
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
	if !slices.EqualFunc(saved, want, domain.Item.Same) {
		p.Fatalf("the database is not equal to GitHub\n got %+v\nwant %+v", saved, want)
	}
	for i, it := range saved {
		if it.State == domain.Open && it.HeadSHA != want[i].HeadSHA {
			p.Fatalf("item %d has head %q, want %q", it.Number, it.HeadSHA, want[i].HeadSHA)
		}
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
