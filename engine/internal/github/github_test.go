package github_test

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

func client(t *testing.T) (*github.Client, *githubtest.Server) {
	fake := githubtest.New(t)
	c, err := github.New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	return c, fake
}

func TestChangeBetweenPagesHidesNothing(t *testing.T) {
	c, fake := client(t)
	for range 10 {
		fake.Open("item", false)
	}
	lists := 0
	fake.Before(func(r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/issues") {
			if lists++; lists == 2 {
				fake.Edit(1, func(it *domain.Item) { it.Title = "moved to the front" })
			}
		}
	})
	items, at, err := c.Changed(t.Context(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	found := map[int]bool{}
	for _, it := range items {
		found[it.Number] = true
	}
	// Item 1 moved, so this call may miss it. The next one must find it. All others must be here.
	for n := 2; n <= 10; n++ {
		if !found[n] {
			t.Errorf("item %d is missing", n)
		}
	}
	next, _, err := c.Changed(t.Context(), at)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range next {
		if it.Number == 1 && it.Title == "moved to the front" {
			return
		}
	}
	t.Fatalf("the next call did not find the changed item: %+v", next)
}

func TestItem(t *testing.T) {
	c, fake := client(t)
	fake.Open("issue", false)
	pr := fake.Open("pull request", true)
	fake.Edit(pr, func(it *domain.Item) { it.State = domain.Merged; it.Body = "text\x00" })
	got, err := c.Item(t.Context(), pr)
	if err != nil {
		t.Fatal(err)
	}
	want := fake.Items()[1]
	want.Body, want.HTML = "text", "<p>text</p>\n" // Postgres cannot store the zero character.
	if got.MergedAt.IsZero() {
		t.Fatal("the time of the merge is missing")
	}
	got.MergedAt = want.MergedAt
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestWithdrawnTokenIsReplaced(t *testing.T) {
	c, fake := client(t)
	if err := c.CheckRepo(t.Context()); err != nil {
		t.Fatal(err)
	}
	fake.RevokeTokens()
	if err := c.CheckRepo(t.Context()); err == nil {
		t.Fatal("the old token still works")
	}
	if err := c.CheckRepo(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		code   int
		header map[string]string
		body   string
		want   time.Duration // 0: not a wait
	}{
		"asks for a wait":     {403, map[string]string{"Retry-After": "7"}, "", 7 * time.Second},
		"limit used up":       {403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset(90)}, "", 90 * time.Second},
		"limit without time":  {429, nil, "", time.Minute},
		"second limit":        {403, nil, `{"message":"You have exceeded a secondary rate limit"}`, time.Minute},
		"outage":              {502, nil, "", 30 * time.Second},
		"missing permission":  {403, nil, `{"message":"Resource not accessible by integration"}`, 0},
		"not a valid request": {422, nil, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, fake := client(t)
			fake.Fault(func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("Date", now.Format(http.TimeFormat)) // far from the clock of this computer
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.code)
				w.Write([]byte(tc.body))
				return true
			})
			err := c.CheckRepo(t.Context())
			var wait *github.Wait
			if errors.As(err, &wait) != (tc.want > 0) || err == nil || wait != nil && wait.For != tc.want {
				t.Fatalf("error = %v, want a wait of %v", err, tc.want)
			}
		})
	}
}

func TestRateLimitStopsAllRequests(t *testing.T) {
	c, fake := client(t)
	fake.Fault(func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	var wait *github.Wait
	for range 5 {
		if err := c.CheckRepo(t.Context()); !errors.As(err, &wait) || wait.For < 59*time.Minute {
			t.Fatalf("error = %v, want a wait of one hour", err)
		}
	}
	if n := len(fake.Requests()); n != 1 {
		t.Fatalf("Pit sent %d requests during the limit, want 1", n)
	}
}

func TestNextPageOnAnotherServer(t *testing.T) {
	c, fake := client(t)
	fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/pulls") {
			return false
		}
		w.Header().Set("Link", `<http://127.0.0.1:1/x>; rel="next"`)
		w.Write([]byte("[]"))
		return true
	})
	if _, err := c.Heads(t.Context()); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Fatalf("error = %v, want one about another server", err)
	}
}

var now = time.Date(2031, 5, 1, 12, 0, 0, 0, time.UTC)

func reset(seconds int) string {
	return strconv.FormatInt(now.Add(time.Duration(seconds)*time.Second).Unix(), 10)
}

func TestRedirectIsNotFollowed(t *testing.T) {
	c, fake := client(t)
	n := fake.Open("moved", false)
	fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/issues/1") {
			return false
		}
		w.Header().Set("Location", "/repos/other/repo/issues/9")
		w.WriteHeader(http.StatusMovedPermanently)
		return true
	})
	it, err := c.Item(t.Context(), n)
	if err != nil || it.State != domain.Gone {
		t.Fatalf("Item() = %+v, %v, want it gone", it, err)
	}
	for _, r := range fake.Requests() {
		if strings.Contains(r, "other") {
			t.Fatalf("Pit read another repository: %s", r)
		}
	}
}

func TestBadSettings(t *testing.T) {
	if _, err := github.New("x", "1", githubtest.Key(), "no-owner"); err == nil {
		t.Error("accepted a repository without owner")
	}
	if _, err := github.New("x", "1", []byte("hello"), "a/b"); err == nil || strings.Contains(err.Error(), "hello") {
		t.Errorf("error = %v, want one that does not show the file", err)
	}
}

func TestWritesHaveAGapAndALimit(t *testing.T) {
	c, fake := client(t)
	n := fake.Open("issue", false)
	c.WriteGap = 100 * time.Millisecond
	start := time.Now()
	for range 3 {
		if err := c.CreateComment(t.Context(), n, "text"); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 2*c.WriteGap {
		t.Fatalf("three writes took %v", took)
	}
	c.WriteGap = 0
	var err error
	written := 3
	for ; written < 1000 && err == nil; written++ {
		err = c.CreateComment(t.Context(), n, "text")
	}
	var wait *github.Wait
	if !errors.As(err, &wait) || wait.For < 50*time.Minute || len(fake.Comments(n)) != 400 {
		t.Fatalf("after %d comments: %v, want a long wait after 400", len(fake.Comments(n)), err)
	}
}

func TestReadme(t *testing.T) {
	c, fake := client(t)
	if _, err := c.Readme(t.Context()); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("without a README: %v", err)
	}
	text := "# Shop\n\nNo \x00 <!-- hidden --> \xff JSON"
	fake.Readme.Store(&text)
	html, err := c.Readme(t.Context())
	if err != nil || !strings.Contains(html, "<h1>Shop</h1>") || strings.ContainsAny(html, "\x00\xff") {
		t.Fatalf("got %q, %v", html, err)
	}
	fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/readme") {
			w.WriteHeader(403)
			w.Write([]byte(`{"message": "Resource not accessible by integration"}`))
			return true
		}
		return false
	})
	if _, err := c.Readme(t.Context()); !errors.Is(err, github.ErrForbidden) {
		t.Fatalf("without the permission: %v", err)
	}
}

func TestFilesOfAnotherCommit(t *testing.T) {
	c, fake := client(t)
	n := fake.Open("Title", true)
	fake.Change(n, githubtest.File{Name: "new", Previous: "old"}, githubtest.File{Name: "a"}, githubtest.File{Name: "b"}, githubtest.File{Name: "c"})
	it, err := c.Item(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.Files(t.Context(), n, it.Head)
	if err != nil || strings.Join(f.Names, " ") != "new old a b c" || !f.Complete || f.Fork {
		t.Fatalf("Files() = %+v, %v", f, err)
	}
	// A new commit arrives after the first page.
	fake.Before(func(r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fake.Push(n)
		}
	})
	var wait *github.Wait
	if f, err = c.Files(t.Context(), n, it.Head); !errors.As(err, &wait) {
		t.Fatalf("Files() = %+v, %v, want a wait", f, err)
	}
}
