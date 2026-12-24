package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestOwnClauses(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"list":             {"Text\n\n## Requirements\n- one\n* two\n+ three\n\n1. four\n2) five", []string{"one", "two", "three", "four", "five"}},
		"boxes":            {"# requirements:\n- [ ] one\n- [x] two", []string{"one", "two"}},
		"windows lines":    {"# Requirements\r\n- one\r\n- two\r\n", []string{"one", "two"}},
		"long lines":       {"# Requirements\n- one\ngoes on\n\n  and on\n\nThis is other text.\n- two", []string{"one goes on and on", "two"}},
		"next heading":     {"## Requirements\n- one\n### Part\n- two\n## Notes\n- three", []string{"one", "two"}},
		"closed heading":   {"## Requirements ##\n- one", []string{"one"}},
		"no heading":       {"Requirements\n- one", nil},
		"other heading":    {"# Non requirements\n- one", nil},
		"no list":          {"# Requirements\nIt must be fast.", nil},
		"in code":          {"```\n# Requirements\n- one\n```", nil},
		"code in the list": {"# Requirements\n- one\n```\n- two\n```\n- three", []string{"one", "three"}},
		"hidden heading":   {"<!-- # Requirements -->\n- one", nil},
		"hidden clause":    {"# Requirements\n- one\n<!--\n- two\n-->\n- three", []string{"one", "three"}},
		"hidden words":     {"# Requirements\n- keep <!-- not --> it", []string{"keep it"}},
		"never closed":     {"# Requirements\n- one\n<!--\n- two", []string{"one"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := OwnClauses(tc.body); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIssueText(t *testing.T) {
	base := IssueText("Title", "- [ ] one\n- two")
	for _, same := range []string{"- [x] one\n- two", "- [X] one  \r\n- two\n", "- [ ] one<!-- a note -->\n- two"} {
		if got := IssueText("Title", same); got != base {
			t.Errorf("%q changes the text: %q", same, got)
		}
	}
	for _, other := range []string{"- [ ] one", "- [ ] one\n- two!", "- [ ] one\n- two [x]"} {
		if IssueText("Title", other) == base {
			t.Errorf("%q does not change the text", other)
		}
	}
	if IssueText("Other", "- [ ] one\n- two") == base {
		t.Error("the title does not count")
	}
	if got := IssueText("T", "a <!-- secret --> b\n<!-- more"); strings.Contains(got, "secret") || strings.Contains(got, "more") {
		t.Errorf("hidden text stays: %q", got)
	}
	// In code, the same characters are visible and mean nothing special.
	if got := IssueText("T", "```\n<!-- shown -->\n- [x] a\n```"); !strings.Contains(got, "shown") || !strings.Contains(got, "[x]") {
		t.Errorf("code changed: %q", got)
	}
}
