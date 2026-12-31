package domain

import (
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
)

// line is one line that a reader sees on GitHub.
type line struct {
	text  string
	level int  // of a heading. 0: not a heading
	item  int  // number of the outermost list item, counted over the whole text. 0: not in a list, or a quote
	depth int  // how many lists are around it
	first bool // the first line of its list item
	code  bool // in a code block
	quote bool
	note  bool   // It names a footnote.
	foot  bool   // It is a footnote.
	refs  string // addresses of pictures and links. A reader does not see them, but they are part of the text.
}

// ReadHTML checks that Pit understands a text that GitHub sent. The other functions leave out what comes after an
// error, so a text with an error must not become clauses.
func ReadHTML(html string) error {
	_, err := lines(html)
	return err
}

// lines reads the HTML that GitHub made out of the text of an issue or pull request. Pit does not read the Markdown
// itself, because it would need the same rules as GitHub. Any difference would let a person hide something.
func lines(html string) (found []line, err error) {
	html = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' || r == 0xFFFE || r == 0xFFFF {
			return -1 // The decoder would refuse it.
		}
		return r
	}, html)
	// The decoder closes a last <hr> or <img> only when something follows.
	d := xml.NewDecoder(strings.NewReader(html + "<p></p>"))
	d.Strict, d.AutoClose, d.Entity = false, noEnd, xml.HTMLEntity
	var (
		text, refs                  strings.Builder
		level, items, lists, quotes int
		pre, hidden                 int
		notes                       int // depth inside the footnotes at the end
		first, note, noteLink       bool
		item                        []int // the numbers of the open list items
	)
	end := func() {
		s := text.String()
		text.Reset()
		if pre == 0 {
			s = OneLine(s)
		} else {
			s = strings.TrimRight(see(s), " \t")
		}
		if s == "" {
			return
		}
		l := line{text: s, level: level, depth: lists, first: first, code: pre > 0, quote: quotes > 0, note: note, foot: notes > 0, refs: refs.String()}
		refs.Reset()
		note = false
		if len(item) > 0 {
			l.item = item[0]
		}
		first = false
		found = append(found, l)
	}
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			end()
			return found, nil
		}
		if err != nil {
			return found, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			name := t.Name.Local
			if hidden > 0 || name == "script" || name == "style" || name == "svg" ||
				attribute(t, "hidden") != nil || attribute(t, "data-footnote-backref") != nil || screenReader(t) {
				hidden++
				continue
			}
			if blocks[name] {
				end()
			}
			switch name {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				level = int(name[1] - '0')
			case "ul", "ol":
				lists++
			case "li":
				items++
				if len(item) == 0 && (quotes > 0 || notes > 0) {
					item = append(item, 0) // A quoted list is a quote, and footnotes are no list of the author.
				} else {
					item = append(item, items)
				}
				first = true
			case "blockquote":
				quotes++
			case "pre":
				pre++
			case "hr":
				text.WriteString("---")
				end()
			case "img":
				text.WriteString("[image")
				if alt := attribute(t, "alt"); alt != nil && *alt != "" {
					text.WriteString(": " + *alt)
				}
				text.WriteString("]")
				refs.WriteString(address(t, "data-canonical-src", "src") + " ")
			case "video":
				text.WriteString("[video]")
				refs.WriteString(address(t, "data-canonical-src", "src") + " ")
			case "source": // another picture, for example for a dark screen
				refs.WriteString(address(t, "data-canonical-src", "srcset", "src") + " ")
			case "a":
				if noteLink = attribute(t, "data-footnote-ref") != nil; noteLink {
					text.WriteString("[")
					note = true
				}
				refs.WriteString(address(t, "href") + " ")
			case "sup":
				text.WriteString("^(")
			case "sub":
				text.WriteString("_(")
			case "section":
				if notes > 0 || attribute(t, "data-footnotes") != nil {
					notes++
				}
			default:
				if pre == 0 {
					text.WriteString(marks[name])
				}
			}
		case xml.EndElement:
			name := t.Name.Local
			if hidden > 0 {
				hidden--
				continue
			}
			if blocks[name] {
				end()
			}
			switch name {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				level = 0
			case "ul", "ol":
				lists--
			case "li":
				item = item[:max(len(item)-1, 0)]
				first = false
			case "blockquote":
				quotes--
			case "pre":
				pre--
			case "td", "th":
				text.WriteString(" | ")
			case "a":
				if noteLink {
					text.WriteString("]")
				}
				noteLink = false
			case "sup", "sub":
				text.WriteString(")")
			case "section":
				notes = max(notes-1, 0)
			default:
				if pre == 0 {
					text.WriteString(marks[name])
				}
			}
		case xml.CharData:
			if hidden > 0 {
				continue
			}
			if pre == 0 {
				text.Write(t)
				continue
			}
			for i, s := range strings.Split(string(t), "\n") {
				if i > 0 {
					end()
				}
				text.WriteString(s)
			}
		}
	}
}

// noEnd are the elements without an end tag. The list of the decoder has only the older ones.
var noEnd = slices.Concat(xml.HTMLAutoClose, []string{"wbr", "source", "track", "embed"})

// address returns the first address that is there. Links inside the page do not count. The part after ? does not count
// for a picture and for a file in a private repository, because GitHub puts a new key there each time.
func address(t xml.StartElement, names ...string) string {
	for _, name := range names {
		a := attribute(t, name)
		if a == nil || strings.HasPrefix(*a, "#") {
			continue
		}
		short, _, _ := strings.Cut(*a, "?")
		if name == "src" || name == "srcset" || strings.HasPrefix(short, "https://private-user-images.githubusercontent.com/") {
			return short
		}
		return *a
	}
	return ""
}

// screenReader reports if GitHub shows an element only to screen readers, for example the heading "Footnotes". People
// cannot use this in an issue, because GitHub removes their classes.
func screenReader(t xml.StartElement) bool {
	class := attribute(t, "class")
	return class != nil && slices.Contains(strings.Fields(*class), "sr-only")
}

// blocks start a new line.
var blocks = map[string]bool{
	"p": true, "div": true, "br": true, "hr": true, "pre": true, "blockquote": true, "ul": true, "ol": true, "li": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "table": true, "tr": true, "section": true,
	"details": true, "summary": true, "dl": true, "dt": true, "dd": true,
}

// marks show a style that changes the meaning.
var marks = map[string]string{"code": "`", "tt": "`", "del": "~~", "s": "~~", "strike": "~~"}

func attribute(t xml.StartElement, name string) *string {
	i := slices.IndexFunc(t.Attr, func(a xml.Attr) bool { return a.Name.Local == name })
	if i < 0 {
		return nil
	}
	return &t.Attr[i].Value
}

// OneLine removes line breaks and all characters that a reader cannot see.
func OneLine(s string) string { return strings.Join(strings.Fields(see(s)), " ") }

// see removes characters without a picture. Line breaks and other spaces become a normal space.
func see(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), slices.Contains(empty, r):
			return -1
		}
		return r
	}, s)
}

// empty holds letters and symbols that look like a space or like nothing.
var empty = []rune{0x034F, 0x115F, 0x1160, 0x2800, 0x3164, 0xFFA0}
