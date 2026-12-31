package githubtest

import (
	"html"
	"regexp"
	"strings"
)

var (
	hidden  = regexp.MustCompile(`(?s)<!--.*?-->`)
	box     = regexp.MustCompile(`^\[[ xX]\] `)
	inlined = regexp.MustCompile("`([^`]+)`")
)

// HTML is a small copy of what GitHub makes out of Markdown: headings, flat lists, quotes, code and comments.
// The real rules have their own test data in the package domain.
func HTML(markdown string) string {
	var b strings.Builder
	open := "" // the open element
	to := func(name string) {
		if open == name {
			return
		}
		if open != "" {
			b.WriteString("</" + open + ">\n")
		}
		if open = name; open != "" {
			b.WriteString("<" + open + ">")
		}
	}
	inline := func(s string) string { return inlined.ReplaceAllString(html.EscapeString(s), "<code>$1</code>") }
	for l := range strings.Lines(hidden.ReplaceAllString(markdown, "")) {
		l = strings.TrimRight(l, "\r\n")
		text := strings.TrimSpace(l)
		mark, rest, _ := strings.Cut(text, " ")
		switch {
		case text == "```" && open == "pre":
			to("")
		case open == "pre":
			b.WriteString(html.EscapeString(l) + "\n")
		case text == "```":
			to("pre")
		case text == "":
			to("")
		case mark == ">":
			to("blockquote")
			b.WriteString("<p>" + inline(rest) + "</p>")
		case strings.Trim(mark, "#") == "" && len(mark) <= 6:
			to("")
			name := "h" + string(rune('0'+len(mark)))
			b.WriteString("<" + name + ">" + inline(rest) + "</" + name + ">\n")
		case mark == "-":
			to("ul")
			if box.MatchString(rest) {
				rest = rest[4:]
				b.WriteString(`<li><input type="checkbox" disabled=""> ` + inline(rest) + "</li>\n")
			} else {
				b.WriteString("<li>" + inline(rest) + "</li>\n")
			}
		case open == "p":
			b.WriteString("<br>\n" + inline(text))
		default:
			to("p")
			b.WriteString(inline(text))
		}
	}
	to("")
	return b.String()
}
