package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

const word = "visibletext" // stands for the AI key

type server struct {
	*testing.T
	*Client
	sql   *pgxpool.Pool
	logs  *bytes.Buffer
	calls atomic.Int32

	private    bool
	privateErr error

	mu     sync.Mutex
	answer func(w http.ResponseWriter, r *http.Request)
}

// on sets what the server answers from now on.
func (s *server) on(answer func(http.ResponseWriter, *http.Request)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func reply(model, output, finish string, in, out int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"model":   model,
			"choices": []any{map[string]any{"message": map[string]any{"content": output}, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": in, "completion_tokens": out},
		})
	}
}

// start has one model with the price of 1 dollar per million tokens, so a token costs one millionth of a dollar.
// An answer is at most 1000 tokens long.
func start(t *testing.T, budget float64) *server {
	s := &server{T: t, logs: &bytes.Buffer{}, answer: reply("m-2026", `{"ok":true}`, "stop", 100, 50)}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices a lost client only after it has read the body.
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.calls.Add(1)
		s.mu.Lock()
		answer := s.answer
		s.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(web.Close)
	url := testdb.URL(t)
	log := slog.New(slog.NewTextHandler(s.logs, nil))
	db, err := store.Open(t.Context(), url, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if s.sql, err = pgxpool.New(t.Context(), url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.sql.Close)
	s.exec(`INSERT INTO repos (full_name) VALUES ('a/b')`)
	s.exec(`INSERT INTO work_items (repo_id, number) SELECT 1, generate_series(1, 20)`)
	one := 1.0
	s.Client = New(policy.AI{Address: web.URL + "/v1/", MonthlyBudget: &budget, Models: []policy.Model{{
		Name: "m", Answers: []string{"m-2026"}, InputPrice: &one, OutputPrice: &one, MaxOutputTokens: 1000,
	}}}, word, func(context.Context) (bool, error) { return s.private, s.privateErr }, db, log)
	return s
}

func (s *server) exec(sql string) {
	s.Helper()
	if _, err := s.sql.Exec(s.Context(), sql); err != nil {
		s.Fatal(err)
	}
}

// used returns what the budget of this month has lost.
func (s *server) used() (n int64) {
	s.Helper()
	if err := s.sql.QueryRow(s.Context(), `SELECT coalesce(sum(coalesce(cost, reserved)), 0)::bigint FROM analyses`).Scan(&n); err != nil {
		s.Fatal(err)
	}
	return n
}

func question(item int64, input string) Question {
	return Question{WorkItemID: item, ByApprover: true, PromptVersion: "test-1", Prompt: "Answer in JSON.", Input: input,
		Check: func(output string) error {
			if !json.Valid([]byte(output)) {
				return errors.New("not JSON")
			}
			return nil
		}}
}

func (s *server) ask(q Question) Answer {
	s.Helper()
	a, err := s.Ask(s.Context(), q)
	if err != nil {
		s.Fatal(err)
	}
	if (a.Output == "") == (a.Reason == "") {
		s.Fatalf("answer = %+v, want an output or a reason", a)
	}
	return a
}

func TestAnswerIsStoredAndPaidOnce(t *testing.T) {
	s := start(t, 5)
	s.on(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model     string
			Messages  []message
			MaxTokens int `json:"max_tokens"`
			Tools     any
		}
		json.NewDecoder(r.Body).Decode(&in)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+word ||
			in.Model != "m" || in.MaxTokens != 1000 || in.Tools != nil || len(in.Messages) != 2 ||
			in.Messages[1] != (message{"user", "hello"}) {
			t.Errorf("wrong request %s %+v", r.URL.Path, in)
		}
		reply("m-2026", `{"ok":true}`, "stop", 100, 50)(w, r)
	})
	for item := range int64(3) {
		if a := s.ask(question(item+1, "hello")); a.Output != `{"ok":true}` {
			t.Fatalf("answer = %+v", a)
		}
	}
	if s.calls.Load() != 1 || s.used() != 150 {
		t.Fatalf("%d calls for %d millionths, want 1 for 150", s.calls.Load(), s.used())
	}
	// Another prompt is another question.
	q := question(1, "hello")
	q.PromptVersion = "test-2"
	s.on(reply("m-2026", `{"ok":2}`, "stop", 1, 1))
	if a := s.ask(q); a.Output != `{"ok":2}` {
		t.Fatalf("answer = %+v", a)
	}
}

func TestAC25_OtherModelsAreNotRun(t *testing.T) {
	routed := func(name string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Routed-Via", name)
			reply("m-2026", `{"ok":true}`, "stop", 1, 1)(w, r)
		}
	}
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"another":           reply("cheap", `{"ok":true}`, "stop", 1, 1),
		"none":              reply("", `{"ok":true}`, "stop", 1, 1),
		"longer name":       reply("m-2026-mini", `{"ok":true}`, "stop", 1, 1),
		"routed to another": routed("cheap"),
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t, 5)
			s.on(answer)
			a := s.ask(question(1, "hello"))
			if !strings.Contains(a.Reason, "not allowed") {
				t.Fatalf("answer = %+v", a)
			}
			var state string
			var full bool
			if err := s.sql.QueryRow(t.Context(), `SELECT state, cost IS NULL FROM analyses`).Scan(&state, &full); err != nil {
				t.Fatal(err)
			}
			if state != "not_run" || !full { // The price of the other model is not known.
				t.Fatalf("state = %s, full cost = %v", state, full)
			}
		})
	}
	s := start(t, 5)
	s.on(routed("m-2026"))
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("answer = %+v", a)
	}
}

func TestAC11_NoAnswerHasAReason(t *testing.T) {
	status := func(code int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "secret details", code) }
	}
	for name, tc := range map[string]struct {
		answer  func(http.ResponseWriter, *http.Request)
		want    string
		again   time.Duration
		refused bool // The call must not count.
	}{
		"slow":           {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "did not answer", outageWait, false},
		"cut connection": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "did not answer", outageWait, false},
		"broken JSON":    {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"model":`) }, "cannot read", busyWait, false},
		"no choices":     {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"model":"m-2026"}`) }, "cannot read", busyWait, false},
		"cut answer":     {reply("m-2026", `{"ok":true}`, "length", 1, 1), "not complete", busyWait, false},
		"empty answer":   {reply("m-2026", "", "stop", 1, 1), "empty", busyWait, false},
		"wrong form":     {reply("m-2026", "Sure!", "stop", 1, 1), "right form", busyWait, false},
		"text too long":  {status(413), "status 413", outageWait, false},
		"bad request":    {status(400), "status 400", outageWait, false},
		"server is off":  {status(503), "busy", busyWait, true},
		"overloaded":     {status(529), "busy", busyWait, true},
		"server error":   {status(500), "status 500", outageWait, false},
		"wrong key":      {status(401), "status 401", settingsWait, true},
		"redirect":       {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/other", 307) }, "status 307", settingsWait, true},
		"busy":           {status(429), "busy", busyWait, true},
		"busy for longer": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "300")
			w.WriteHeader(429)
		}, "busy", 5 * time.Minute, true},
		"busy for a day": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "86400")
			w.WriteHeader(503)
		}, "busy", time.Hour, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t, 5)
			s.Time = 200 * time.Millisecond
			s.on(tc.answer)
			for range 4 {
				a := s.ask(question(1, "hello"))
				if !strings.Contains(a.Reason, tc.want) || strings.Contains(a.Reason, "secret") {
					t.Fatalf("answer = %+v, want a reason with %q", a, tc.want)
				}
				if s.calls.Load() == 1 && a.Again != tc.again {
					t.Fatalf("again = %v, want %v", a.Again, tc.again)
				}
			}
			if a := s.ask(question(1, "hello")); (a.Again == 0) == tc.refused {
				t.Fatalf("after many tries: %+v", a)
			}
			if calls := s.calls.Load(); tc.refused != (calls == 5) || !tc.refused && calls != 2 {
				t.Fatalf("%d calls", calls)
			}
			if tc.refused && s.used() != 0 {
				t.Fatalf("refused calls cost %d", s.used())
			}
			s.on(reply("m-2026", `{"ok":true}`, "stop", 1, 1))
			if a := s.ask(question(1, "hello")); (a.Output != "") != tc.refused {
				t.Fatalf("after the repair: %+v", a)
			}
			if strings.Contains(s.logs.String(), word) {
				t.Fatal("the key is in the log")
			}
		})
	}
}

func TestServerIsOff(t *testing.T) {
	s := start(t, 5)
	s.rules.Address = "http://127.0.0.1:1/v1"
	for range 3 {
		if a := s.ask(question(1, "hello")); !strings.Contains(a.Reason, "cannot reach") || a.Again != outageWait {
			t.Fatalf("answer = %+v", a)
		}
	}
	if s.used() != 0 {
		t.Fatal("a call that never started has a cost")
	}
}

func TestUnknownCostIsTheHighest(t *testing.T) {
	s := start(t, 5)
	s.on(reply("m-2026", `{"ok":true}`, "stop", 0, 0))
	s.ask(question(1, "hello"))
	if s.used() <= 1000 {
		t.Fatalf("used = %d, want the full reserved cost", s.used())
	}
}

func TestCosts(t *testing.T) {
	low, high := 0.15, 1e300
	m := policy.Model{InputPrice: &low, OutputPrice: &low}
	if got := cost(m, 1, 1); got != 1 { // 0.3 millionths
		t.Errorf("a small cost is %d, want it rounded up", got)
	}
	m.OutputPrice = &high
	if got := cost(m, 1, math.MaxInt); got != 1e12 {
		t.Errorf("a huge cost is %d", got)
	}
	s := start(t, 5)
	s.on(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"model":"m-2026","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":950}}`)
	})
	s.ask(question(1, "hello"))
	if s.used() != 950 {
		t.Errorf("used = %d, want also the hidden tokens", s.used())
	}
}

// The owner corrects the names in the policy file after both calls were used up.
func TestNewSettingsAreANewQuestion(t *testing.T) {
	s := start(t, 5)
	s.on(reply("m-2027", `{"ok":true}`, "stop", 1, 1))
	for range 3 {
		s.ask(question(1, "hello"))
	}
	s.rules.Models[0].Answers = []string{"m-2027"}
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("after the correction: %+v", a)
	}
	// And an answer of a name that was removed does not count any more.
	s.rules.Models[0].Answers = []string{"m-2028"}
	if a := s.ask(question(1, "hello")); a.Output != "" {
		t.Fatalf("after the name was removed: %+v", a)
	}
}

func TestSameTextIsStillRunning(t *testing.T) {
	s := start(t, 5)
	s.on(reply("m-2026", "Sure!", "stop", 1, 1))
	s.ask(question(1, "hello"))
	s.ask(question(2, "hello"))
	s.exec(`UPDATE analyses SET state = 'running', reason = ''`)
	if a := s.ask(question(3, "hello")); !strings.Contains(a.Reason, "still running") || a.Again == 0 {
		t.Fatalf("answer = %+v", a)
	}
}

func TestPrivateRepositoryNeedsPermission(t *testing.T) {
	s := start(t, 5)
	s.private = true
	if a := s.ask(question(1, "hello")); a.Output != "" || !strings.Contains(a.Reason, "private") || s.calls.Load() != 0 {
		t.Fatalf("answer = %+v, %d calls", a, s.calls.Load())
	}
	s.privateErr = errors.New("GitHub is away")
	if _, err := s.Ask(t.Context(), question(1, "hello")); err == nil || s.calls.Load() != 0 {
		t.Fatalf("error = %v, %d calls", err, s.calls.Load())
	}
	s.rules.PrivateRepositories = true
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("answer = %+v", a)
	}
}

func TestKeyWithALineBreak(t *testing.T) {
	s := start(t, 5)
	s.Client = New(s.rules, word+"\n", s.Client.private, s.Store, s.Log)
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("answer = %+v", a)
	}
}

// Ten calls at the same time, with money left for one.
func TestTwoCallsCannotUseTheSameMoney(t *testing.T) {
	s := start(t, 0.02) // The limit for a day is 2000 millionths. One call reserves between 1000 and 2000.
	s.on(reply("m-2026", `{"ok":true}`, "stop", 0, 0))
	// Hold the lock until several calls wait for it. Without the lock, they would all see the same money.
	hold, err := s.sql.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(t.Context())
	if _, err := hold.Exec(t.Context(), `SELECT pg_advisory_xact_lock(7481002)`); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	var good atomic.Int32
	for i := range int64(10) {
		group.Go(func() {
			a, err := s.Ask(t.Context(), question(i+1, fmt.Sprint("text ", i)))
			if err != nil {
				t.Error(err)
			} else if a.Output != "" {
				good.Add(1)
			} else if !strings.Contains(a.Reason, "today is used up") || a.Again <= 0 || a.Again > 24*time.Hour {
				t.Errorf("answer = %+v", a)
			}
		})
	}
	for waiting, tries := 0, 0; waiting < 3; tries++ {
		if err := s.sql.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND objid = 7481002 AND NOT granted`).Scan(&waiting); err != nil || tries > 500 {
			t.Fatalf("%d calls wait for the lock, %v", waiting, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	group.Wait()
	if good.Load() != 1 || s.calls.Load() != 1 {
		t.Fatalf("%d answers and %d calls, want 1", good.Load(), s.calls.Load())
	}
}

func TestLimits(t *testing.T) {
	// Each stored call costs 2000 millionths. A new one reserves less than that, so the limits are easy to count.
	fill := func(s *server, n int, item int64, approver bool, when string) {
		s.exec(fmt.Sprintf(`INSERT INTO analyses (work_item_id, settings, model, prompt_version, input_hash, by_approver, state, output, reserved, cost, created_at)
			SELECT %d, 's', 'm', 'test-1', '%s' || g, %v, 'done', 'x', 2000, 2000, %s FROM generate_series(1, %d) g`, item, when[:3]+fmt.Sprint(item), approver, when, n))
	}
	const today, earlier = `now()`, `date_trunc('day', now(), 'UTC') - interval '1 second'`
	for name, tc := range map[string]struct {
		budget   float64
		prepare  func(s *server)
		approver bool
		want     string
	}{
		"empty":                       {0.1, func(*server) {}, true, ""},
		"day is full":                 {0.1, func(s *server) { fill(s, 5, 2, true, today) }, true, "today is used up"},
		"yesterday does not count":    {0.1, func(s *server) { fill(s, 5, 2, true, earlier) }, true, ""},
		"others are at their half":    {0.1, func(s *server) { fill(s, 2, 2, false, today) }, false, "not approvers"},
		"the approver can still ask":  {0.1, func(s *server) { fill(s, 2, 2, false, today) }, true, ""},
		"approvers do not fill it":    {0.1, func(s *server) { fill(s, 2, 2, true, today) }, false, ""},
		"many texts of one issue":     {5, func(s *server) { fill(s, 5, 1, true, today) }, true, "too often"},
		"many texts of another issue": {5, func(s *server) { fill(s, 5, 2, true, today) }, true, ""},
		"unknown costs of others count": {0.1, func(s *server) {
			fill(s, 2, 2, false, today)
			s.exec(`UPDATE analyses SET cost = NULL`)
		}, false, "not approvers"},
		"refused texts do not count": {5, func(s *server) {
			fill(s, 5, 1, true, today)
			s.exec(`UPDATE analyses SET state = 'refused', output = '', reason = 'x', cost = 0`)
		}, true, ""},
		"no budget":               {0, func(*server) {}, true, "can cost more"},
		"more than half of a day": {0.02, func(*server) {}, false, "can cost more"},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t, tc.budget)
			tc.prepare(s)
			q := question(1, "hello")
			q.ByApprover = tc.approver
			a := s.ask(q)
			if tc.want == "" && a.Output == "" || !strings.Contains(a.Reason, tc.want) {
				t.Fatalf("answer = %+v, want %q", a, tc.want)
			}
			if tc.want != "" && s.calls.Load() != 0 {
				t.Fatal("Pit asked the AI without money")
			}
		})
	}
}

// The second call for the fifth text of a day is not a sixth text.
func TestSecondCallIsNotANewText(t *testing.T) {
	s := start(t, 5)
	s.exec(`INSERT INTO analyses (work_item_id, settings, model, prompt_version, input_hash, by_approver, state, output, reserved)
		SELECT 1, 's', 'm', 'test-1', 'text ' || g, true, 'done', 'x', 0 FROM generate_series(1, 4) g`)
	s.on(reply("m-2026", "Sure!", "stop", 1, 1))
	s.ask(question(1, "hello"))
	s.on(reply("m-2026", `{"ok":true}`, "stop", 1, 1))
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("answer = %+v", a)
	}
}

func TestLimitsForComparisons(t *testing.T) {
	fill := func(s *server, n int, state, when string) {
		s.exec(fmt.Sprintf(`INSERT INTO analyses (work_item_id, settings, model, prompt_version, input_hash, by_approver, state, output, reason, reserved, compare, created_at)
			SELECT 1, 's', 'm', 'x', 'text ' || g, false, '%s', CASE '%[1]s' WHEN 'done' THEN 'x' ELSE '' END, CASE '%[1]s' WHEN 'done' THEN '' ELSE 'x' END, 0, true, %s
			FROM generate_series(1, %d) g`, state, when, n))
	}
	for name, tc := range map[string]struct {
		calls             int
		state, when       string
		approver, compare bool
		refused           bool
	}{
		"third of a stranger":       {2, "done", "now()", false, true, false},
		"fourth of a stranger":      {3, "done", "now()", false, true, true},
		"failed ones count":         {3, "not_run", "now()", false, true, true},
		"refused ones do not":       {3, "refused", "now()", false, true, false},
		"those of yesterday do not": {3, "done", "now() - interval '1 day'", false, true, false},
		"an approver can go on":     {19, "done", "now()", true, true, false},
		"also only to a limit":      {20, "done", "now()", true, true, true},
		"drafts are still possible": {20, "done", "now()", true, false, false},
		"drafts of a stranger, too": {20, "done", "now()", false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t, 5)
			fill(s, tc.calls, tc.state, tc.when)
			q := question(1, "hello")
			q.ByApprover, q.Compare = tc.approver, tc.compare
			a := s.ask(q)
			if refused := a.Reason == "this issue was compared too often today" && a.Again > 0; refused != tc.refused || !refused && a.Output == "" {
				t.Fatalf("answer = %+v", a)
			}
		})
	}
}

// Many comparisons do not use up the texts of a day, and a comparison gets two new calls on the next day.
func TestComparisonIsTriedAgainTheNextDay(t *testing.T) {
	s := start(t, 5)
	s.on(reply("m-2026", "Sure!", "stop", 1, 1))
	q := question(1, "hello")
	q.Compare = true
	s.ask(q)
	s.ask(q)
	if a := s.ask(q); s.calls.Load() != 2 || a.Again <= 0 || a.Again > 24*time.Hour {
		t.Fatalf("%d calls, answer = %+v", s.calls.Load(), a)
	}
	s.exec(`UPDATE analyses SET created_at = created_at - interval '1 day'`)
	s.on(reply("m-2026", `{"ok":true}`, "stop", 1, 1))
	if a := s.ask(q); a.Output == "" {
		t.Fatalf("answer = %+v", a)
	}
}

func TestMonthlyBudget(t *testing.T) {
	s := start(t, 0.1)
	s.exec(`INSERT INTO analyses (work_item_id, settings, model, prompt_version, input_hash, by_approver, state, output, reserved, created_at)
		VALUES (2, 's', 'm', 'x', 'x', true, 'done', 'x', 99999, date_trunc('month', now(), 'UTC'))`)
	if a := s.ask(question(1, "hello")); !strings.Contains(a.Reason, "used up") || a.Again == 0 {
		t.Fatalf("answer = %+v", a)
	}
	s.exec(`UPDATE analyses SET created_at = created_at - interval '1 second'`)
	if a := s.ask(question(1, "hello")); a.Output == "" {
		t.Fatalf("in the next month: %+v", a)
	}
}

func TestCrashDuringACall(t *testing.T) {
	s := start(t, 5)
	ctx, cancel := context.WithCancel(t.Context())
	s.on(func(_ http.ResponseWriter, r *http.Request) { cancel(); <-r.Context().Done() })
	if _, err := s.Ask(ctx, question(1, "hello")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Ask() = %v, want that Pit is stopping", err)
	}
	if s.used() < 1000 {
		t.Fatal("the stopped call has no cost")
	}
	var state string
	if err := s.sql.QueryRow(t.Context(), `SELECT state FROM analyses`).Scan(&state); err != nil || state != "not_run" {
		t.Fatalf("the result is not saved during a stop: %q, %v", state, err)
	}
	// A real crash saves nothing. The row stays as it was.
	s.exec(`UPDATE analyses SET state = 'running', reason = ''`)
	s.on(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	s.ask(question(1, "hello"))
	s.exec(`UPDATE analyses SET state = 'running', reason = '', created_at = now() - interval '3 minutes'`)
	if a := s.ask(question(1, "hello")); !strings.Contains(a.Reason, "stopped") || s.calls.Load() != 2 {
		t.Fatalf("answer = %+v after %d calls", a, s.calls.Load())
	}
}
