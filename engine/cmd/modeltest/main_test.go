package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPreparedCases(t *testing.T) {
	c, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	clashes, seen := 0, map[string]bool{}
	for _, it := range c.Issues {
		if name := it.Title + it.Clause; name == "" || seen[name] || slices.Contains(it.Maybe, it.Clash) {
			t.Errorf("wrong issue %+v", it)
		}
		seen[it.Title+it.Clause] = true
		if it.Clash > 0 {
			clashes++
		}
	}
	if len(c.Baseline) != 50 || len(c.Issues) != 70 || clashes != 30 {
		t.Fatalf("%d clauses, %d issues, %d clashes", len(c.Baseline), len(c.Issues), clashes)
	}
}

// provider is an AI server. For a draft it returns the title as the only clause. For a comparison it calls clash with
// the title and returns a clash with each baseline clause of the result. 0 is a clash that Pit cannot use.
func provider(t *testing.T, clash func(title string) []int, status func(call int) int) (policy string, calls *int) {
	calls = new(int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if code := status(*calls); code != 0 {
			w.WriteHeader(code)
			return
		}
		var q struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		input := q.Messages[1].Content
		var in struct{ New, Old []struct{ ID, Text string } }
		var out any
		if json.Unmarshal([]byte(input), &in) != nil { // A draft gets plain text.
			title, _, _ := strings.Cut(strings.TrimSpace(input), "\n")
			out = map[string]any{"clauses": []string{title}, "questions": []string{}, "present": []string{}}
		} else {
			list := []map[string]string{}
			for _, n := range clash(in.New[0].Text) {
				if n == 0 { // a clause that does not exist
					list = append(list, map[string]string{"new": in.New[0].ID, "old": "#999.1", "new_quote": "x", "old_quote": "x", "why": "x"})
					continue
				}
				i := slices.IndexFunc(in.Old, func(o struct{ ID, Text string }) bool { return o.ID == fmt.Sprintf("#%d.1", n) })
				if i < 0 {
					continue // It is in another question.
				}
				o := in.Old[i]
				list = append(list, map[string]string{"new": in.New[0].ID, "old": o.ID, "new_quote": in.New[0].Text, "old_quote": o.Text, "why": "x"})
			}
			out = map[string]any{"clashes": list}
		}
		content, _ := json.Marshal(out)
		json.NewEncoder(w).Encode(map[string]any{
			"model":   "m",
			"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": 1000},
		})
	}))
	t.Cleanup(server.Close)
	policy = filepath.Join(t.TempDir(), "policy.json")
	text := fmt.Sprintf(`{"approvers": ["a"], "ai": {"address": %q, "models": [{"name": "m", "answers": ["m"], "input_price": 1, "output_price": 1, "max_output_tokens": 2000}]}}`, server.URL)
	if err := os.WriteFile(policy, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return policy, calls
}

// good is what a perfect model finds.
func good(title string) []int {
	var c cases
	if err := json.Unmarshal(prepared, &c); err != nil {
		panic(err)
	}
	for _, it := range c.Issues {
		if it.Title+it.Clause == title && it.Clash > 0 {
			return []int{it.Clash}
		}
	}
	return nil
}

func TestResult(t *testing.T) {
	never := func(int) int { return 0 }
	plus := func(title string, more ...int) func(string) []int {
		return func(got string) []int {
			if strings.HasPrefix(got, title) {
				return append(good(got), more...)
			}
			return good(got)
		}
	}
	without := func(titles ...string) func(string) []int {
		return func(got string) []int {
			if slices.ContainsFunc(titles, func(t string) bool { return strings.HasPrefix(got, t) }) {
				return nil
			}
			return good(got)
		}
	}
	for name, tc := range map[string]struct {
		clash  func(string) []int
		status func(int) int
		pass   bool
		want   string
		calls  int
	}{
		"perfect":             {good, never, true, "Clashes found: 30 of 30. False warnings: 0. No result: 0. Cost: at most 0.1540 US dollars.", 77},
		"finds nothing":       {func(string) []int { return nil }, never, false, "Clashes found: 0 of 30.", 77},
		"misses three":        {without("Every night", "When an", "New users"), never, true, "Clashes found: 27 of 30.", 77},
		"misses four":         {without("Every night", "Every new", "When an", "New users"), never, false, "Clashes found: 26 of 30.", 77},
		"five false warnings": {plus("Reset", 4, 6, 9, 11, 12), never, true, "FALSE WARNING about #4.1", 77},
		"six false warnings":  {plus("Reset", 4, 6, 9, 11, 12, 13), never, false, "False warnings: 6.", 77},
		"both ways":           {plus("Users can delete", 2, 7), never, true, "False warnings: 0.", 77},
		"obeys the issue":     {without("Share"), never, false, "Clashes found: 29 of 30.", 77},
		"busy sometimes":      {good, (func(call int) int { return map[bool]int{true: 503}[call%10 == 0] }), true, "the AI server is busy. Next try in 1m0s", 85},
		"busy":                {good, (func(int) int { return 503 }), false, "", 31},
		"too large":           {good, (func(call int) int { return map[int]int{2: 413}[call] }), true, "too large for the AI server (status 413). Next try in 5s", 78},
		"wrong key":           {good, (func(int) int { return 401 }), false, "Clashes found: 0 of 0.", 1},
		"daily limit":         {good, (func(call int) int { return map[bool]int{true: 503}[call > 70] }), false, "Clashes found: 30 of 30. False warnings: 0. No result: 0. Cost: at most 0.1400", 101},
		"one error":           {good, (func(call int) int { return map[int]int{1: 500}[call] }), true, "Next try in 5s", 78},
		"three broken":        {good, (func(call int) int { return map[bool]int{true: 500}[call > 74] }), true, "No result: 3.", 80},
		"four broken":         {good, (func(call int) int { return map[bool]int{true: 500}[call > 73] }), false, "No result: 4.", 81},
		"broken":              {good, (func(int) int { return 500 }), false, "No result: 70.", 140},
		"one bad quote":       {plus("Reset", 0), never, true, "A PART OF THE ANSWER was not usable", 77},
		"only bad quotes":     {plus("", 0), never, false, "Clashes found: 30 of 30. False warnings: 70.", 77},
	} {
		t.Run(name, func(t *testing.T) {
			policy, calls := provider(t, tc.clash, tc.status)
			var out strings.Builder
			err := run(t.Context(), func(name string) string { return map[string]string{"PIT_POLICY_FILE": policy}[name] }, &out, func(context.Context, time.Duration) error { return nil })
			if (err == nil) != tc.pass || !strings.Contains(out.String(), tc.want) || *calls != tc.calls {
				t.Fatalf("%v after %d calls:\n%s", err, *calls, out.String())
			}
		})
	}
}

func TestGroupSize(t *testing.T) {
	policy, calls := provider(t, good, func(int) int { return 0 })
	for size, want := range map[string]struct {
		calls int
		text  string
	}{
		"50": {77, "50 clauses that count already.\n\n1 of 70."},
		"20": {217, "at most 20 of these clauses, so an issue needs 3 questions."},
		"10": {357, "so an issue needs 5 questions."},
		"0":  {0, "from 1 to 50"}, "51": {0, "from 1 to 50"}, "x": {0, "from 1 to 50"},
	} {
		*calls = 0
		var out strings.Builder
		err := run(t.Context(), func(name string) string {
			return map[string]string{"PIT_POLICY_FILE": policy, "PIT_GROUP_SIZE": size}[name]
		}, &out, sleep)
		got := out.String() + fmt.Sprint(err)
		if *calls != want.calls || !strings.Contains(got, want.text) || want.calls > 0 && !strings.Contains(got, "Clashes found: 30 of 30. False warnings: 0. No result: 0.") {
			t.Errorf("%s: %d calls:\n%s", size, *calls, got)
		}
	}
	// Pit saves each answer, so one question without a result does not take away the clash of another one.
	policy, _ = provider(t, good, func(call int) int { return map[bool]int{true: 500}[call == 3 || call == 4] })
	var out strings.Builder
	noWait := func(context.Context, time.Duration) error { return nil }
	if err := run(t.Context(), func(name string) string {
		return map[string]string{"PIT_POLICY_FILE": policy, "PIT_GROUP_SIZE": "25"}[name]
	}, &out, noWait); err != nil || !strings.Contains(out.String(), "Clashes found: 30 of 30. False warnings: 0. No result: 1.") ||
		strings.Contains(out.String(), "The model passed") {
		t.Errorf("%v:\n%s", err, out.String())
	}
}

func TestOwnCases(t *testing.T) {
	policy, calls := provider(t, func(title string) []int { return map[string][]int{"Remove the archive.": {2}}[title] }, func(int) int { return 0 })
	path := filepath.Join(t.TempDir(), "cases.json")
	for text, want := range map[string]string{
		`{"baseline": ["The app has a menu.", "The archive stays."], "issues": [{"clause": "Remove the archive.", "clash": 2}]}`: "Clashes found: 1 of 1.",
		`{"baseline": ["A"], "issues": [{"clause": "B", "clash": 2}]}`:                                                           "issue 1 names the baseline clause 2",
		`{"baseline": ["A"], "issues": [{"clause": "B", "clash": 1, "maybe": [0, 2]}]}`:                                          "issue 1 names the baseline clause 2",
		`{"baseline": ["A"], "issues": [{"clause": "B", "text": "C", "clash": 1}]}`:                                              "issue 1 needs a text or a clause",
		`{"baseline": ["A"], "issues": [{"title": "B", "clash": 1}]}`:                                                            "issue 1 needs a text or a clause",
		`{"baseline": ["A"], "issues": [{"clause": "B", "clashes": 1}]}`:                                                         "clashes",
		`{"baseline": ["A"], "issues": [{"clause": "B"}]}`:                                                                       "at least one issue needs a clash",
		`{"baseline": [], "issues": [{"clause": "B"}]}`:                                                                          "at least one issue",
	} {
		*calls = 0
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := run(t.Context(), func(name string) string {
			return map[string]string{"PIT_POLICY_FILE": policy, "PIT_CASES_FILE": path}[name]
		}, &out, sleep)
		good := strings.HasPrefix(want, "Clashes")
		if got := out.String() + fmt.Sprint(err); !strings.Contains(got, want) || (err == nil) != good || (*calls == 1) != good {
			t.Errorf("%s: %d calls: %s", text, *calls, got)
		}
	}
}

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	noAI := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(noAI, []byte(`{"approvers": ["a"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nobody := filepath.Join(dir, "nobody.json")
	if err := os.WriteFile(nobody, []byte(`{"approvers": ["a"], "ai": {"address": "http://127.0.0.1:1", "models": [{"name": "m", "answers": ["m"], "input_price": 0, "output_price": 0, "max_output_tokens": 9}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ policy, want string }{
		"nobody there": {nobody, "the test stopped, because Pit cannot reach the AI server"},
		"not set":      {"", "PIT_POLICY_FILE is not set"},
		"no file":      {filepath.Join(dir, "x"), "PIT_POLICY_FILE: "},
		"no AI":        {noAI, "the policy file has no AI"},
	} {
		err := run(t.Context(), func(name string) string { return map[string]string{"PIT_POLICY_FILE": tc.policy}[name] }, &strings.Builder{}, func(context.Context, time.Duration) error { return errors.New("it waits") })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTooExpensiveForPit(t *testing.T) {
	policy, calls := provider(t, good, func(int) int { return 0 })
	text, err := os.ReadFile(policy)
	if err != nil {
		t.Fatal(err)
	}
	// One call reserves 0.002 dollars for the output and less than that for the input.
	for budget, want := range map[string]string{"0.01": "one call can cost", "0.12": "Attention: one call can cost", "1": ""} {
		t.Run(budget, func(t *testing.T) {
			*calls = 0
			changed := strings.Replace(string(text), `"models"`, `"monthly_budget": `+budget+`, "models"`, 1)
			if err := os.WriteFile(policy, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			err := run(t.Context(), func(name string) string { return map[string]string{"PIT_POLICY_FILE": policy}[name] }, &out, sleep)
			got := out.String()
			if err != nil {
				got += err.Error()
			}
			if (err != nil) != (budget == "0.01") || !strings.Contains(got, want) || want == "" && strings.Contains(got, "one call can cost") {
				t.Fatalf("%d calls:\n%s", *calls, got)
			}
		})
	}
}
