package comment

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

func view(r *store.Requirement) View {
	v := View{Drafting: true, Requirement: r}
	v.Item = domain.Item{Number: 12, State: domain.Open, Title: "Title"}
	v.Seq = 3
	if r != nil {
		r.TextHash = domain.TextHash("Title", "")
	}
	return v
}

func TestDraftText(t *testing.T) {
	got := Text(view(&store.Requirement{
		ByAI: true, Clauses: []string{"One.", "Two."}, Questions: []string{"Why?"}, Present: []string{"actor", "limits"},
		Code: "abcdefgh", Replaces: []store.Clause{{ClauseRef: domain.ClauseRef{Issue: 3, Position: 1}, Text: "Old."}},
	}))
	want := "<!-- pit item=12 revision=3 -->\n**Pit: DRAFT** of requirement #12\n\n```\n#12.1  One.\n#12.2  Two.\n\nReplaces #3.1: Old.\n\nQuestion: Why?\n```\n\n" +
		"Confidence: 2 of 5 specified (missing: trigger, outcome, example)\n\n" +
		"Next: an approver writes `/pit approve abcdefgh` in a new comment, or `/pit approve abcdefgh baseline` if this already exists.\n\nRevision 3, open"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestStateOfTheText(t *testing.T) {
	old := view(&store.Requirement{Clauses: []string{"One."}})
	old.Title = "New title"
	unread := view(nil)
	unread.Drafting = false
	closed := view(&store.Requirement{Reason: "the AI is busy", Again: true})
	closed.State = domain.Closed
	for name, tc := range map[string]struct {
		view View
		want string
	}{
		"first":     {view(nil), "Rechecking"},
		"edited":    {old, "Rechecking"},
		"old issue": {unread, "has not read this issue"},
		"waits":     {view(&store.Requirement{Reason: "the budget is used up", Again: true}), "Not analysed**, because the budget is used up. Pit tries again later"},
		"closed":    {closed, "tries again when the issue is open again"},
		"stopped":   {view(&store.Requirement{Reason: "no AI is set up"}), "Not analysed**, because no AI is set up. Pit reads the issue again after the next edit"},
	} {
		got := Text(tc.view)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "One.") || strings.Contains(got, "Confidence") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestOtherTextBelowTheHeading(t *testing.T) {
	v := view(&store.Requirement{Clauses: []string{"One."}})
	v.HTML = "<h2>Requirements</h2><p>Never:</p><ul><li>One.</li></ul>"
	v.Requirement.TextHash = domain.TextHash(v.Title, v.HTML)
	if got := Text(v); !strings.Contains(got, "There is other text below the heading") {
		t.Fatal(got)
	}
	v.Requirement.ByAI = true
	if got := Text(v); strings.Contains(got, "There is other text") {
		t.Fatal(got)
	}
}

func TestMistakeInTheForm(t *testing.T) {
	for name, tc := range map[string]struct{ body, line, list string }{
		"heading": {"##Requirements\n\n- keep a*b\n- @all two", "##Requirements", "## Requirements\n\n- keep a\\*b\n- @all two"},
		"list":    {"## Requirements\n\nNever do this:\n1)one\n2)two", "", "## Requirements\n\nNever do this:\n\n- one\n- two"},
	} {
		v := view(nil)
		v.HTML = githubtest.HTML(tc.body)
		h := domain.FindHint(v.HTML)
		if h == nil {
			t.Fatalf("%s: no hint", name)
		}
		v.Requirement = &store.Requirement{Reason: h.Why, TextHash: domain.TextHash(v.Title, v.HTML)}
		got := Text(v)
		if !strings.Contains(got, "**Pit: Not analysed**, because "+h.Why+".") || strings.Count(got, h.Why) != 1 ||
			!strings.Contains(got, "```\n"+tc.list+"\n```") || strings.Contains(got, "It is this line:\n\n```\n"+tc.line+"\n```") != (tc.line != "") {
			t.Errorf("%s: got\n%s", name, got)
		}
		// The person copies the list, and Pit reads it. The small HTML of the test knows no signs before a character.
		if own, _ := domain.OwnClauses(githubtest.HTML(strings.ReplaceAll(tc.list, "\\", ""))); len(own) != 2 {
			t.Errorf("%s: the copied list gives %q", name, own)
		}
		// Pit saved another reason, for example with an older version or because the AI is busy.
		v.Requirement.Reason, v.Requirement.Again = "the AI is busy", true
		if got := Text(v); !strings.Contains(got, "because the AI is busy.") || !strings.Contains(got, "because "+h.Why+".") {
			t.Errorf("%s: got\n%s", name, got)
		}
	}
	v := view(&store.Requirement{Reason: "no AI is set up"})
	if got := Text(v); !strings.Contains(got, "```\n## Requirements\n\n- ") {
		t.Errorf("no example in\n%s", got)
	}
}

func TestClauseWithMoreLines(t *testing.T) {
	v := view(&store.Requirement{Clauses: []string{"One.", "Two. -Three."}})
	v.HTML = "<h2>Requirements</h2><ul><li>One.</li><li>Two.<br>-Three.</li></ul>"
	v.Requirement.TextHash = domain.TextHash(v.Title, v.HTML)
	got := Text(v)
	if warning := strings.Index(got, "`#12.2` has more than one line"); warning < 0 || warning > strings.Index(got, "/pit approve") {
		t.Fatal(got)
	}
	v.Requirement.ByAI = true
	if got := Text(v); strings.Contains(got, "more than one line") {
		t.Fatal(got)
	}
}

func TestAC15_ConfidenceHasReasons(t *testing.T) {
	for want, r := range map[string]*store.Requirement{
		"Confidence: 5 of 5 specified (actor, trigger, outcome, limits, example)":          {ByAI: true, Present: domain.Fields},
		"Confidence: 4 of 5 specified (missing: limits)":                                   {ByAI: true, Present: []string{"example", "outcome", "trigger", "actor"}},
		"Confidence: 0 of 5 specified (missing: actor, trigger, outcome, limits, example)": {ByAI: true},
		"Confidence: Unknown, because a person wrote these clauses.":                       {},
	} {
		if got := confidence(r); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Whatever the text says, it stays inside the code block and never starts a line like a clause.
func TestTextStaysInTheBlock(t *testing.T) {
	long := strings.Repeat("word ", 50) + "#12.9 @someone " + strings.Repeat("ä", 200)
	for _, text := range []string{"```", "a ```` b", "~~~", "</code> @someone #1", long} {
		got := block(12, &store.Requirement{Clauses: []string{text}, Questions: []string{text}})
		lines := strings.Split(got, "\n")
		fence := lines[0]
		if strings.Trim(fence, "`") != "" || lines[len(lines)-1] != fence || strings.Count(got, fence) != 2 {
			t.Errorf("wrong fence around %q: %q", text, got)
		}
		for _, l := range lines[1 : len(lines)-1] {
			if !strings.HasPrefix(l, "#12.1  ") && !strings.HasPrefix(l, "       ") && !strings.HasPrefix(l, "Question: ") && l != "" {
				t.Errorf("a line starts like Pit's own text: %q", l)
			}
			if utf8.RuneCountInString(l) > width && strings.Contains(strings.TrimSpace(l), " word") {
				t.Errorf("long line: %q", l)
			}
		}
	}
}

func TestProposedRules(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("word ", 40))
	v := view(nil)
	v.Proposal = &store.Proposal{Done: true, Read: []string{"README", "#5"}, Rules: []store.Rule{
		{Text: long, Source: "README", Quote: "one"}, {Text: "@all ``` two", Source: "#5", Quote: "``` two"}}}
	text := Text(v)
	for _, part := range []string{"````\n## Requirements\n\n1. " + long + "\n2. @all ``` two\n````", "1. README: one\n2. #5: ``` two\n````", "Pit read: `README`, `#5`."} {
		if !strings.Contains(text, part) {
			t.Errorf("no %q in:\n%s", part, text)
		}
	}
	// What GitHub makes out of the copied list.
	html := "<h2>Requirements</h2>\n<ol>\n<li>one</li>\n<li>two</li>\n</ol>"
	if own, more := domain.OwnClauses(html); !slices.Equal(own, []string{"one", "two"}) || more {
		t.Errorf("the copied list gives %q, %v", own, more)
	}
	v.HTML = html
	if text := Text(v); strings.Contains(text, "Proposed") {
		t.Errorf("shown although the issue has a list:\n%s", text)
	}
	v.HTML, v.State = "", domain.Closed
	if text := Text(v); strings.Contains(text, "Proposed") {
		t.Errorf("shown on a closed issue:\n%s", text)
	}
}

func TestEscape(t *testing.T) {
	for text, want := range map[string]string{
		"A total is > 100 dollars.":       "A total is > 100 dollars.",
		"> 100 dollars need an approval.": `\> 100 dollars need an approval.`,
		"# is a sign":                     `\# is a sign`,
		"- 5 degrees":                     `\- 5 degrees`,
		"2. March is the last day":        `2\. March is the last day`,
		"__init__ or a__b":                `\_\_init\_\_ or a__b`,
		"7 years":                         "7 years",
		"/users/<id> and *name*":          `/users/\<id> and \*name\*`,
		"user_name stays, _this_ too":     `user_name stays, \_this\_ too`,
		`a\b ~~c~~`:                       `a\\b \~\~c\~\~`,
		"`GET /a/<id>` and <b>":           "`GET /a/<id>` and \\<b>",
		"one ` and <b>":                   "one ` and \\<b>",
	} {
		if got := escape(text); got != want {
			t.Errorf("escape(%q) = %q, want %q", text, got, want)
		}
	}
}
