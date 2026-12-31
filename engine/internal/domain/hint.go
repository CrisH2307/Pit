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
	Why   string // ends a sentence with "because"
	Line  string // the line with the mistake, or empty
	Fixed []Line // what probably belongs below the heading "Requirements", or empty
	Lost  bool   // Fixed misses the address of a link or a picture.
}

// Line is one line of a corrected list.
type Line struct {
	Text  string
	Depth int  // 0: a normal text
	First bool // It starts a list item.
}

const maxFixed = 10_000 // characters. A comment on GitHub has a limit too.

// The kinds of headings that start a list of requirements.
const (
	noHeading = iota
	criteria  // "Acceptance Criteria" counts only in an issue without the other one.
	requirements
)

var (
	joined   = regexp.MustCompile(`\s*[,/&+]\s*|\s+and\s+`)
	headings = map[string]int{"requirement": requirements, "requirements": requirements,
		"acceptance criterion": criteria, "acceptance criteria": criteria}
	// A list item that is not one for GitHub, for example because the space is missing.
	badItem = regexp.MustCompile(`^(?:[-*+•‣◦▪●·\x{2013}]|\d{1,3}[.)])\s*([^\s\d].*)$`)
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
	text = strings.TrimLeftFunc(strings.ToLower(text), func(r rune) bool { return unicode.IsDigit(r) || around(r) })
	return joined.Split(strings.TrimRightFunc(text, around), -1)
}

func around(r rune) bool {
	return unicode.In(r, unicode.Zs, unicode.So, unicode.Sk, unicode.Mn) || strings.ContainsRune("()[].:*_`-", r)
}

// almostHeading also accepts a sign # and small typing errors.
func almostHeading(text string) bool {
	for _, part := range parts(strings.TrimLeft(text, "# ")) {
		if !slices.ContainsFunc([]string{"requirement", "requirements", "acceptance criterion", "acceptance criteria"},
			func(name string) bool {
				// Without the q, it can be the word "retirement".
				return near(part, name) && strings.Contains(part, "q") == strings.Contains(name, "q")
			}) {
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

// FindHint looks for a mistake in the form of an issue. It returns nil if there is a list of requirements, or if it
// sees no mistake.
func FindHint(html string) *Hint {
	found, err := lines(html)
	if own, _ := OwnClauses(html); err != nil || len(own) > 0 {
		return nil
	}
	if i := slices.IndexFunc(found, func(l line) bool { return l.foot }); i >= 0 {
		found = found[:i]
	}
	if i := slices.IndexFunc(found, func(l line) bool { return l.isHeading() && headingKind(l.text) == topKind(found) }); i >= 0 {
		h := &Hint{Why: "there is no list below the heading `Requirements`"}
		if headingKind(found[i].text) == criteria {
			h.Why = "there is no list below the heading `Acceptance Criteria`"
		}
		h.fix(found[i], found[i+1:])
		return h
	}
	for i, l := range found {
		if !almostHeading(l.text) {
			continue
		}
		h := &Hint{Line: l.text}
		switch {
		case l.isHeading():
			h.Why = "one heading is only almost `Requirements`"
		case l.code:
			h.Why = "the heading `Requirements` is inside a code block"
		case l.quote:
			h.Why = "the heading `Requirements` is inside a quote"
		case strings.HasPrefix(l.text, "#"):
			h.Why = "a space is missing between `#` and the heading `Requirements`"
		default:
			h.Why = "the line `Requirements` is not a heading"
		}
		h.fix(l, found[i+1:])
		return h
	}
	return nil
}

func (l line) isHeading() bool { return l.level > 0 && l.item == 0 && !l.quote }

// topKind is the kind of heading that counts in this issue.
func topKind(found []line) int {
	kind := noHeading
	for _, l := range found {
		if l.isHeading() && !l.foot {
			kind = max(kind, headingKind(l.text))
		}
	}
	if kind == noHeading {
		return -1 // No heading is of this kind.
	}
	return kind
}

// fix makes a list out of the lines below a heading. If only some of them look like a list, the text after these is
// left out, because it is probably about something else.
func (h *Hint) fix(head line, below []line) {
	type read struct {
		Line
		item bool
	}
	var all []read
	size, items := 0, false
	for _, l := range below {
		if l.text == "---" || l.isHeading() && (head.level == 0 || l.level <= head.level) || head.quote && !l.quote {
			break
		}
		text := strings.Trim(l.text, "| ") // A row of a table ends with this sign.
		if l.code && strings.HasPrefix(text, "#") {
			break // the next heading in the same code block
		}
		if text == "" {
			continue
		}
		r := read{Line: Line{Text: text, Depth: max(l.depth-head.depth, 1), First: true}}
		if l.depth > head.depth {
			r.First, r.item = l.first, true
		} else if m := badItem.FindStringSubmatch(text); m != nil {
			r.Text, r.item = m[1], true
		} else if strings.HasSuffix(text, ":") || replaceWord.MatchString(text) {
			r.Depth, r.First = 0, false // As a clause, "Never do this:" would change what the next ones mean.
		}
		if items && !r.item {
			break
		}
		items = items || r.item
		if size += utf8.RuneCountInString(text); size > maxFixed {
			h.Fixed, h.Lost = nil, false
			return
		}
		all = append(all, r)
		h.Lost = h.Lost || strings.TrimSpace(l.refs) != ""
	}
	for _, r := range all {
		if items && !r.item {
			r.Depth, r.First = 0, false // the introduction of the list
		}
		h.Fixed = append(h.Fixed, r.Line)
	}
	if !slices.ContainsFunc(h.Fixed, func(l Line) bool { return l.First }) {
		h.Fixed, h.Lost = nil, false
	}
}
