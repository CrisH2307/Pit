package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Hint says why Pit found no list of requirements in an issue, although somebody probably wrote one. It is a guess,
// so it never becomes a draft.
type Hint struct {
	Why  string // ends a sentence with "because"
	Line string // the line with the mistake, or empty
	Do   string // what repairs it, or empty
	// Rules are a corrected list, if Pit understood every line. Otherwise a copy of it would lose something.
	Rules []string
}

// The kinds of headings that start a list of requirements.
const (
	noHeading = iota
	criteria  // "Acceptance Criteria" counts only in an issue without the other one.
	requirements
)

const maxHeading = 100 // bytes. A longer line is not one of these headings.

var (
	joined   = regexp.MustCompile(`\s*[,/&+]\s*|\s+and\s+`)
	headings = map[string]int{"requirement": requirements, "requirements": requirements,
		"acceptance criterion": criteria, "acceptance criteria": criteria}
	// A line that is no list item on GitHub, because the space is missing or the sign is another one. It does not
	// accept "1.x clients" or "-v prints", where the sign belongs to the text.
	badItem = regexp.MustCompile(`^([-*+•‣◦▪●·\x{2013}]|\d{1,3}[.)])\s*((?:\p{Lu}|\p{L}{2}).*)$`)
)

// headingKind reads the words of a heading. A number, an emoji or a style around them changes nothing.
func headingKind(text string) (kind int) {
	for _, part := range parts(text) {
		k := headings[part]
		if k == noHeading {
			return noHeading
		}
		kind = max(kind, k)
	}
	return kind
}

func parts(text string) []string {
	if len(text) > maxHeading {
		return []string{""}
	}
	text = strings.TrimLeftFunc(strings.ToLower(text), func(r rune) bool { return unicode.IsDigit(r) || around(r) })
	return joined.Split(strings.TrimRightFunc(text, around), -1)
}

func around(r rune) bool {
	return unicode.In(r, unicode.Zs, unicode.So, unicode.Sk, unicode.Mn) || strings.ContainsRune("()[].:*_`-", r)
}

// almostHeading also accepts a sign # and small typing errors.
func almostHeading(text string) bool {
	if len(text) > maxHeading {
		return false
	}
	for _, part := range parts(strings.TrimLeft(text, "# ")) {
		found := false
		for name := range headings {
			// Without the q, it can be the word "retirement". With a number, it is the title of one requirement.
			found = found || near(part, name) && strings.Contains(part, "q") == strings.Contains(name, "q") &&
				!strings.ContainsAny(part, "0123456789")
		}
		if !found {
			return false
		}
	}
	return true
}

// near reports if at most two letters are wrong, missing or too many.
func near(a, b string) bool {
	const most = 2
	if d := len(a) - len(b); d > most || d < -most {
		return false
	}
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		corner := row[0]
		row[0]++
		for j := range len(b) {
			change := corner
			if a[i] != b[j] {
				change++
			}
			corner = row[j+1]
			row[j+1] = min(row[j+1]+1, row[j]+1, change)
		}
	}
	return row[len(b)] <= most
}

func (l line) isHeading() bool { return l.level > 0 && l.item == 0 && !l.quote }

// topKind is the kind of heading that counts in this issue.
func topKind(found []line) (kind int) {
	for _, l := range found {
		if l.isHeading() && !l.foot {
			kind = max(kind, headingKind(l.text))
		}
	}
	return kind
}

// FindHint looks for a mistake in the form of an issue. It returns nil if there is a list of requirements, or if it
// sees no mistake.
func FindHint(html string) *Hint {
	found, err := lines(html)
	own := ReadList(html)
	if err != nil || len(own.Clauses) > 0 {
		return nil
	}
	if i := slices.IndexFunc(found, func(l line) bool { return l.foot }); i >= 0 {
		found = found[:i]
	}
	if own.Ignored {
		return &Hint{Why: "the list is below `Acceptance Criteria`, but if there is a heading `Requirements` too, only that one counts",
			Do: "Move the list below the heading `Requirements`."}
	}
	if kind := topKind(found); kind != noHeading {
		i := slices.IndexFunc(found, func(l line) bool { return l.isHeading() && headingKind(l.text) == kind })
		h := &Hint{Why: "there is no list below the heading `Requirements`"}
		if kind == criteria {
			h.Why = "there is no list below the heading `Acceptance Criteria`"
		}
		h.correct(below(found, i))
		return h
	}
	for i, l := range found {
		// A list item is probably one of several topics, and code can have a setting with this name.
		if l.depth > 0 && !l.quote && !l.code || l.code && !strings.HasPrefix(l.text, "#") || !almostHeading(l.text) {
			continue
		}
		h := &Hint{Line: l.text}
		switch {
		case l.code:
			h.Why = "the heading `Requirements` is inside a code block"
			h.Do = "Delete the lines with three backticks around it, or the spaces at the start of the line."
			return h
		case l.quote:
			h.Why = "the heading `Requirements` is inside a quote"
			h.Do = "Delete the sign `>` at the start of the lines."
			return h
		case l.isHeading():
			h.Why = "a heading looks like `Requirements`, but has a typing error"
		case strings.HasPrefix(l.text, "#"):
			h.Why = "a space is missing between `#` and the heading `Requirements`"
		default:
			h.Why = "the line `Requirements` is not a heading"
		}
		if slices.ContainsFunc(below(found, i), func(l line) bool { return l.item != 0 }) {
			h.Do = "Write `## Requirements` instead of this line."
		} else {
			h.correct(below(found, i))
		}
		return h
	}
	return nil
}

// below returns the lines that belong to the heading, or to the line that should be one.
func below(found []line, i int) []line {
	rest := found[i+1:]
	if end := slices.IndexFunc(rest, func(l line) bool {
		return l.isHeading() && (l.level <= found[i].level || found[i].level == 0)
	}); end >= 0 {
		return rest[:end]
	}
	return rest
}

// correct makes a list out of lines that are none on GitHub. Either all of them have the same sign, or none has one.
func (h *Hint) correct(found []line) {
	var rules []string
	sign := ""
	for _, l := range found {
		// A line such as "Never do this:" changes what the next ones mean. The others are smaller headings, tables,
		// links and more that this text would not show.
		if l.level > 0 || l.depth > 0 || l.quote || l.code || l.text == "---" || strings.TrimSpace(l.refs) != "" ||
			strings.HasSuffix(l.text, ":") || strings.HasSuffix(l.text, "|") || replaceWord.MatchString(l.text) {
			return
		}
		mark, text := "none", l.text
		if m := badItem.FindStringSubmatch(text); m != nil {
			mark, text = strings.TrimLeft(m[1], "0123456789"), m[2]
		}
		if sign != "" && sign != mark || len(rules) == MaxClauses || utf8.RuneCountInString(text) > MaxClauseLength {
			return
		}
		sign, rules = mark, append(rules, text)
	}
	h.Rules = rules
}
