package domain

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The file issue.html is GitHub's own answer for issue.md, from its address /markdown.
func githubHTML(t *testing.T) string {
	b, err := os.ReadFile("testdata/issue.html")
	if err != nil {
		t.Fatal(err)
	}
	if err := ReadHTML(string(b)); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOwnClausesFromGitHub(t *testing.T) {
	want := []string{
		"Login works <!-- v2", "Logout works", "Reset works -->", // GitHub shows this comment, because it is not closed in its item.
		"Strip `<!--` and `-->` from input",
		"done @Someone see #12 and #3",
		"~~struck~~ bold",
		"one",
		"never: - delete HID HIDP - rename STYW",
		"code: ttl=5 <b>",
		"[image: alt text]",
	}
	if got := OwnClauses(githubHTML(t)); !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestIssueTextFromGitHub(t *testing.T) {
	want := `Title

## Requirements
- Login works <!-- v2
- Logout works
- Reset works -->
- Strip ` + "`<!--` and `-->`" + ` from input
- done @Someone see #12 and #3
- ~~struck~~ bold
- one
- never:
  - delete HID
    HIDP
  - rename STYW
- code:
` + "```\nttl=5 <b>\n```" + `
- [image: alt text]
Requirement: #12
second line
` + "`Requirement: #13`" + `
> Requirement: #14
More
- inside
## Notes
---
a | b |
1 | 2 |
text1 $x^2$ <!-- shown --> 😄`
	if got := IssueText("Title", githubHTML(t)); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestOwnClauses(t *testing.T) {
	list := "<ul><li>one</li><li>two</li></ul>"
	for name, tc := range map[string]struct {
		html string
		want []string
	}{
		"list":            {"<h2>Requirements</h2>" + list, []string{"one", "two"}},
		"text before":     {"<h1>requirements:</h1><p>Hello</p>" + list, []string{"one", "two"}},
		"two lists":       {"<h2>Requirements</h2>" + list + "<ol><li>three</li></ol>", []string{"one", "two", "three"}},
		"text ends it":    {"<h2>Requirements</h2>" + list + "<p><strong>Out of scope</strong></p><ul><li>three</li></ul>", []string{"one", "two"}},
		"line ends it":    {"<h2>Requirements</h2>" + list + "<hr><ul><li>three</li></ul>", []string{"one", "two"}},
		"quote ends it":   {"<h2>Requirements</h2>" + list + "<blockquote><ul><li>three</li></ul></blockquote>" + list, []string{"one", "two"}},
		"smaller heading": {"<h2>Requirements</h2>" + list + "<p>text</p><h3>Part</h3><ul><li>three</li></ul>", []string{"one", "two", "three"}},
		"next heading":    {"<h2>Requirements</h2>" + list + "<h2>Notes</h2><ul><li>three</li></ul>", []string{"one", "two"}},
		"other heading":   {"<h2>Non requirements</h2>" + list, nil},
		"no heading":      {"<p>Requirements</p>" + list, nil},
		"quoted heading":  {"<blockquote><h2>Requirements</h2></blockquote>" + list, nil},
		"quoted list":     {"<h2>Requirements</h2><blockquote>" + list + "</blockquote>", nil},
		"heading in list": {"<ul><li><h2>Requirements</h2></li><li>one</li></ul>", nil},
		"no list":         {"<h2>Requirements</h2><p>It must be fast.</p>", nil},
		"empty items":     {"<h2>Requirements</h2><ul><li></li><li><input type=\"checkbox\"> </li><li>\u3164\u200b</li><li>one</li></ul>", []string{"one"}},
		"quote in item":   {"<h2>Requirements</h2><ul><li>one<blockquote>more</blockquote></li></ul>", []string{"one more"}},
		"hidden parts":    {"<h2>Requirements</h2><ul><li>on\u200be<svg><title>no</title></svg><span hidden=\"\">no <b>no</b></span><!-- no --> more</li></ul>", []string{"one more"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := OwnClauses(tc.html); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTickedBoxIsNoNewText(t *testing.T) {
	box := func(attributes, text string) string {
		return IssueText("Title", `<ul><li><input type="checkbox" `+attributes+`> `+text+`</li></ul>`)
	}
	if box(``, "one") != box(`checked=""`, "one") {
		t.Error("a ticked box changes the text")
	}
	if box(``, "one") == box(``, "two") || IssueText("a", "") == IssueText("b", "") {
		t.Error("an edit does not change the text")
	}
}

func TestReadHTML(t *testing.T) {
	for _, good := range []string{"", "text", "<p>a<br>b</p>", "<p>&nbsp;&eacute;&#39;</p>", "<img src=\"x\"><input disabled>", "<p>a</p>\n<hr>", "a<br>", "<p>\x01\x7f\uffff\r\n</p>"} {
		if err := ReadHTML(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"<p", "<p>a", "<p a='"} {
		if err := ReadHTML(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := OneLine(" a\u202e\n\tb\u00a0\U000E0069\u200bc\u3164 "); got != "a b c" {
		t.Fatalf("got %q", got)
	}
	if strings.Contains(IssueText("T", "<pre>  a\u200b\n b</pre>"), "\u200b") {
		t.Fatal("code keeps characters that nobody sees")
	}
}
