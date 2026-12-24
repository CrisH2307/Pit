package domain

import (
	"crypto/sha256"
	"encoding/hex"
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

// IssueText is the part of an issue that a requirement comes from: everything that a reader sees. A ticked box does
// not change it. The address behind a link is not part of it.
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

// Hash is a short name for a text.
func Hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// OwnClauses returns the list below a heading "Requirements". With it, people write the clauses themselves. The list
// ends at the next text that is not part of it. A smaller heading can start another part of the list.
func OwnClauses(html string) (clauses []string) {
	level := 0     // of the heading "Requirements". 0: outside
	last := 0      // the list item of the newest clause
	ended := false // The list of this heading is complete.
	found, _ := lines(html)
	for _, l := range found {
		switch {
		case l.level > 0 && l.item == 0 && !l.quote:
			if strings.EqualFold(strings.TrimRight(l.text, ": "), "requirements") {
				level = l.level
			} else if l.level <= level {
				level = 0
			}
			last, ended = 0, false
		case level == 0 || ended:
		case l.item == 0:
			ended = last != 0
		case l.item != last:
			clauses = append(clauses, l.text)
			last = l.item
		default:
			// A list inside a list item says something about it, so it stays with it.
			mark := " "
			if l.first {
				mark = " - "
			}
			clauses[len(clauses)-1] += mark + l.text
		}
	}
	return clauses
}
