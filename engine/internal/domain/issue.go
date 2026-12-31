package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// Limits for one issue. A bigger one should be split.
const (
	MaxTextLength   = 20_000 // characters
	MaxClauses      = 20
	MaxClauseLength = 300 // characters
)

// Fields are the parts of a complete requirement.
var Fields = []string{"actor", "trigger", "outcome", "limits", "example"}

// IssueText is everything that a reader sees in an issue. A ticked box does not change it.
func IssueText(title, html string) string {
	var b strings.Builder
	b.WriteString(OneLine(title) + "\n")
	code := false
	found, _ := lines(html)
	for _, l := range found {
		if l.code != code {
			b.WriteString("\n```")
			code = l.code
		}
		b.WriteString("\n")
		if l.quote {
			b.WriteString("> ")
		}
		if l.depth > 0 && !l.code {
			b.WriteString(strings.Repeat("  ", l.depth-1))
			if l.first {
				b.WriteString("- ")
			} else {
				b.WriteString("  ")
			}
		}
		if l.level > 0 {
			b.WriteString(strings.Repeat("#", l.level) + " ")
		}
		b.WriteString(l.text)
	}
	if code {
		b.WriteString("\n```")
	}
	return strings.TrimSpace(b.String())
}

// TextHash names one exact text of an issue. It is different if anything is different that a reader sees or can click
// on, but not for a ticked box.
func TextHash(title, html string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q\n", OneLine(title))
	found, err := lines(html)
	for _, l := range found {
		fmt.Fprintf(&b, "%q %q %d %d %d %t %t %t\n", l.text, l.refs, l.level, l.item, l.depth, l.first, l.code, l.quote)
	}
	if err != nil {
		fmt.Fprintf(&b, "%q\n", html)
	}
	return Hash(b.String())
}

// Hash is a short name for a text.
func Hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// OwnClauses returns the list below a heading "Requirements", or "Acceptance Criteria" if there is no such heading.
// With it, people write the clauses themselves. The list ends at the next text that is not part of it. A smaller
// heading can start another part of the list. More reports if there is other text below the heading or in a footnote.
func OwnClauses(html string) (clauses []string, more bool) {
	clauses, _, more = ownClauses(html)
	return clauses, more
}

// LongClauses returns the numbers of the clauses that people wrote on more than one line. A second line can be a rule
// of its own, if only its "- " is missing or wrong.
func LongClauses(html string) []int {
	_, long, _ := ownClauses(html)
	return long
}

func ownClauses(html string) (clauses []string, long []int, more bool) {
	level := 0     // of the heading "Requirements". 0: outside
	last := 0      // the list item of the newest clause
	ended := false // The list of this heading is complete.
	found, _ := lines(html)
	kind := topKind(found)
	for _, l := range found {
		if l.foot {
			break // Footnotes are always at the end.
		}
		switch {
		case l.isHeading():
			if level > 0 && l.level > level {
				// It starts another part of the same list.
			} else if headingKind(l.text) == kind {
				level = l.level
			} else {
				level = 0
			}
			last, ended = 0, false
		case level == 0:
		case l.item != 0 && !ended && replaceLine.MatchString(l.text): // It says something about the whole issue.
		case l.item == 0 || ended:
			more = more || l.text != "---"
			ended = last != 0
		case l.item != last:
			clauses = append(clauses, l.text)
			last, more = l.item, more || l.note
		default:
			// A list inside a list item says something about it, so it stays with it.
			mark := " "
			if l.first {
				mark = " - "
			}
			clauses[len(clauses)-1] += mark + l.text
			more = more || l.note
			if n := len(clauses); !slices.Contains(long, n) {
				long = append(long, n)
			}
		}
	}
	return clauses, long, more
}
