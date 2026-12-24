package comment

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// View is everything that a comment shows.
type View struct {
	store.Snapshot
	Answer      string // to the last command, or empty
	Requirement *store.Requirement
	Drafting    bool // Pit reads this issue. Otherwise its text is older than Pit's first scan.
}

func load(ctx context.Context, db *store.Store, workItemID int64) (v View, err error) {
	if v.Snapshot, err = db.Snapshot(ctx, workItemID); err != nil {
		return v, err
	}
	if v.Answer, err = db.LastAnswer(ctx, workItemID); err != nil {
		return v, err
	}
	v.Requirement, v.Drafting, err = db.Requirement(ctx, workItemID)
	return v, err
}

// Text is the whole comment. Text from people or from the AI appears only inside a code block, where GitHub makes
// no mentions and no links.
func Text(v View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- pit item=%d revision=%d -->\n", v.Number, v.Seq)
	head := ""
	if v.IsPR {
		b.WriteString("**Pit** is watching this pull request. It cannot check anything yet.")
		if v.HeadSHA != "" {
			head = fmt.Sprintf(", head `%.7s`", v.HeadSHA)
		}
	} else {
		b.WriteString(issue(v))
	}
	fmt.Fprintf(&b, "\n\nRevision %d, %s%s", v.Seq, v.State, head)
	if v.Answer != "" {
		b.WriteString("\n\nLast command: " + v.Answer)
	}
	return b.String()
}

const byHand = "You can also write the clauses yourself, as a list below a heading `Requirements`."

func issue(v View) string {
	r := v.Requirement
	switch {
	case !v.Drafting:
		return "**Pit** has not read this issue yet. It reads the issue after the next edit, or when it is opened again."
	case r == nil || r.TextHash != domain.TextHash(v.Title, v.HTML):
		return "**Pit: Rechecking.** The text is new or has changed."
	case r.Reason != "" && r.Again:
		when := "later"
		if v.State != domain.Open {
			when = "when the issue is open again"
		}
		return fmt.Sprintf("**Pit: Not analysed**, because %s. Pit tries again %s.\n\n%s", r.Reason, when, byHand)
	case r.Reason != "":
		return fmt.Sprintf("**Pit: Not analysed**, because %s. Pit reads the issue again after the next edit, or when it is opened again.\n\n%s", r.Reason, byHand)
	}
	note := ""
	if _, more := domain.OwnClauses(v.HTML); more && !r.ByAI {
		note = "\n\nThere is other text below the heading `Requirements` or in a footnote. Only the list counts, so check if a clause needs that text."
	}
	return fmt.Sprintf("**Pit: DRAFT** of requirement #%d\n\n%s%s\n\n%s", v.Number, block(v.Number, r), note, confidence(r))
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

// block shows the clauses and questions in a code block.
func block(number int, r *store.Requirement) string {
	var b strings.Builder
	for i, c := range r.Clauses {
		b.WriteString(wrap(fmt.Sprintf("#%d.%d  ", number, i+1), c))
	}
	if len(r.Questions) > 0 {
		b.WriteString("\n")
	}
	for _, q := range r.Questions {
		b.WriteString(wrap("Question: ", q))
	}
	// The fence must be longer than any run of ` in the text.
	fence := "```"
	for strings.Contains(b.String(), fence) {
		fence += "`"
	}
	return fence + "\n" + b.String() + fence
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
