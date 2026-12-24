package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode"
)

// Limits for one issue. A bigger one should be split.
const (
	MaxTextLength   = 20_000 // characters
	MaxClauses      = 20
	MaxClauseLength = 300 // characters
)

// Fields are the parts of a complete requirement.
var Fields = []string{"actor", "trigger", "outcome", "limits", "example"}

type line struct {
	text string
	code bool // inside a code block, or its first or last line
}

var fence = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// visible returns the lines that a reader sees on GitHub. It leaves out HTML comments, because nobody should
// approve something that they cannot see.
func visible(body string) (lines []line) {
	rest := strings.ReplaceAll(body, "\r\n", "\n")
	open := "" // the fence of the current code block
	for rest != "" {
		text, _, _ := strings.Cut(rest, "\n")
		if open == "" {
			for {
				start := strings.Index(text, "<!--")
				if start < 0 {
					break
				}
				length := strings.Index(rest[start+2:], "-->")
				if length < 0 {
					if strings.TrimSpace(text[:start]) == "" {
						return lines // GitHub hides everything after it.
					}
					break // In the middle of a line, GitHub shows it as normal text.
				}
				rest = rest[:start] + rest[start+2+length+3:]
				text, _, _ = strings.Cut(rest, "\n")
			}
		}
		rest = rest[min(len(text)+1, len(rest)):]

		mark := ""
		if m := fence.FindStringSubmatch(text); m != nil {
			mark = m[1]
		}
		lines = append(lines, line{text, open != "" || mark != ""})
		switch {
		case open == "":
			open = mark
		case strings.HasPrefix(mark, open) && strings.Trim(text, " \t"+open[:1]) == "":
			open = ""
		}
	}
	return lines
}

var ticked = regexp.MustCompile(`^([\s>]*(?:[-*+]|\d{1,9}[.)])\s+)\[[xX]\]`)

// IssueText is the part of an issue that a requirement comes from. A ticked box does not change it.
func IssueText(title, body string) string {
	var b strings.Builder
	b.WriteString(title)
	b.WriteString("\n")
	for _, l := range visible(body) {
		if !l.code {
			l.text = ticked.ReplaceAllString(l.text, "$1[ ]")
		}
		b.WriteString("\n" + strings.TrimRight(l.text, " \t"))
	}
	return strings.TrimSpace(b.String())
}

// Hash is a short name for a text.
func Hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

var (
	heading  = regexp.MustCompile(`^ {0,3}(#{1,6})(?:\s+(.*?))?(?:\s+#+)?\s*$`)
	listItem = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d{1,9}[.)])\s+(?:\[[ xX]\]\s+)?(.*)$`)
)

// OwnClauses returns the list below a heading "Requirements". With it, people write the clauses themselves.
func OwnClauses(body string) (clauses []string) {
	level := 0     // of the heading "Requirements". 0: outside.
	open := false  // The last clause can still go on.
	blank := false // The line before was empty.
	for _, l := range visible(body) {
		if l.code {
			continue
		}
		if m := heading.FindStringSubmatch(l.text); m != nil {
			open = false
			if strings.EqualFold(strings.TrimRight(m[2], ": "), "requirements") {
				level = len(m[1])
			} else if len(m[1]) <= level {
				level = 0
			}
			continue
		}
		if level == 0 {
			continue
		}
		text := strings.TrimSpace(l.text)
		if m := listItem.FindStringSubmatch(l.text); m != nil {
			clauses = append(clauses, m[1])
			open = true
		} else if text != "" {
			// More text belongs to the clause if it follows directly or is indented.
			open = open && (!blank || l.text[0] == ' ' || l.text[0] == '\t')
			if open {
				clauses[len(clauses)-1] += " " + text
			}
		}
		blank = text == ""
	}
	kept := clauses[:0]
	for _, c := range clauses {
		if c = OneLine(c); c != "" {
			kept = append(kept, c)
		}
	}
	return kept
}

// OneLine removes line breaks and all characters that a reader cannot see.
func OneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
