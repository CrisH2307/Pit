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

// Links returns the issues that a pull request names in lines like "Requirement: #12".
func Links(html string) []int {
	return refs(html, linkLine, func(s string) (n int, ok bool) {
		m := issueRef.FindStringSubmatch(s)
		if m == nil {
			return 0, false
		}
		n, _ = strconv.Atoi(m[1])
		return n, true
	}, cmp.Compare)
}

// Replaced returns the clauses that an issue names in lines like "Supersedes: #12.2".
func Replaced(html string) []ClauseRef {
	return refs(html, replaceLine, ParseClauseRef, func(a, b ClauseRef) int {
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Position, b.Position))
	})
}

// refs reads the visible lines of one kind. A line can name several things. Words after them are for people.
// It leaves out code and quotes, because an example must not count.
func refs[T comparable](html string, line *regexp.Regexp, parse func(string) (T, bool), order func(a, b T) int) (found []T) {
	seen, _ := lines(html)
	for _, l := range seen {
		m := line.FindStringSubmatch(l.text)
		if l.code || l.quote || m == nil {
			continue
		}
		for _, word := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ' ' || r == '\t' || r == ',' }) {
			ref, ok := parse(strings.TrimSuffix(word, "."))
			if !ok {
				break
			}
			found = append(found, ref)
		}
	}
	slices.SortFunc(found, order)
	found = slices.Compact(found)
	return found[:min(len(found), maxRefs)]
}
