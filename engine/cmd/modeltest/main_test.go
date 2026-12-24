package main

import (
	"encoding/json"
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
// the title and returns a clash with each baseline clause of the result.
func provider(t *testing.T, clash func(title string) []int, broken func(call int) bool) (policy string, calls *int) {
	calls = new(int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if broken(*calls) {
			w.WriteHeader(http.StatusServiceUnavailable)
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
	never := func(int) bool { return false }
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
		broken func(int) bool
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
		"busy sometimes": {good, func(call int) bool { return call%3 == 0 }, true, "the AI server is busy. Next try in", 20},
		"off":            {good, func(int) bool { return true }, false, "No result: 7.", 21},
	} {
		t.Run(name, func(t *testing.T) {
			policy, calls := provider(t, tc.clash, tc.broken)
			var out strings.Builder
			err := run(t.Context(), func(name string) string { return map[string]string{"PIT_POLICY_FILE": policy}[name] }, &out, time.Millisecond)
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
	for name, tc := range map[string]struct{ policy, want string }{
		"not set": {"", "PIT_POLICY_FILE is not set"},
		"no file": {filepath.Join(dir, "x"), "PIT_POLICY_FILE: "},
		"no AI":   {noAI, "the policy file has no AI"},
	} {
		err := run(t.Context(), func(name string) string { return map[string]string{"PIT_POLICY_FILE": tc.policy}[name] }, &strings.Builder{}, 0)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
