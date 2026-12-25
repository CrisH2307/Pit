package domain

import "time"

// Entry is a pull request that waits in the queue and could be tested now.
type Entry struct {
	ID         int64     // from the database
	Importance int       // 1 to 10, or 0 if nobody set it, which counts as 3
	Queued     time.Time // when it entered the queue
}

// Next returns the entry to test now, or false if nothing waits. The entries come in the order of arrival. Next must not
// change the list.
//
// The rule is in section 6.3 of SPEC.md: the importance plus one point for each full day of waiting. If two are equal,
// the one that entered first wins, and if they entered at the same time, the lower ID.
// A time in the future counts as no waiting, because the clock of the database can be ahead.
//
// TODO: This is only the order of arrival. The owner of the project writes the rule by hand. The tests in order_test.go
// are ready: delete their line with t.Skip first.
func Next(waiting []Entry, now time.Time) (Entry, bool) {
	if len(waiting) == 0 {
		return Entry{}, false
	}
	return waiting[0], true
}
