package domain

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The HTML in formats.json comes from cmark-gfm, the Markdown converter of GitHub, with a line break for each new line
// like in an issue.
func TestWaysToWriteRequirements(t *testing.T) {
	data, err := os.ReadFile("testdata/formats.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []struct {
		Name, HTML, Why string
		Clauses         []string
		Long            []int
	}
	if err := json.Unmarshal(data, &all); err != nil || len(all) != 38 {
		t.Fatal(len(all), err)
	}
	rules := []string{"Invoices stay readable for 7 years.", "A sent invoice cannot be changed."}
	for _, tc := range all {
		t.Run(tc.Name, func(t *testing.T) {
			if got, _ := OwnClauses(tc.HTML); !slices.Equal(got, tc.Clauses) {
				t.Errorf("got %q, want %q", got, tc.Clauses)
			}
			if got := LongClauses(tc.HTML); !slices.Equal(got, tc.Long) {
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
			var got []string
			for _, l := range h.Fixed {
				if l.Depth != 1 || !l.First {
					t.Errorf("not a list item: %+v", l)
				}
				got = append(got, l.Text)
			}
			if tc.Name == "table" {
				got = got[1:] // the head of the table
			}
			if !slices.Equal(got, rules) {
				t.Errorf("got %q", got)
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
		"Requirements 2": 0, "Requirements?": 0, "System requirements": 0, "Requirments": 0, "Criteria": 0,
	} {
		if got := headingKind(text); got != want {
			t.Errorf("%q: got %d, want %d", text, got, want)
		}
	}
	for text, want := range map[string]bool{"Reqirements": true, "Requierments": true, "##Requirments": true, "Acceptence Criteria": true,
		"Retirement": false, "Retirements": false, "Environments": false, "Requests": false, "": false, "Requirements to install": false} {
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
		"<h1>Acceptance Criteria</h1>" + two + "<h3>Requirements</h3>" + one:               "one",
		"<blockquote><h2>Requirements</h2></blockquote><h2>Acceptance Criteria</h2>" + two: "two",
		"<h2>Notes</h2>" + one: "",
	} {
		if got, _ := OwnClauses(html); strings.Join(got, "|") != want {
			t.Errorf("%s: got %q, want %q", html, got, want)
		}
	}
}

func TestCorrectedList(t *testing.T) {
	head := "<h2>Requirements</h2>"
	for name, tc := range map[string]struct {
		html string
		want []Line // nil: no list to copy
		lost bool
	}{
		"introduction":  {head + "<p>Never do this:<br>delete it<br>rename it</p>", []Line{{"Never do this:", 0, false}, {"delete it", 1, true}, {"rename it", 1, true}}, false},
		"text after":    {"<p>Requirements</p><ul><li>one</li></ul><p>Thank you</p>", []Line{{"one", 1, true}}, false},
		"text before":   {"<p>Requirements</p><p>These are new.</p><ul><li>one</li></ul>", []Line{{"These are new.", 0, false}, {"one", 1, true}}, false},
		"inner list":    {"<p>Requirements</p><ul><li>never<ul><li>delete</li></ul></li></ul>", []Line{{"never", 1, true}, {"delete", 2, true}}, false},
		"numbers":       {head + "<p>-5 degrees is the limit<br>1.5 seconds is too long</p>", []Line{{"-5 degrees is the limit", 1, true}, {"1.5 seconds is too long", 1, true}}, false},
		"supersedes":    {head + "<p>Supersedes: #1.1<br>one</p>", []Line{{"Supersedes: #1.1", 0, false}, {"one", 1, true}}, false},
		"next heading":  {head + "<p>one</p><h2>Notes</h2><p>two</p>", []Line{{"one", 1, true}}, false},
		"link":          {head + `<p>see <a href="https://example.com">this</a></p>`, []Line{{"see this", 1, true}}, true},
		"nothing below": {head + "<h2>Notes</h2><p>two</p>", nil, false},
		"only a colon":  {head + "<p>Later:</p>", nil, false},
		"too long":      {head + "<p>" + strings.Repeat("x", maxFixed+1) + "</p>", nil, false},
		"footnote":      {head + `<section data-footnotes=""><ol><li>a note</li></ol></section>`, nil, false},
	} {
		h := FindHint(tc.html)
		if h == nil || !slices.Equal(h.Fixed, tc.want) || h.Lost != tc.lost {
			t.Errorf("%s: got %+v", name, h)
		}
	}
	if h := FindHint(head + "<p"); h != nil {
		t.Errorf("broken HTML: %+v", h)
	}
}
