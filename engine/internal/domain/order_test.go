package domain_test

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

const day = 24 * time.Hour

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// entry entered the queue some time before noon.
func entry(id int64, importance int, waited time.Duration) domain.Entry {
	return domain.Entry{ID: id, Importance: importance, Queued: noon.Add(-waited)}
}

func TestNextOfNothing(t *testing.T) {
	if e, ok := domain.Next(nil, noon); ok {
		t.Fatalf("Next = %+v", e)
	}
}

func TestNext(t *testing.T) {
	t.Skip("Next is not written yet. Delete this line when you write it.")
	for _, c := range []struct {
		name    string
		waiting []domain.Entry
		want    int64
	}{
		{"only one", []domain.Entry{entry(1, 1, 0)}, 1},
		{"the important one goes first", []domain.Entry{entry(1, 3, time.Hour), entry(2, 8, 0)}, 2},
		{"equal: the earlier one", []domain.Entry{entry(1, 6, 2*time.Hour), entry(2, 6, time.Hour)}, 1},
		{"not set counts as 3, more than 1", []domain.Entry{entry(1, 1, time.Hour), entry(2, 0, 0)}, 2},
		{"not set counts as 3, less than 4", []domain.Entry{entry(1, 0, time.Hour), entry(2, 4, 0)}, 2},
		{"not set is equal to 3", []domain.Entry{entry(1, 0, time.Hour), entry(2, 3, 0)}, 1},
		{"four days are four points", []domain.Entry{entry(1, 3, 4*day), entry(2, 6, 0)}, 1},
		{"two days are only two points", []domain.Entry{entry(1, 3, 2*day), entry(2, 6, 0)}, 2},
		{"equal after three days: the earlier one", []domain.Entry{entry(1, 3, 3*day), entry(2, 6, 0)}, 1},
		{"a day counts when it is full", []domain.Entry{entry(1, 3, 3*day-time.Second), entry(2, 6, 0)}, 2},
		{"both waited", []domain.Entry{entry(1, 1, 5*day), entry(2, 3, 4*day), entry(3, 2, 4*day)}, 2},
		{"the same time: the lower ID", []domain.Entry{entry(1, 3, day), entry(2, 3, day)}, 1},
		{"parts of a day do not count", []domain.Entry{entry(1, 3, 2*day), entry(2, 4, 36*time.Hour)}, 1},
		{"equal: the time decides before the ID", []domain.Entry{entry(1, 6, time.Hour), entry(2, 6, 2*time.Hour)}, 2},
		{"a time in the future takes no points away", []domain.Entry{entry(1, 3, -2*day), entry(2, 2, 0)}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := slices.Clone(c.waiting)
			for range 2 { // The order of the list must not matter.
				if got, ok := domain.Next(c.waiting, noon); !ok || got.ID != c.want {
					t.Errorf("Next(%+v) = %d, %v, want %d", c.waiting, got.ID, ok, c.want)
				}
				slices.Reverse(c.waiting)
			}
			if !slices.Equal(c.waiting, before) {
				t.Errorf("Next changed the list to %+v", c.waiting)
			}
		})
	}
}

// Every day two important pull requests arrive, but Pit lands only one. The unimportant one must not wait forever.
func TestNobodyWaitsForever(t *testing.T) {
	t.Skip("Next is not written yet. Delete this line when you write it.")
	waiting := []domain.Entry{{ID: 1, Importance: 1, Queued: noon}}
	for d := range 30 {
		now := noon.Add(time.Duration(d) * day)
		for i := range 2 {
			waiting = append(waiting, domain.Entry{ID: int64(2 + 2*d + i), Importance: 10, Queued: now})
		}
		e, ok := domain.Next(waiting, now)
		if !ok {
			t.Fatal("Next found nothing")
		}
		if e.ID == 1 {
			t.Logf("It was its turn on day %d.", d)
			return
		}
		waiting = slices.DeleteFunc(waiting, func(w domain.Entry) bool { return w.ID == e.ID })
	}
	t.Fatal("The unimportant pull request waited for 30 days.")
}

// Next takes one entry of the list, and the order of the list does not matter.
func TestNextOfRandomLists(t *testing.T) {
	t.Skip("Next is not written yet. Delete this line when you write it.")
	r := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		var waiting []domain.Entry
		for id := range 1 + r.IntN(20) {
			waiting = append(waiting, entry(int64(id+1), r.IntN(11), time.Duration(r.IntN(240))*time.Hour))
		}
		first, ok := domain.Next(waiting, noon)
		if !ok || !slices.Contains(waiting, first) {
			t.Fatalf("Next(%+v) = %+v, %v", waiting, first, ok)
		}
		r.Shuffle(len(waiting), func(i, j int) { waiting[i], waiting[j] = waiting[j], waiting[i] })
		if again, _ := domain.Next(waiting, noon); again != first {
			t.Fatalf("Next(%+v) = %+v, but with another order of the list %+v", waiting, again, first)
		}
	}
}
