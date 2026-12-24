package domain

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The HTML files are GitHub's own answers for the Markdown files next to them, from its address /markdown.
func githubHTML(t *testing.T, name string) string {
	b, err := os.ReadFile("testdata/" + name)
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
	if got, _ := OwnClauses(githubHTML(t, "issue.html")); !slices.Equal(got, want) {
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
text^([1]) $x^2$ <!-- shown --> 😄`
	if got := IssueText("Title", githubHTML(t, "issue.html")); got != want {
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
			if got, _ := OwnClauses(tc.html); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFootnotesPicturesAndDiagramsFromGitHub(t *testing.T) {
	html := githubHTML(t, "more.html")
	want := []string{"at most 10^(6) rows, x_(1), 5 per user^([1])", "[image: a < b] and link", "Ctrl [image: :octocat:] <p>"}
	if got, more := OwnClauses(html); !slices.Equal(got, want) || !more {
		t.Fatalf("got %q, %v", got, more)
	}
	again := strings.ReplaceAll(html, "64291f16d32bb8a545d11fa2c161ae53", "0") // GitHub makes these numbers new each time.
	again = strings.ReplaceAll(again, "ca40eab5-98a5-45cc-bebf-74203d02581b", "1")
	if TextHash("T", html) != TextHash("T", again) {
		t.Fatal("the same text has two hashes")
	}
	if TextHash("T", html) == TextHash("T", strings.Replace(html, "https://example.com/c.png", "https://example.com/x.png", 1)) {
		t.Fatal("another picture for a dark screen is the same text")
	}
	if text := IssueText("T", html); strings.Contains(text, "Loading") || strings.Contains(text, "Footnotes") {
		t.Fatalf("this is only for screen readers: %s", text)
	}
	const private = `<p><a href="https://private-user-images.githubusercontent.com/1.png?jwt=KEY"><img src="https://private-user-images.githubusercontent.com/1.png?jwt=KEY"></a></p>`
	if TextHash("T", private) != TextHash("T", strings.ReplaceAll(private, "KEY", "new")) {
		t.Fatal("a new key for a private picture is a new text")
	}
	const query = `<p><a href="https://example.com/?a=1">x</a></p>`
	if TextHash("T", query) == TextHash("T", strings.Replace(query, "a=1", "a=2", 1)) {
		t.Fatal("another address is the same text")
	}
}

func TestMoreTextBelowTheHeading(t *testing.T) {
	for html, want := range map[string]bool{
		"<p>a</p><h2>Requirements</h2><ul><li>one</li></ul><h2>Notes</h2><p>b</p>":                                   false,
		"<h2>Requirements</h2><p>Never do this:</p><ul><li>one</li></ul>":                                            true,
		"<h2>Requirements</h2><ul><li>one</li></ul><p>and</p>":                                                       true,
		"<h2>Requirements</h2><h3>Part</h3><ul><li>one</li></ul>":                                                    false,
		"<h2>Requirements</h2><ul><li>one</li></ul><h3>Part</h3><p>and</p><ul><li>two</li></ul>":                     true,
		"<h2>Requirements</h2><ul><li>one</li></ul><hr>":                                                             false,
		`<h2>Requirements</h2><ul><li>one<sup><a data-footnote-ref="" href="#1">1</a></sup></li></ul><h2>Notes</h2>`: true,
		`<h2>Requirements</h2><ul><li>one</li></ul><section data-footnotes=""><ol><li>a note</li></ol></section>`:    false,
		`<h2>Requirements</h2><ul><li>one<p>b<a data-footnote-ref="" href="#1">1</a></p></li></ul>`:                  true,
	} {
		if _, got := OwnClauses(html); got != want {
			t.Errorf("%s: got %v", html, got)
		}
	}
}

func TestTextHash(t *testing.T) {
	base := `<ul><li>one</li></ul><p>- two <img src="a.png?token=1"> <a href="x">y</a></p>`
	same := `<ul><li><input type="checkbox" checked=""> one</li></ul><p>-  two <img src="a.png?token=2"> <a href="x">y</a></p>`
	if TextHash("T", base) != TextHash("T", same) {
		t.Error("the same text has two hashes")
	}
	for name, other := range map[string]string{
		"list":    `<ul><li>one</li><li>two <img src="a.png"> <a href="x">y</a></li></ul>`,
		"picture": strings.Replace(base, "a.png", "b.png", 1),
		"link":    strings.Replace(base, `href="x"`, `href="z"`, 1),
		"video":   base + `<video src="a"></video>`,
		"word":    strings.Replace(base, "one", "on", 1),
		"broken":  base + "<p",
	} {
		if TextHash("T", base) == TextHash("T", other) {
			t.Errorf("%s: the same hash", name)
		}
	}
	if TextHash("T", "<p") == TextHash("T", "<p>a") || TextHash("T", base) == TextHash("U", base) {
		t.Error("different texts have the same hash")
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
