package comment

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/queue"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// View is everything that a comment shows.
type View struct {
	store.Snapshot
	Answer      string // to the last command, or empty
	Requirement *store.Requirement
	Links       []store.Link // what a pull request names
	Comparison  store.Comparison
	Warnings    []store.Warning
	Queue       *queue.State    // nil if there is no queue or if the pull request is not open
	Proposal    *store.Proposal // the rules that an approver asked for, or nil
	Drafting    bool            // Pit reads this issue. Otherwise its text is older than Pit's first scan.
}

func load(ctx context.Context, db *store.Store, workItemID int64, rules *policy.Queue) (v View, err error) {
	if rules != nil {
		if err := db.Locked(ctx, func(tx pgx.Tx) (err error) {
			v.Queue, err = queue.Look(ctx, tx, workItemID, rules)
			return err
		}); err != nil {
			return v, err
		}
	}
	if v.Snapshot, err = db.Snapshot(ctx, workItemID); err != nil {
		return v, err
	}
	if v.Answer, err = db.LastAnswer(ctx, workItemID); err != nil {
		return v, err
	}
	if v.IsPR {
		if v.Queue != nil && v.Queue.Item != v.Item {
			// There is a new commit since this look. The code must not appear next to it. Another comment follows.
			v.Queue = nil
		}
		v.Links, err = db.Links(ctx, workItemID)
		return v, err
	}
	if v.Requirement, v.Drafting, err = db.Requirement(ctx, workItemID); err != nil {
		return v, err
	}
	if v.Comparison, err = db.Comparison(ctx, workItemID); err != nil {
		return v, err
	}
	if v.Proposal, err = db.Proposal(ctx, workItemID); err != nil {
		return v, err
	}
	v.Warnings, err = db.Warnings(ctx, workItemID)
	return v, err
}

// Text is the whole comment. Text from people or from the AI appears only inside a code block, where GitHub makes
// no mentions and no links.
func Text(v View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- pit item=%d revision=%d -->\n", v.Number, v.Seq)
	head := ""
	if v.IsPR {
		q := queued(v.Queue)
		b.WriteString(pull(v, 2*maxRules-len(q)) + q)
		if v.HeadSHA != "" {
			head = fmt.Sprintf(", head `%.7s`", v.HeadSHA)
		}
	} else {
		text, next := issue(v)
		b.WriteString(text + warnings(v) + next + proposal(v))
	}
	fmt.Fprintf(&b, "\n\nRevision %d, %s%s", v.Seq, v.State, head)
	if v.Answer != "" {
		b.WriteString("\n\nLast command: " + v.Answer)
	}
	return b.String()
}

const byHand = "You can write the clauses yourself. Put a list like this into the text of the issue:\n\n" +
	"```\n## Requirements\n\n- Write one rule on each line.\n- Start each line with a minus sign and a space.\n```"

// help says how to get a draft without an AI. If Pit sees a mistake, it says how to repair it.
func help(v View) string {
	if len(domain.OwnClauses(v.HTML)) > 0 {
		return "Edit the list in the issue, and Pit reads it again."
	}
	h := domain.FindHint(v.HTML)
	if h == nil {
		return byHand
	}
	text := ""
	if v.Requirement.Reason != h.Why {
		text = "Pit cannot read the clauses in the text itself, because " + h.Why + ".\n\n"
	}
	if h.Line != "" {
		text += "This is the line with the mistake:\n\n" + fenced(h.Line+"\n") + "\n\n"
	}
	switch {
	case h.Do != "":
		return text + h.Do
	case len(h.Rules) == 0:
		return text + byHand
	}
	list := "## Requirements\n\n"
	for _, one := range h.Rules {
		list += "- " + escape(one) + "\n"
	}
	return text + "If these are your rules, replace that part of the issue with this text. " +
		"Check it first, because Pit guessed where each rule starts and removed signs such as `-` before it.\n\n" + fenced(list)
}

// current reports if Pit has read the current text of the issue, or if that text does not matter any more.
func current(v View) bool {
	r := v.Requirement
	return r != nil && (r.Active || r.TextHash == domain.TextHash(v.Title, v.HTML))
}

// issue returns the text about the clauses, and the text that comes after the warnings.
func issue(v View) (text, next string) {
	r := v.Requirement
	switch {
	case r != nil && r.Active:
		text = fmt.Sprintf("**Pit: ACTIVE** requirement #%d\n\n%s\n\nThese clauses count now", v.Number, block(v.Number, r))
		if len(r.Retired) == len(r.Clauses) {
			text = fmt.Sprintf("**Pit: RETIRED** requirement #%d\n\n%s\n\nNo clause counts any more", v.Number, block(v.Number, r))
		}
		text += ". An edit of this issue does not change them."
		if len(r.Retired) < len(r.Clauses) {
			text += " To change one, open a new issue with a line like `Supersedes: #" + strconv.Itoa(v.Number) + ".1`."
		}
		return text, ""
	case !v.Drafting:
		return "**Pit** has not read this issue yet. It reads the issue after the next edit, or when it is opened again.", ""
	case !current(v):
		return "**Pit: Rechecking.** The text is new or has changed.", ""
	case r.Reason != "" && r.Again:
		when := "later"
		if v.State != domain.Open {
			when = "when the issue is open again"
		}
		return fmt.Sprintf("**Pit: Not analysed**, because %s. Pit tries again %s.\n\n%s", r.Reason, when, help(v)), ""
	case r.Reason != "":
		return fmt.Sprintf("**Pit: Not analysed**, because %s. Pit reads the issue again after the next edit, or when it is opened again.\n\n%s", r.Reason, help(v)), ""
	}
	if r.Approved {
		return fmt.Sprintf("**Pit: APPROVED** requirement #%d\n\n%s", v.Number, block(v.Number, r)), fmt.Sprintf("\n\n"+
			"Next: the clauses become active when a pull request with the line `Requirement: #%d` is merged into the target branch. "+
			"If the text of this issue changes before that, it needs a new approval. "+
			"If this already works today, an approver writes `/pit approve %s baseline`, and the clauses count now.", v.Number, r.Code)
	}
	note := ""
	if own := domain.ReadList(v.HTML); !r.ByAI && slices.Equal(own.Clauses, r.Clauses) {
		note = listNotes(v.Number, own)
	}
	return fmt.Sprintf("**Pit: DRAFT** of requirement #%d\n\n%s%s\n\n%s", v.Number, block(v.Number, r), note, confidence(r)), fmt.Sprintf("\n\n"+
		"Next: an approver copies one of these commands into a new comment.\n\n"+
		"- If this is not built yet: `/pit approve %s`. The rules count after the linked pull request is merged.\n"+
		"- If this already works today: `/pit approve %s baseline`. The rules count now.", r.Code, r.Code)
}

// listNotes says what an approver must check in a list that a person wrote.
func listNotes(number int, own domain.List) (text string) {
	if own.More {
		text += "\n\nThere is other text below the heading of the list or in a footnote. Only the list counts, so check if a clause needs that text."
	}
	if own.Ignored {
		text += "\n\nThe list below `Acceptance Criteria` does not count, because there is a heading `Requirements` too."
	}
	if len(own.Long) > 0 {
		var names []string
		for _, n := range own.Long {
			names = append(names, fmt.Sprintf("`#%d.%d`", number, n))
		}
		text += "\n\n**Check this first.** More than one line in the issue became one clause: " + strings.Join(names, ", ") +
			". If these lines are several rules, start each one with a minus sign and a space, and with no spaces before the minus sign."
	}
	return text
}

// proposal shows the rules that the AI found for /pit baseline, until the issue has a list of its own.
func proposal(v View) string {
	p, r := v.Proposal, v.Requirement
	if p == nil || v.State != domain.Open || len(domain.OwnClauses(v.HTML)) > 0 || r != nil && (r.Approved || r.Active) {
		return ""
	}
	switch {
	case !p.Done && p.Reason == "":
		return "\n\n**Proposed rules:** Pit is reading the README and the closed issues of approvers."
	case !p.Done:
		return fmt.Sprintf("\n\n**Proposed rules:** none yet, because %s. Pit tries again later.", p.Reason)
	case p.Reason != "":
		return fmt.Sprintf("\n\n**Proposed rules:** none, because %s. An approver can write `/pit baseline` again.", p.Reason)
	}
	list, from := "## Requirements\n\n", ""
	for i, one := range p.Rules {
		number := fmt.Sprintf("%d. ", i+1)
		list += number + escape(one.Text) + "\n"
		from += wrap(number+one.Source+": ", one.Quote)
	}
	return fmt.Sprintf("\n\n**Proposed rules.** The AI found these rules. They can be wrong, and they do not count yet. "+
		"Copy the good ones with the heading into the text of this issue, and change them if needed. "+
		"Pit then shows them as a draft, and an approver accepts it with the command that has the word `baseline`.\n\n%s\n\n"+
		"Where they come from, word for word:\n\n%s\n\nPit read: `%s`. Long texts are cut.",
		fenced(list), fenced(from), strings.Join(p.Read, "`, `"))
}

var (
	startMark = regexp.MustCompile(`^([>#+-]|\d+[.)] )`) // It would start a quote, a heading or a list.
	special   = regexp.MustCompile(`[\\<*~[]|&(?:#\w+|\w+);|\b_+|_+\b`)
)

// escape prepares a text for a copy into an issue, so that GitHub shows it there word for word. It is one line,
// because the start of a second line could have a meaning too. GitHub changes nothing between two backticks.
func escape(text string) string {
	parts := strings.Split(text, "`")
	for i := range parts {
		if i%2 == 0 || i == len(parts)-1 {
			parts[i] = special.ReplaceAllStringFunc(parts[i], func(s string) string {
				if s[0] == '&' {
					return `\` + s
				}
				return `\` + strings.Join(strings.Split(s, ""), `\`)
			})
		}
	}
	text = strings.Join(parts, "`")
	if m := startMark.FindString(text); m != "" {
		m = strings.TrimSpace(m)
		text = m[:len(m)-1] + `\` + text[len(m)-1:]
	}
	return text
}

// pull is the text about the links. Room is what is left for the rules, in bytes.
func pull(v View, room int) string {
	if len(v.Links) == 0 {
		return "**Pit** is watching this pull request. It names no requirement. If there is an issue for it, add a line like `Requirement: #12` to the description."
	}
	text := "**Pit** is watching this pull request.\n"
	inactive := false
	for _, l := range v.Links {
		text += fmt.Sprintf("\n- Requirement #%d: %s", l.Issue, state(l))
		var names []string
		for _, w := range l.Warnings {
			if !w.Dismissed {
				names = append(names, fmt.Sprintf("W%d (`%s` and `%s`)", w.Number, w.Mine, w.Other))
			}
		}
		if len(names) > 0 {
			text += ". Open warnings, see the issue: " + cut(names)
		}
		inactive = inactive || l.Requirement == nil || !l.Requirement.Active
	}
	if v.State == domain.Open { // Otherwise each later change of a clause would change the comments of old pull requests.
		text += accepted(v.Links, min(room, maxRules))
	}
	if v.State != domain.Merged || !inactive {
		return text
	}
	why := "it was merged into another branch than the target branch"
	if v.Links[0].Landed {
		why = "the current text of the issue had no approval at the merge, or the text changed around that time"
	}
	return text + "\n\nThis pull request did not activate everything, because " + why +
		". For something that exists now, an approver can add the word `baseline` to the approve command on the issue."
}

// maxRules leaves enough room in a comment for the rest. GitHub allows 65,536 characters.
const maxRules = 20_000 // bytes

// accepted shows the clauses that an approver accepted. A draft is not shown here, because anybody can write one.
func accepted(links []store.Link, room int) string {
	var b strings.Builder
	more := 0
	for _, l := range links {
		r := l.Requirement
		if r == nil || !r.Active && !(r.Approved && l.SameText) {
			continue
		}
		add := func(label, text string) {
			one := wrap(label, text)
			if more > 0 || b.Len()+len(one) > room {
				more++
				return
			}
			b.WriteString(one)
		}
		for i, c := range r.Clauses {
			if !slices.Contains(r.Retired, i+1) {
				add(fmt.Sprintf("#%d.%d  ", l.Issue, i+1), c)
			}
		}
		if !r.Active { // The old clause counts until the merge, and it can be in this list too.
			for _, c := range r.Replaces {
				add(fmt.Sprintf("Replaces %s after the merge: ", c), c.Text)
			}
		}
	}
	text := ""
	if b.Len() > 0 {
		text = "\n\nThe approved rules:\n\n" + fenced(b.String())
	}
	if more > 0 {
		text += fmt.Sprintf("\n\nThere is no room here for %d more lines of rules. The issues show them.", more)
	}
	return text
}

// queued says if the pull request is in the queue, what it needs for that, or how it was merged.
func queued(s *queue.State) string {
	if s == nil {
		return ""
	}
	switch {
	case s.Test != nil && s.Test.Landing:
		return fmt.Sprintf("\n\n**Pit is merging this pull request.** Its merge with the target branch passed all workflows, commit `%.7s`. Newer commits are not included.", s.Test.MergeSHA)
	case s.Item.State == domain.Merged && s.Landed != "" && !s.Whole:
		return fmt.Sprintf("\n\n**Partly tested.** Pit merged an earlier commit of this pull request with commit `%.7s`. The newer commits were merged without the queue, so Pit did not test the result.", s.Landed)
	case s.Item.State == domain.Merged && s.Landed == "":
		return "\n\n**Merged without the queue**, so Pit did not test the result."
	case s.Item.State == domain.Merged:
		return fmt.Sprintf("\n\n**Merged by Pit** with commit `%.7s`, after it passed all workflows.", s.Landed)
	case s.Landed != "" && s.Whole:
		return fmt.Sprintf("\n\n**Merged by Pit** with commit `%.7s`, after it passed all workflows. GitHub does not show it as merged yet.", s.Landed)
	case !s.Since.IsZero():
		return "\n\n**In the merge queue** since " + s.Since.UTC().Format("2006-01-02 15:04") + " UTC. " + progress(s) +
			" A new commit, another target branch or a change of its requirements takes it out. An approver can write `/pit hold <reason>`."
	}
	text, an := "\n\n**Merge queue:** ", "an"
	if s.Landed != "" {
		text, an = fmt.Sprintf("\n\n**Partly merged.** Pit merged an earlier commit of this pull request with commit `%.7s`. Newer commits are not included and must go through the queue again. ", s.Landed), "An"
	}
	if why := left(s); why != "" {
		text, an = "\n\n**Out of the merge queue**, because "+why+" ", "An"
	}
	switch {
	case len(s.Missing) > 0:
		return text + "Pit cannot queue it yet.\n\n" + lines(append(slices.Clone(s.Missing), s.Waiting...))
	case len(s.Waiting) > 0:
		return text + "Pit is not ready.\n\n" + lines(s.Waiting)
	case len(s.Accept) > 0:
		return text + an + " approver must accept this:\n\n" + lines(s.Accept) +
			fmt.Sprintf("\n\nNext: the approver writes `/pit ack %s <reason>`, which also puts this commit into the queue.", s.Code)
	}
	return text + fmt.Sprintf("%s approver writes `/pit queue %s` to queue this commit.", an, s.Code)
}

// progress says what happens with a pull request that is in the queue.
func progress(s *queue.State) string {
	switch t := s.Test; {
	case s.Pause != nil && !(s.Repair && s.Pause.Reason == store.Broken):
		return "**The queue is paused**, because " + paused(s.Pause)
	case t == nil && len(s.Waiting) > 0:
		return "Pit is not ready to test it. " + strings.Join(s.Waiting, " ")
	case t == nil:
		return "It waits for its turn."
	case !t.Started:
		return "Pit makes a merge commit for the test."
	case !t.Passed:
		return fmt.Sprintf("The workflows test its merge with the target branch, commit `%.7s`.", t.MergeSHA)
	default:
		return fmt.Sprintf("Its merge with the target branch passed all workflows, commit `%.7s`. Pit checks everything once more before it merges.", t.MergeSHA)
	}
}

// paused says why Pit merges nothing, and what to do.
func paused(p *store.Pause) string {
	switch p.Reason {
	case store.Broken:
		return fmt.Sprintf("the target branch fails its own workflows at commit `%.7s` ([run](%s)). If this pull request repairs it, an approver writes `/pit queue repair`. If it is already repaired, an approver writes `/pit resume`.", p.SHA, p.URL)
	case store.Refused:
		return "GitHub did not let Pit change the target branch. Check that the rule for this branch has the App as an exception. Then an approver writes `/pit resume`."
	}
	return "the target branch lost commits, or it is gone. Somebody must look at it. Then an approver writes `/pit resume`."
}

// left says why the pull request is not in the queue any more. If an approver took it out with a command, the
// answer to that command says it, so this is empty.
func left(s *queue.State) string {
	why := ""
	switch s.Left {
	case store.EntryChanged:
		return "something is different from what the approver accepted."
	case store.Conflict:
		why = "it cannot be merged: "
	case store.Fail:
		why = "a test of its merge with the target branch failed: "
	case store.Flaky:
		why = "a test of its merge with the target branch is not reliable: "
	case store.Error:
		why = "Pit could not test it, which says nothing about its content: "
	default:
		return ""
	}
	why += strings.TrimSuffix(s.Reason, ".")
	if s.URL != "" {
		why += " ([run](" + s.URL + "))"
	}
	if !strings.HasSuffix(why, "?") {
		why += "."
	}
	return why
}

func lines(list []string) string {
	var b strings.Builder
	for _, one := range list {
		b.WriteString(wrap("- ", one))
	}
	return fenced(b.String())
}

func state(l store.Link) string {
	r := l.Requirement
	switch {
	case !l.Known:
		return "not found. Is this the number of an issue?"
	case r != nil && r.Active && len(r.Retired) == len(r.Clauses):
		return "retired"
	case r != nil && r.Active:
		return "active"
	case r == nil:
		return "no draft yet"
	case !l.SameText && r.Approved:
		return "the approval is out of date, because the issue changed"
	case !l.SameText:
		return "the issue changed, and Pit reads it again"
	case r.Approved:
		return "approved"
	case r.Reason != "":
		return "not analysed"
	}
	return "a draft that nobody approved yet"
}

// confidence never gives a number without its reasons.
func confidence(r *store.Requirement) string {
	if !r.ByAI {
		return "Confidence: Unknown, because a person wrote these clauses."
	}
	var missing []string
	for _, f := range domain.Fields {
		if !slices.Contains(r.Present, f) {
			missing = append(missing, f)
		}
	}
	text := fmt.Sprintf("Confidence: %d of %d specified", len(domain.Fields)-len(missing), len(domain.Fields))
	if len(missing) == 0 {
		return text + " (" + strings.Join(domain.Fields, ", ") + ")"
	}
	return text + " (missing: " + strings.Join(missing, ", ") + ")"
}

// block shows the clauses, what they replace, and the questions in a code block.
func block(number int, r *store.Requirement) string {
	var b strings.Builder
	for i, c := range r.Clauses {
		label := fmt.Sprintf("#%d.%d  ", number, i+1)
		if slices.Contains(r.Retired, i+1) {
			label += "RETIRED: "
		}
		b.WriteString(wrap(label, c))
	}
	if len(r.Replaces) > 0 {
		b.WriteString("\n")
	}
	for _, c := range r.Replaces {
		b.WriteString(wrap("Replaces "+c.String()+": ", c.Text))
	}
	questions := r.Questions
	if r.Approved {
		questions = nil // They were for the approver.
	}
	if len(questions) > 0 {
		b.WriteString("\n")
	}
	for _, q := range questions {
		b.WriteString(wrap("Question: ", q))
	}
	return fenced(b.String())
}

// fenced puts lines into a code block. The fence must be longer than any run of ` in the text.
func fenced(lines string) string {
	fence := "```"
	for strings.Contains(lines, fence) {
		fence += "`"
	}
	return fence + "\n" + lines + fence
}

const width = 90

// wrap breaks a long line, because a code block does not. The next lines start below the text, so they cannot look
// like a new clause.
func wrap(label, text string) string {
	var b strings.Builder
	b.WriteString(label)
	indent := utf8.RuneCountInString(label)
	column := indent
	for i, word := range strings.Fields(text) {
		length := utf8.RuneCountInString(word)
		if i > 0 {
			if column+1+length > width {
				b.WriteString("\n" + strings.Repeat(" ", indent))
				column = indent
			} else {
				b.WriteString(" ")
				column++
			}
		}
		b.WriteString(word)
		column += length
	}
	return b.String() + "\n"
}
