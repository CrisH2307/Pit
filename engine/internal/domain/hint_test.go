package domain

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The HTML in formats.json comes from cmark-gfm, the Markdown converter of GitHub, with a line break for each new line
// like in an issue.
func TestWaysToWriteRequirements(t *testing.T) {
	data, err := os.ReadFile("testdata/formats.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []struct {
		Name, HTML, Why, Fix string
		Clauses              []string
		Long                 []int
	}
	if err := json.Unmarshal(data, &all); err != nil || len(all) != 38 {
		t.Fatal(len(all), err)
	}
	rules := []string{"Invoices stay readable for 7 years.", "A sent invoice cannot be changed."}
	for _, tc := range all {
		t.Run(tc.Name, func(t *testing.T) {
			if got := OwnClauses(tc.HTML); !slices.Equal(got, tc.Clauses) {
				t.Errorf("got %q, want %q", got, tc.Clauses)
			}
			if got := ReadList(tc.HTML).Long; !slices.Equal(got, tc.Long) {
				t.Errorf("long: got %v, want %v", got, tc.Long)
			}
			h := FindHint(tc.HTML)
			if tc.Why == "" {
				if h != nil {
					t.Errorf("got the hint %+v", h)
				}
				return
			}
			if h == nil || h.Why != tc.Why {
				t.Fatalf("got the hint %+v, want %q", h, tc.Why)
			}
			fix := "example"
			if h.Do != "" {
				fix = "do"
			} else if slices.Equal(h.Rules, rules) {
				fix = "copy"
			}
			if fix != tc.Fix || fix != "copy" && h.Rules != nil {
				t.Errorf("got %+v, want %s", h, tc.Fix)
			}
		})
	}
}

func TestHeadingKind(t *testing.T) {
	for text, want := range map[string]int{
		"Requirements": requirements, "REQUIREMENT:": requirements, "2.1) Requirements": requirements, "✅ Requirements": requirements,
		"Requirements and Acceptance Criteria": requirements, "Requirements / acceptance criteria": requirements, "(Requirements)": requirements,
		"Acceptance Criteria": criteria, "acceptance criterion": criteria,
		"": 0, "1.": 0, "Requirements and": 0, "Requirements, Notes": 0, "~~Requirements~~": 0, "No requirements": 0, "Requirement: #14": 0,
		"Requirements 2": 0, "Requirements?": 0, "System requirements": 0, strings.Repeat("requirement/", 20) + "requirement": 0, "Requirments": 0, "Criteria": 0,
	} {
		if got := headingKind(text); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
	for text, want := range map[string]bool{"Reqirements": true, "Requierments": true, "##Requirments": true, "Acceptence Criteria": true,
		"Retirement": false, "Retirements": false, "Environments": false, "Requests": false, "Requirement 1": false, "": false, "Requirements to install": false} {
		if got := almostHeading(text); got != want {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestRequirementsWinOverAcceptanceCriteria(t *testing.T) {
	one, two := "<ul><li>one</li></ul>", "<ul><li>two</li></ul>"
	for html, want := range map[string]string{
		"<h2>Acceptance Criteria</h2>" + two + "<h2>Requirements</h2>" + one:               "one",
		"<h2>Requirements</h2>" + one + "<h2>Acceptance Criteria</h2>" + two:               "one",
		"<h2>Requirements</h2><p>text</p><h2>Acceptance Criteria</h2>" + two:               "",
		"<h2>Requirements</h2><h3>Requirement</h3>" + one + "<h3>Other</h3>" + two:         "one|two",
		"<h1>Requirements</h1><h2>Requirements</h2>" + one + "<h2>Other</h2>" + two:        "one",
		"<h1>Acceptance Criteria</h1>" + two + "<h3>Requirements</h3>" + one:               "one",
		"<blockquote><h2>Requirements</h2></blockquote><h2>Acceptance Criteria</h2>" + two: "two",
		"<h2>Notes</h2>" + one: "",
	} {
		if got := OwnClauses(html); strings.Join(got, "|") != want {
			t.Errorf("%s: got %q, want %q", html, got, want)
		}
	}
}

func TestIgnoredCriteria(t *testing.T) {
	list := "<ul><li>one</li></ul>"
	for html, want := range map[string]bool{
		"<h2>Requirements</h2>" + list + "<h2>Acceptance Criteria</h2>" + list:             true,
		"<h2>Requirements</h2>" + list + "<h3>Acceptance Criteria</h3>" + list:             false, // It is a part of the list.
		"<h2>Requirements</h2>" + list + "<h2>Acceptance Criteria</h2><p>none</p>":         false,
		"<h2>Requirements</h2>" + list + "<h2>Acceptance Criteria</h2><h3>API</h3>" + list: true,
		"<h2>Acceptance Criteria</h2>" + list:                                              false,
		"<h2>Requirements</h2><p>See below.</p><h2>Acceptance Criteria</h2>" + list:        true,
		"<h2>Requirements</h2>" + list + "<h2>Acceptance Criteria</h2><h2>N</h2>" + list:   false,
	} {
		if got := ReadList(html).Ignored; got != want {
			t.Errorf("%s: got %v", html, got)
		}
	}
	if h := FindHint("<h2>Requirements</h2><p>See below.</p><h2>Acceptance Criteria</h2>" + list); h == nil || h.Do == "" || h.Rules != nil {
		t.Errorf("got %+v", h)
	}
}

func TestListBelowASmallerHeading(t *testing.T) {
	h := FindHint("<h2>Requirments</h2><h3>API</h3><ul><li>one</li></ul>")
	if h == nil || h.Line != "Requirments" || !strings.Contains(h.Do, "instead of this line") {
		t.Errorf("got %+v", h)
	}
}

// A corrected text must not lose or change anything. If Pit does not understand every line, it shows no such text.
func TestCorrectedList(t *testing.T) {
	head := "<h2>Requirements</h2>"
	for name, tc := range map[string]struct {
		html  string
		rules []string
	}{
		"introduction":       {head + "<p>Never do this:<br>delete it<br>rename it</p>", nil},
		"typo above lines":   {"<h2>Requirments</h2><p>-one<br>-two</p>", []string{"one", "two"}},
		"plain line":         {"<p>Requirements<br>1)one<br>2)A two</p>", []string{"one", "A two"}},
		"next heading":       {head + "<p>one</p><h2>Notes</h2><p>two</p>", []string{"one"}},
		"versions":           {head + "<p>1.x clients work<br>2.x clients get a warning</p>", []string{"1.x clients work", "2.x clients get a warning"}},
		"options":            {head + "<p>--dry-run changes nothing<br>-v prints the version<br>-5 degrees</p>", []string{"--dry-run changes nothing", "-v prints the version", "-5 degrees"}},
		"wrapped line":       {head + "<p>-Invoices stay<br>for 7 years<br>-A sent invoice</p>", nil},
		"line between":       {head + "<p>one</p><hr><p>two</p>", nil},
		"part after a rule":  {head + "<p>one</p><h3>UI</h3><p>two</p>", nil},
		"mixed signs":        {head + "<p>-one<br>•two</p>", nil},
		"parts":              {head + "<h3>API</h3><p>one</p><h3>UI</h3><p>two</p>", nil},
		"later introduction": {head + "<p>one<br>Never:<br>two</p>", nil},
		"supersedes":         {head + "<p>Supersedes: #1.1<br>one</p>", nil},
		"only supersedes":    {head + "<ul><li>Supersedes: #1.1</li></ul>", nil},
		"link":               {head + `<p>see <a href="https://example.com">this</a></p>`, nil},
		"code":               {head + "<pre>- one\n  - two</pre>", nil},
		"nothing below":      {head + "<h2>Notes</h2><p>two</p>", nil},
		"only a colon":       {head + "<p>Later:</p>", nil},
		"long rule":          {head + "<p>" + strings.Repeat("x", MaxClauseLength+1) + "</p>", nil},
		"many rules":         {head + strings.Repeat("<p>x</p>", MaxClauses+1), nil},
		"footnote":           {head + `<section data-footnotes=""><ol><li>a note</li></ol></section>`, nil},
	} {
		h := FindHint(tc.html)
		if h == nil || !slices.Equal(h.Rules, tc.rules) || h.Do != "" {
			t.Errorf("%s: got %+v", name, h)
		}
	}
	for name, html := range map[string]string{
		"setting":      "<pre>requirements:\n  - docker</pre>",
		"broken HTML":  head + "<p",
		"topics":       "<ul><li>Requirements</li><li>Budget</li></ul>",
		"one per part": "<h2>Requirement 1</h2><p>one</p><h2>Requirement 2</h2><p>two</p>",
	} {
		if h := FindHint(html); h != nil {
			t.Errorf("%s: got %+v", name, h)
		}
	}
}

// Anyone can open an issue, so a strange one must not keep Pit busy.
func TestManyHeadings(t *testing.T) {
	start := time.Now()
	FindHint(strings.Repeat("<h1>a</h1>", 16_000))
	FindHint(strings.Repeat("<h1>Requirments</h1>", 16_000))
	if d := time.Since(start); d > 5*time.Second {
		t.Fatal(d)
	}
}
