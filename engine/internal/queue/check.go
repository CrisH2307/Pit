// Package queue decides which pull requests may be merged, and holds the commands for it.
package queue

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// facts are what an approver says yes to. A code stands for them.
type facts struct {
	domain.Head
	Requirements []int64  // the IDs of the requirements. A new text of an issue has a new one.
	Accept       []accept // what is missing or needs a second look
}

// accept is one thing that an approver accepts. Things with the same text appear in one line, with their names.
type accept struct{ Text, Name string }

// maxAccept leaves enough room in a comment for the rest. GitHub allows 65,536 characters.
const maxAccept = 20_000

// show returns one line for each text.
func show(list []accept) (lines []string) {
	for i, a := range list {
		if i > 0 && list[i-1].Text == a.Text {
			lines[len(lines)-1] += ", " + a.Name
			continue
		}
		lines = append(lines, strings.TrimSpace(a.Text+" "+a.Name))
	}
	return lines
}

func size(lines []string) (n int) {
	for _, l := range lines {
		n += len(l)
	}
	return n
}

// covers reports if a yes to these facts is still a yes to newer ones. Something that is not missing any more needs no
// new yes.
func (f facts) covers(now facts) bool {
	return f.Head == now.Head && slices.Equal(f.Requirements, now.Requirements) &&
		!slices.ContainsFunc(now.Accept, func(a accept) bool { return !slices.Contains(f.Accept, a) })
}

// check looks at everything at once, so that nobody has to try again and again. Missing must be repaired first, and an
// approver cannot accept it. Waiting ends without help. The texts can hold names of files, so they belong into a code block.
func check(c store.Candidate, q *policy.Queue) (f facts, missing, waiting []string) {
	f.Head = c.Head
	if c.Target == "" || c.BaseBranch != c.Target {
		missing = append(missing, "It goes into another branch than the target branch.")
	}
	if c.Draft {
		missing = append(missing, "It is a draft.")
	}
	switch {
	case c.Pull == nil:
		waiting = append(waiting, "Pit reads which files it changes.")
	case c.Pull.Fork:
		missing = append(missing, "Its commits are in a fork. Pit merges only branches of this repository.")
	default:
		if !c.Pull.Complete {
			f.Accept = append(f.Accept, accept{Text: "It changes so many files that GitHub does not list them all."})
		}
		for _, name := range c.Pull.Files {
			if protected(name, q.ProtectedFiles) {
				f.Accept = append(f.Accept, accept{"It changes these protected files:", printable(name)})
			}
		}
	}
	if c.Failed {
		f.Accept = append(f.Accept, accept{Text: "The tests of this commit failed before, or passed only at a second try."})
	}
	if len(c.Links) == 0 {
		f.Accept = append(f.Accept, accept{Text: "It names no requirement."})
	}
	for _, l := range c.Links {
		if problem := requirement(l); problem != "" {
			missing = append(missing, fmt.Sprintf("Requirement #%d %s", l.Issue, problem))
			continue
		}
		f.Requirements = append(f.Requirements, l.Requirement.ID)
		for _, w := range l.Warnings {
			if !w.Dismissed {
				missing = append(missing, fmt.Sprintf("Requirement #%d has the open warning W%d.", l.Issue, w.Number))
			}
		}
		if l.Comparison.Unsure {
			f.Accept = append(f.Accept, accept{Text: fmt.Sprintf("A part of the AI's answer about requirement #%d was not usable.", l.Issue)})
		}
		switch {
		case len(l.Comparison.Left) == 0:
		case l.Comparing:
			waiting = append(waiting, fmt.Sprintf("Pit compares requirement #%d with other requirements.", l.Issue))
		default:
			for _, o := range l.Comparison.Left {
				f.Accept = append(f.Accept, accept{fmt.Sprintf("Requirement #%d was not compared with these clauses:", l.Issue), o.String()})
			}
		}
	}
	slices.SortFunc(f.Accept, func(a, b accept) int { return cmp.Or(cmp.Compare(a.Text, b.Text), cmp.Compare(a.Name, b.Name)) }) // The order of a list from GitHub or from the database is no new fact.
	f.Accept = slices.Compact(f.Accept)
	return f, missing, waiting
}

// requirement says why nobody can merge with this requirement, or nothing.
func requirement(l store.Named) string {
	r := l.Requirement
	switch {
	case !l.Known:
		return "was not found."
	case r != nil && r.Active && len(r.Retired) == len(r.Clauses):
		return "is retired."
	case r != nil && r.Active:
		return ""
	case r == nil || !r.Approved:
		return "is not approved."
	case !l.SameText:
		return "has a new text that nobody approved."
	case l.Comparison.Requirement == nil: // Pit compares only open issues.
		return "belongs to a closed issue. Open it again until the pull request is merged."
	}
	return ""
}

// protected reports if a change of a file needs a reason. Upper and lower case are the same, because they are the same
// file on some computers.
func protected(name string, list []string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(append([]string{".github/"}, list...), func(p string) bool {
		p = strings.ToLower(p)
		switch {
		case strings.HasSuffix(p, "/"):
			return strings.HasPrefix(name, p)
		case strings.Contains(p, "/"):
			return name == p
		}
		return name == p || strings.HasSuffix(name, "/"+p)
	})
}

// printable shows a name so that nothing in it is hidden.
func printable(name string) string {
	quoted := strconv.QuoteToASCII(name)
	if quoted == `"`+name+`"` && !strings.Contains(name, " ") {
		return name
	}
	return quoted
}
