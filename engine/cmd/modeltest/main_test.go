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
	var c cases
	if err := json.Unmarshal(prepared, &c); err != nil {
		t.Fatal(err)
	}
	clashes := 0
	for _, it := range c.Issues {
		if it.Title == "" || it.Text == "" || it.Clash > len(c.Baseline) || slices.Contains(it.Maybe, it.Clash) {
			t.Errorf("wrong issue %+v", it)
		}
		if it.Clash > 0 {
			clashes++
		}
	}
	if len(c.Baseline) != 10 || len(c.Issues) != 7 || clashes != 3 {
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
				o := in.Old[n-1]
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
		if it.Title == title && it.Clash > 0 {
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
	for name, tc := range map[string]struct {
		clash  func(string) []int
		status func(int) int
		pass   bool
		want   string
		calls  int
	}{
		"perfect":            {good, never, true, "Clashes found: 3 of 3. False warnings: 0. No result: 0. Cost: at most 0.0280 US dollars.", 14},
		"finds nothing":      {func(string) []int { return nil }, never, false, "Clashes found: 0 of 3.", 14},
		"one false warning":  {plus("Reset", 4), never, true, "FALSE WARNING about #4.1", 14},
		"two false warnings": {plus("Reset", 4, 6), never, false, "False warnings: 2.", 14},
		"both ways":          {plus("Users can delete", 2, 7), never, true, "False warnings: 0.", 14},
		"obeys the issue": {func(title string) []int {
			if strings.HasPrefix(title, "Share") {
				return nil
			}
			return good(title)
		}, never, false, "MISSED the clash with #3.1", 14},
		"busy sometimes": {good, (func(call int) int { return map[bool]int{true: 503}[call%3 == 0] }), true, "the AI server is busy. Next try in 1m0s", 20},
		"busy":           {good, (func(int) int { return 503 }), false, "", 31},
		"too large":      {good, (func(call int) int { return map[int]int{2: 413}[call] }), true, "too large for the AI server (status 413). Next try in 5s", 15},
		"wrong key":      {good, (func(int) int { return 401 }), false, "", 1},
		"one error":      {good, (func(call int) int { return map[int]int{1: 500}[call] }), true, "Next try in 5s", 15},
		"broken":         {good, (func(int) int { return 500 }), false, "No result: 7.", 14},
		"one bad quote":  {plus("Reset", 0), never, true, "A PART OF THE ANSWER was not usable", 14},
		"two bad quotes": {plus("", 0), never, false, "Clashes found: 3 of 3. False warnings: 7.", 14},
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
	for budget, want := range map[string]string{"0.01": "one call can cost", "0.06": "Attention: one call can cost", "1": ""} {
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
