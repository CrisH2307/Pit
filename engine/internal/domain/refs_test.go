package domain

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestLinksFromGitHub(t *testing.T) {
	// The numbers in code and in the quote do not count.
	if got := Links(githubHTML(t, "issue.html")); !slices.Equal(got, []int{12}) {
		t.Fatalf("got %v", got)
	}
}

func TestRefs(t *testing.T) {
	for html, want := range map[string]string{
		"<p>Supersedes: #1.2</p>":                                "[#1.2]",
		"<p>text<br>\nsupersedes: #3.1, #1.20 #1.2 and #9.9</p>": "unreadable",
		"<ul><li><strong>Supersedes:</strong> #1.2.</li></ul>":   "[#1.2]",
		"<p>Supersedes: #1.2</p><p>Supersedes: #1.2, #1.3</p>":   "[#1.2 #1.3]",
		"<p>Supersedes: #3.1, #1.20 #1.2 because of the law</p>": "[#1.2 #1.20 #3.1]",
		"<p>Supersedes: #1.2; #1.3</p>":                          "unreadable",
		"<p>Supersedes #1.2</p>":                                 "unreadable",
		"<p>Supersedes the old plan</p>":                         "[]",
		"<p>Supersedes: 1.1</p>":                                 "unreadable",
		"<p>Supersedes:</p><ul><li>#1.1</li></ul>":               "unreadable",
		"<h2>Supersedes</h2><p>#1.1</p>":                         "unreadable",
		"<p>It supersedes: #1.2</p>":                             "[]",
		"<p>Supersedes: #12</p>":                                 "unreadable",
		"<p>Supersedes: <code>#1.2</code></p>":                   "unreadable",
		"<pre>Supersedes: #1.2</pre>":                            "[]",
		"<blockquote><p>Supersedes: #1.2</p></blockquote>":       "[]",
		"<p><!-- Supersedes: #1.2 --></p>":                       "[]",
		"<p>Supersedes: <del>#1.2</del></p>":                     "unreadable",
		"<p>Supersedes: #99999999999999999999.1</p>":             "unreadable",
	} {
		found, ok := Replaced(html)
		got := fmt.Sprint(found)
		if !ok {
			got = "unreadable"
		}
		if got != want {
			t.Errorf("%s: got %s, want %s", html, got, want)
		}
	}
	if got := Links("<p>Requirement: #1.2</p><p>Requirement: #2, #1</p>"); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("got %v", got)
	}
	many := "<p>Requirement: "
	for i := range 100 {
		many += fmt.Sprintf("#%d ", i+1)
	}
	if got := Links(many + "</p>"); len(got) != maxRefs {
		t.Errorf("%d links", len(got))
	}
}

func TestSupersedesIsNoClause(t *testing.T) {
	html := "<h2>Requirements</h2><ul><li>one<br>Supersedes: #1.2</li><li>Supersedes: #1.3</li><li>two</li></ul>"
	if got, more := OwnClauses(html); strings.Join(got, "|") != "one|two" || more {
		t.Fatalf("got %q, %v", got, more)
	}
}
