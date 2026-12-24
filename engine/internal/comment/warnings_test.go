package comment

import (
	"fmt"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

func clause(issue, position int) store.Clause {
	return store.Clause{ClauseRef: domain.ClauseRef{Issue: issue, Position: position}, Text: fmt.Sprintf("Old %d", position)}
}

func TestLongListsAreCut(t *testing.T) {
	v := view(&store.Requirement{Clauses: []string{"One."}})
	v.Comparison = store.Comparison{Requirement: v.Requirement, Done: 1}
	for i := 1; i <= 12; i++ {
		v.Warnings = append(v.Warnings, store.Warning{Number: int64(i), Mine: domain.ClauseRef{Issue: 12, Position: 1}, Text: "One.", Other: clause(3, i), Why: "x"})
	}
	for i := 21; i <= 32; i++ {
		v.Warnings = append(v.Warnings, store.Warning{Number: int64(i), Mine: domain.ClauseRef{Issue: 12}, Text: "Earlier.", Other: clause(4, i), Why: "x"})
	}
	for i := 1; i <= 25; i++ {
		v.Comparison.Left = append(v.Comparison.Left, clause(5, i))
	}
	got := Text(v)
	for _, want := range []string{"Warning W10:", "More warnings: W11, W12. Their text", "**W30** was open", "2 more warnings were open on an earlier text",
		"Compared with 1 active or approved clause.", "**Not compared yet** with `#5.1`", "`#5.20` and 5 more."} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, wrong := range []string{"Warning W11", "W31", "#5.21", "not found again"} {
		if strings.Contains(got, wrong) {
			t.Errorf("%q in\n%s", wrong, got)
		}
	}
	if warning, next := strings.Index(got, "Warning W1:"), strings.Index(got, "Next: an approver"); warning > next {
		t.Error("the warning comes after the approve command")
	}
}

func TestWarningTextStaysInTheBlock(t *testing.T) {
	v := view(&store.Requirement{Clauses: []string{"One."}})
	bad := "``` @everyone"
	v.Warnings = []store.Warning{{Number: 1, Mine: domain.ClauseRef{Issue: 12, Position: 1}, Text: bad, Other: store.Clause{Text: bad}, Why: bad}}
	if got := Text(v); strings.Count(got, "````\n") != 2 {
		t.Fatalf("the block can be closed from inside:\n%s", got)
	}
}
