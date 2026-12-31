package comment

import (
	"fmt"
	"strings"

	"github.com/CrisH2307/Pit/engine/internal/store"
)

const (
	maxWarnings = 10
	maxNames    = 20
)

// warnings shows the possible clashes and how far Pit has compared. It never says that all is well, because the AI can
// miss a clash.
func warnings(v View) string {
	var open, earlier []store.Warning
	var dismissed []string
	for _, w := range v.Warnings {
		switch {
		case w.Dismissed:
			dismissed = append(dismissed, fmt.Sprintf("W%d", w.Number))
		case w.Mine.Position == 0:
			earlier = append(earlier, w)
		default:
			open = append(open, w)
		}
	}
	var b strings.Builder
	for _, w := range open[:min(len(open), maxWarnings)] {
		fmt.Fprintf(&b, "\n\n**Warning W%d:** %s may clash with %s\n\n%s", w.Number, "`"+w.Mine.String()+"`", "`"+w.Other.String()+"`",
			fenced(wrap(w.Mine.String()+"  ", w.Text)+wrap(w.Other.String()+"  ", w.Other.Text)+"\n"+wrap("Why (written by AI): ", w.Why)))
	}
	if len(open) > maxWarnings {
		var more []string
		for _, w := range open[maxWarnings:] {
			more = append(more, fmt.Sprintf("W%d", w.Number))
		}
		b.WriteString("\n\nMore warnings: " + cut(more) + ". Their text appears here when others are solved.")
	}
	if len(open) > 0 {
		b.WriteString("\n\nTo solve a warning, change one of the two issues. An active clause changes only through another issue with a line like `Supersedes: #1.2`. If it is no problem, an approver writes `/pit dismiss W4 <reason>` with the number of the warning.")
	}
	c := v.Comparison
	for i, w := range earlier {
		if i == maxWarnings {
			fmt.Fprintf(&b, "\n\n%d more warnings were open on an earlier text.", len(earlier)-i)
			break
		}
		fmt.Fprintf(&b, "\n\n**W%d** was open on an earlier text", w.Number)
		if c.Requirement != nil && len(c.Left) == 0 {
			b.WriteString(", and was not found again")
		}
		b.WriteString(". Check it before you approve, or dismiss it.\n\n" + fenced(wrap("Earlier text: ", w.Text)+wrap(w.Other.String()+": ", w.Other.Text)))
	}
	if len(dismissed) > 0 {
		b.WriteString("\n\nDismissed by an approver: " + cut(dismissed) + ".")
	}
	if current(v) {
		b.WriteString(compared(c))
	}
	return b.String()
}

// compared says what was compared and what was not.
func compared(c store.Comparison) string {
	if c.Requirement == nil {
		return ""
	}
	if c.Requirement.Active && c.Reason == "" && !c.Waiting {
		c.Left = nil // The other issue says it. Pit does not write a new comment here for each new clause of the repository.
	}
	if c.Requirement.Active && c.Done == 0 && len(c.Left) == 0 {
		return "" // Pit does not write a new comment here when this changes.
	}
	if c.Done == 0 && len(c.Left) == 0 {
		return "\n\nThere is no other active or approved clause to compare with."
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
	var names []string
	for _, o := range c.Left {
		names = append(names, "`"+o.String()+"`")
	}
	list := cut(names)
	if c.Reason == "" {
		return text + "**Not compared yet** with " + list + "."
	}
	return text + fmt.Sprintf("**Not compared** with %s, because %s.", list, c.Reason)
}

// cut returns a list for a sentence.
func cut(names []string) string {
	list := strings.Join(names[:min(len(names), maxNames)], ", ")
	if n := len(names) - maxNames; n > 0 {
		list += fmt.Sprintf(" and %d more", n)
	}
	return list
}

func count(n int) string {
	if n == 1 {
		return "1 active or approved clause"
	}
	return fmt.Sprintf("%d active or approved clauses", n)
}
