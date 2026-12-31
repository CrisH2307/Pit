package comment

import (
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

func TestLineTitle(t *testing.T) {
	active := &store.Requirement{Active: true, Clauses: []string{"a"}}
	draft := &store.Requirement{Clauses: []string{"a"}}
	approved := &store.Requirement{Approved: true, Clauses: []string{"a"}}
	open := []store.Warning{{Number: 4}, {Number: 5, Dismissed: true}}
	link := func(issue int, r *store.Requirement, same bool, w ...store.Warning) store.Link {
		return store.Link{Issue: issue, Known: true, Requirement: r, SameText: same, Warnings: w}
	}
	for want, links := range map[string][]store.Link{
		"No requirement linked":                  nil,
		"Requirement #1: active":                 {link(1, active, false)},
		"Requirement #1: active, 1 open warning": {link(1, active, true, open...)},
		"Requirement #1: approved":               {link(1, approved, true, open[1])},
		"Requirement #1: changed":                {link(1, approved, false)},
		"Requirement #1: not approved yet":       {link(1, draft, true)},
		"Requirement #1: no draft yet":           {link(1, nil, false)},
		"Requirement #1: not analysed":           {link(1, &store.Requirement{Reason: "x"}, true)},
		"Requirement #9: not found":              {{Issue: 9}},
		"2 requirements, 1 active or approved, 2 open warnings": {
			// Both issues show warning 4, but it is one warning.
			link(1, active, true, open...), link(2, draft, true, store.Warning{Number: 4}, store.Warning{Number: 6})},
	} {
		got := line(View{Snapshot: store.Snapshot{Item: domain.Item{IsPR: true, State: domain.Open}}, Links: links})
		if got.Title != want || !got.Neutral {
			t.Errorf("line %+v, want %q in grey", got, want)
		}
		if strings.Contains(strings.ToLower(got.Title+got.Summary), "no open warning") {
			t.Errorf("%q promises too much", got.Summary)
		}
	}
}
