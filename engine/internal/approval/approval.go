// Package approval holds the commands that decide which clauses count.
package approval

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// Commands is what an approver can write.
var Commands = map[string]command.Func{"approve": approve, "retire": retire, "dismiss": dismiss, "baseline": baseline}

const (
	approveForm = "Write `/pit approve <code>` with the code from this comment. Add `baseline` for something that already exists."
	retireForm  = "Write `/pit retire #12.2 <reason>` with the number of an active clause."
	dismissForm = "Write `/pit dismiss W4 <reason>` with the number of a warning."
	maxReason   = 500
)

func approve(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
	words := strings.Fields(strings.ToLower(c.Args))
	baseline := len(words) == 2 && words[1] == "baseline"
	switch {
	case c.Now.IsPR:
		return "Approve on the issue, not on the pull request.", false, nil
	case c.Now.State == domain.Gone:
		return "This issue does not exist any more.", false, nil
	case len(words) != 1 && !baseline:
		return "Nothing was approved. " + approveForm, false, nil
	}
	if err := store.LockClauses(ctx, tx); err != nil {
		return "", false, err
	}
	r, err := store.CurrentRequirement(ctx, tx, c.WorkItemID)
	if err != nil {
		return "", false, err
	}
	switch {
	case r == nil || r.Code == "":
		return "Nothing was approved, because this issue has no draft.", false, nil
	case r.Active:
		return "Nothing was approved, because the clauses of this issue were already active. To change one, open a new issue with a line like `Supersedes: #12.2`.", false, nil
	case words[0] != r.Code:
		return "Nothing was approved, because this is not the code of the newest draft. Read the draft again and use its code.", false, nil
	}
	if same, err := store.SameText(ctx, tx, c.WorkItemID, r, &c.Now); err != nil {
		return "", false, err
	} else if !same {
		return "Nothing was approved, because the issue changed after this draft. Pit makes a new draft.", false, nil
	}
	for _, old := range r.Replaces {
		now, err := store.ActiveClause(ctx, tx, c.WorkItemID, old.ClauseRef)
		if err != nil {
			return "", false, err
		}
		if now == nil || *now != old {
			return fmt.Sprintf("Nothing was approved, because clause %s is not active any more. Remove it from the line `Supersedes:`.", old.ClauseRef), false, nil
		}
	}
	other, err := store.OtherReplacement(ctx, tx, r)
	if err != nil {
		return "", false, err
	}
	if other != 0 {
		return fmt.Sprintf("Nothing was approved, because the approved requirement #%d already replaces one of the same clauses. If that issue is not needed any more, change its text, which ends its approval.", other), false, nil
	}

	changed := []int64{c.WorkItemID}
	if !r.Approved {
		if err := store.Approve(ctx, tx, c.WorkItemID, r, c.Actor, c.Created); err != nil {
			return "", false, err
		}
	}
	answer, worked, activate, err := afterApproval(ctx, tx, c, r, baseline)
	if err != nil {
		return "", false, err
	}
	if activate {
		if changed, err = store.Activate(ctx, tx, c.WorkItemID, r); err != nil {
			return "", false, err
		}
	}
	return answer, worked, store.ClausesChanged(ctx, tx, changed...)
}

// afterApproval says what to answer, if that is what the approver wanted, and if the clauses become active at once.
func afterApproval(ctx context.Context, tx pgx.Tx, c command.Call, r *store.Requirement, baseline bool) (answer string, worked, activate bool, err error) {
	done := fmt.Sprintf("Approved the draft `%s`", r.Code)
	if baseline {
		return done + " as baseline, which made its clauses active.", true, true, nil
	}
	pr, merged, err := store.LandedPR(ctx, tx, c.WorkItemID)
	if err != nil {
		return "", false, false, err
	}
	switch {
	case pr == 0:
		return done + ".", true, false, nil
	case !c.Created.After(merged): // Pit saw the merge first, but the approval was earlier.
		return fmt.Sprintf("%s. Pull request #%d was merged after that, which made its clauses active.", done, pr), true, true, nil
	}
	return fmt.Sprintf("%s, but pull request #%d was merged before that, so its clauses did not become active. "+
		"If the pull request did what they say, write `/pit approve %s baseline`.", done, pr, r.Code), false, false, nil
}

// baseline asks for rules that the project already has. Nothing counts because of this.
func baseline(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
	switch {
	case c.Now.IsPR:
		return "Write `/pit baseline` on an issue, not on a pull request.", false, nil
	case c.Now.State != domain.Open:
		return "Write `/pit baseline` on an open issue.", false, nil
	case c.Args != "":
		return "Nothing was done. To get proposed rules, write `/pit baseline` alone. To approve a draft of something that already exists, write `/pit approve <code> baseline`.", false, nil
	}
	r, err := store.CurrentRequirement(ctx, tx, c.WorkItemID)
	if err != nil {
		return "", false, err
	}
	if own, _ := domain.OwnClauses(c.Now.HTML); len(own) > 0 || r != nil && (r.Approved || r.Active) {
		return "This issue has its own requirements already. Open a new issue and write `/pit baseline` there.", false, nil
	}
	return "Pit looks for rules in the README and in closed issues. They appear in this comment in a few minutes.", true,
		store.Propose(ctx, tx, c.WorkItemID)
}

func retire(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
	name, reason, _ := strings.Cut(c.Args, " ")
	ref, ok := domain.ParseClauseRef(name)
	if !ok || reason == "" {
		return "Nothing was retired. " + retireForm, false, nil
	}
	if len(reason) > maxReason {
		return fmt.Sprintf("Nothing was retired, because the reason is longer than %d bytes.", maxReason), false, nil
	}
	if err := store.LockClauses(ctx, tx); err != nil {
		return "", false, err
	}
	found, err := store.Retire(ctx, tx, c.WorkItemID, ref, reason)
	if err != nil {
		return "", false, err
	}
	if !found {
		return fmt.Sprintf("Nothing was retired, because %s is not an active clause.", ref), false, nil
	}
	return fmt.Sprintf("Clause %s is retired.", ref), true, nil
}

func dismiss(ctx context.Context, tx pgx.Tx, c command.Call) (string, bool, error) {
	name, reason, _ := strings.Cut(c.Args, " ")
	digits, ok := strings.CutPrefix(strings.ToUpper(name), "W")
	number, err := strconv.ParseUint(digits, 10, 31)
	if !ok || err != nil || reason == "" {
		return "Nothing was dismissed. " + dismissForm, false, nil
	}
	if len(reason) > maxReason {
		return fmt.Sprintf("Nothing was dismissed, because the reason is longer than %d bytes.", maxReason), false, nil
	}
	if err := store.LockClauses(ctx, tx); err != nil {
		return "", false, err
	}
	found, err := store.Dismiss(ctx, tx, c.WorkItemID, int64(number), c.Actor, reason)
	if err != nil {
		return "", false, err
	}
	if !found {
		return fmt.Sprintf("Nothing was dismissed, because W%d is not an open warning.", number), false, nil
	}
	return fmt.Sprintf("Warning W%d is dismissed.", number), true, nil
}
