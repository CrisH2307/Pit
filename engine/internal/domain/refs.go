package domain

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ClauseRef names a clause, like #12.2.
type ClauseRef struct{ Issue, Position int }

func (c ClauseRef) String() string { return fmt.Sprintf("#%d.%d", c.Issue, c.Position) }

const maxRefs = 20

var (
	linkLine    = regexp.MustCompile(`(?i)^requirement:\s*(.*)$`)
	replaceWord = regexp.MustCompile(`(?i)^supersedes\b`)
	replaceLine = regexp.MustCompile(`(?i)^supersedes:\s*(.*)$`)
	issueRef    = regexp.MustCompile(`^#(\d{1,9})$`)
	clauseRef   = regexp.MustCompile(`^#(\d{1,9})\.(\d{1,4})$`)
)

// ParseClauseRef reads "#12.2".
func ParseClauseRef(s string) (c ClauseRef, ok bool) {
	m := clauseRef.FindStringSubmatch(s)
	if m == nil {
		return c, false
	}
	c.Issue, _ = strconv.Atoi(m[1])
	c.Position, _ = strconv.Atoi(m[2])
	return c, true
}

// Links returns the issues that a pull request names in lines like "Requirement: #12". A line can name several. Words
// after them are for people. A line in code or in a quote does not count, because it can be an example.
func Links(html string) (found []int) {
	seen, _ := lines(html)
	for _, l := range seen {
		if m := linkLine.FindStringSubmatch(l.text); m != nil && !l.code && !l.quote {
			found = append(found, read(m[1], parseIssue)...)
		}
	}
	slices.Sort(found)
	found = slices.Compact(found)
	return found[:min(len(found), maxRefs)]
}

func parseIssue(s string) (n int, ok bool) {
	m := issueRef.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ = strconv.Atoi(m[1])
	return n, true
}

// Replaced returns the clauses that an issue names in lines like "Supersedes: #12.2". It reports false if such a line
// has no number, or one that Pit does not read, or if there are too many. Otherwise the old clause would stay active and nobody
// would notice.
func Replaced(html string) (found []ClauseRef, ok bool) {
	seen, _ := lines(html)
	for _, l := range seen {
		if l.code || l.quote || !replaceWord.MatchString(l.text) {
			continue
		}
		var here []ClauseRef
		m := replaceLine.FindStringSubmatch(l.text)
		if m != nil {
			here = read(m[1], ParseClauseRef)
		}
		// The numbers can also be in the next line, below a heading, or without the sign #.
		empty := len(here) == 0 && (m != nil || strings.EqualFold(l.text, "supersedes"))
		if empty || len(here) < strings.Count(l.text, "#") {
			return nil, false
		}
		found = append(found, here...)
	}
	slices.SortFunc(found, func(a, b ClauseRef) int {
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Position, b.Position))
	})
	found = slices.Compact(found)
	return found, len(found) <= maxRefs
}

// read returns the numbers at the start of a text.
func read[T any](text string, parse func(string) (T, bool)) (found []T) {
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '\t' || r == ',' }) {
		ref, ok := parse(strings.TrimSuffix(word, "."))
		if !ok {
			break
		}
		found = append(found, ref)
	}
	return found
}
