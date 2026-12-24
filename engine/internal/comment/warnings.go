package comment

import (
	"fmt"
	"strings"

	"github.com/CrisH2307/Pit/engine/internal/store"
)

const (
	maxWarnings = 10
	maxLeft     = 20
)

// warnings shows the possible clashes and how far Pit has compared. It never says that all is well, because the AI can
// miss a clash.
func warnings(v View) string {
	var open, earlier []store.Warning
	for _, w := range v.Warnings {
		if w.Mine.Position == 0 {
			earlier = append(earlier, w)
		} else {
			open = append(open, w)
		}
	}
	var b strings.Builder
	for _, w := range open[:min(len(open), maxWarnings)] {
		fmt.Fprintf(&b, "\n\n**Warning W%d:** %s may clash with %s\n\n%s", w.Number, "`"+w.Mine.String()+"`", "`"+w.Other.String()+"`",
			fenced(wrap(w.Mine.String()+"  ", w.Text)+wrap(w.Other.String()+"  ", w.Other.Text)+"\n"+wrap("Why (written by AI): ", w.Why)))
	}
	if n := len(open) - maxWarnings; n > 0 {
		fmt.Fprintf(&b, "\n\nThere are %d more warnings. They appear here when others are solved.", n)
	}
	if len(open) > 0 {
		b.WriteString("\n\nTo solve a warning, change one of the two issues. An active clause changes only through another issue with a line like `Supersedes: #1.2`.")
	}
	c := v.Comparison
	for i, w := range earlier {
		if i == maxWarnings {
			fmt.Fprintf(&b, "\n\n%d more warnings were open on the earlier text.", len(earlier)-i)
			break
		}
		fmt.Fprintf(&b, "\n\n**W%d** was open on the earlier text, because of %s", w.Number, "`"+w.Other.String()+"`")
		if c.Requirement != nil && len(c.Left) == 0 {
			b.WriteString(", and was not found again")
		}
		b.WriteString(". Check it before you approve.")
	}
	b.WriteString(compared(c))
	return b.String()
}

// compared says what was compared and what was not.
func compared(c store.Comparison) string {
	if c.Requirement == nil {
		return ""
	}
	if c.Done == 0 && len(c.Left) == 0 {
		return "\n\nNo other issue has an active or approved clause, so there was nothing to compare."
	}
	text := "\n\n"
	if c.Done > 0 {
		text += fmt.Sprintf("Compared with %s. The AI can miss a clash.", count(c.Done))
		if c.Unsure {
			text += " A part of its answer was not usable or had no room for more, so check the clauses yourself too."
		}
		if len(c.Left) == 0 {
			return text
		}
		text += " "
	}
	why := "Pit compares them now"
	if c.Reason != "" {
		why = "because " + c.Reason
	}
	var names []string
	for _, o := range c.Left[:min(len(c.Left), maxLeft)] {
		names = append(names, "`"+o.String()+"`")
	}
	list := strings.Join(names, ", ")
	if n := len(c.Left) - maxLeft; n > 0 {
		list += fmt.Sprintf(" and %d more", n)
	}
	return text + fmt.Sprintf("**Not compared** with %s: %s.", list, why)
}

func count(n int) string {
	if n == 1 {
		return "1 active or approved clause"
	}
	return fmt.Sprintf("%d active or approved clauses", n)
}
