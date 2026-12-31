package comment

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/queue"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

func pullView(links ...store.Link) View {
	return View{Snapshot: store.Snapshot{Item: domain.Item{Number: 7, IsPR: true, State: domain.Open}}, Links: links}
}

func TestPullRequestShowsItsRules(t *testing.T) {
	link := func(r *store.Requirement, same bool) store.Link {
		return store.Link{Issue: 1, Known: true, Requirement: r, SameText: same}
	}
	two := []string{"Invoices stay.", "Ask @all."}
	const title = "\n\nThe approved rules:"
	const both = title + "\n\n```\n#1.1  Invoices stay.\n#1.2  Ask @all.\n```"
	old := []store.Clause{{ClauseRef: domain.ClauseRef{Issue: 9, Position: 2}, Text: "Invoices go."}}
	for name, tc := range map[string]struct {
		link store.Link
		want string // empty: no rule is shown
	}{
		"active":           {link(&store.Requirement{Active: true, Approved: true, Clauses: two}, true), both},
		"active, new text": {link(&store.Requirement{Active: true, Approved: true, Clauses: two}, false), both},
		"approved":         {link(&store.Requirement{Approved: true, Clauses: two}, true), both},
		"one is retired":   {link(&store.Requirement{Active: true, Clauses: two, Retired: []int{1}}, true), title + "\n\n```\n#1.2  Ask @all.\n```"},
		"all are retired":  {link(&store.Requirement{Active: true, Clauses: two, Retired: []int{1, 2}}, true), ""},
		"approval is old":  {link(&store.Requirement{Approved: true, Clauses: two}, false), ""},
		"replaces": {link(&store.Requirement{Approved: true, Clauses: two[:1], Replaces: old}, true),
			title + "\n\n```\n#1.1  Invoices stay.\nReplaces #9.2 after the merge: Invoices go.\n```"},
		"has replaced": {link(&store.Requirement{Active: true, Clauses: two[:1], Replaces: old}, true), title + "\n\n```\n#1.1  Invoices stay.\n```"},
		"draft":        {link(&store.Requirement{Clauses: two}, true), ""},
		"not analysed": {link(&store.Requirement{Reason: "x"}, true), ""},
		"no draft":     {link(nil, false), ""},
		"not found":    {store.Link{Issue: 1}, ""},
	} {
		v := pullView(tc.link)
		for where, got := range map[string]string{"comment": Text(v), "line": line(v).Summary} {
			if tc.want == "" && strings.Contains(got, "```") || !strings.Contains(got, tc.want) {
				t.Errorf("%s, %s: got\n%s\nwant %q", name, where, got, tc.want)
			}
		}
	}
}

func TestRulesOfSeveralIssues(t *testing.T) {
	one := store.Link{Issue: 1, Known: true, SameText: true, Requirement: &store.Requirement{Active: true, Clauses: []string{"One."}}}
	two := store.Link{Issue: 2, Known: true, SameText: true, Requirement: &store.Requirement{Clauses: []string{"Draft."}}}
	three := store.Link{Issue: 3, Known: true, SameText: true, Requirement: &store.Requirement{Approved: true, Clauses: []string{"Three."}}}
	v := pullView(one, two, three)
	if got := Text(v); !strings.Contains(got, "```\n#1.1  One.\n#3.1  Three.\n```") || strings.Contains(got, "Draft.") {
		t.Fatal(got)
	}
	for _, state := range []domain.State{domain.Merged, domain.Closed} {
		v.State = state
		if got := Text(v); strings.Contains(got, "One.") {
			t.Fatalf("%s: %s", state, got)
		}
	}
}

// GitHub refuses a comment with more than 65,536 characters.
func TestTooManyRulesAreCut(t *testing.T) {
	var links []store.Link
	for i := range 20 {
		links = append(links, store.Link{Issue: i + 1, Known: true, SameText: true, Requirement: &store.Requirement{
			Active: true, Clauses: slices.Repeat([]string{strings.Repeat("ä", domain.MaxClauseLength)}, domain.MaxClauses)}})
	}
	v := pullView(links...)
	for name, tc := range map[string]struct {
		queue *queue.State
		some  bool // of the rules are shown
	}{
		"no queue":   {nil, true},
		"long queue": {&queue.State{Item: v.Item, Missing: slices.Repeat([]string{strings.Repeat("x", 80)}, 550)}, false},
	} {
		v.Queue = tc.queue
		got := Text(v)
		shown := strings.Count(got, "ä") / domain.MaxClauseLength
		if len(got) > 50_000 || shown > 0 != tc.some || !strings.Contains(got, fmt.Sprintf("no room here for %d more", 400-shown)) {
			t.Errorf("%s: %d bytes with %d rules", name, len(got), shown)
		}
	}
	if got := line(v).Summary; len(got) > 25_000 {
		t.Errorf("%d bytes in the line", len(got))
	}
}
