// Package domain holds pure rules. It has no database, network or clock.
package domain

import "time"

// State is where an issue or pull request is in its life.
type State string

const (
	Open   State = "open"
	Closed State = "closed"
	Merged State = "merged"
	Gone   State = "gone" // deleted, or moved to another repository
)

// Item is the content of an issue or pull request at one moment.
type Item struct {
	Number int
	IsPR   bool
	State  State
	Title  string
	Body   string
	HTML   string // the text as GitHub shows it. Only a read of one item has it, not a list.
	Author string // Empty when it is not known.
	Head
	Draft    bool      // A pull request is not ready yet. Only a read of one item knows it.
	Rejected bool      // An issue was closed as "not planned" or as a duplicate. Only a read of one item knows it.
	MergedAt time.Time // Zero if it was not merged. A snapshot does not have it, but its links do.
}

// Head is the part of a pull request that some lists of GitHub leave out. It is empty for issues.
type Head struct {
	HeadSHA    string // Empty when it is not known.
	BaseBranch string // the branch that it wants to change. Empty when it is not known.
}

// Same reports whether two views of an item have the same content. Something that one of them does not know is not a
// difference, and neither is a new name of the author.
func (a Item) Same(b Item) bool {
	if a.HeadSHA == "" || b.HeadSHA == "" {
		a.HeadSHA, b.HeadSHA = "", ""
	}
	if a.BaseBranch == "" || b.BaseBranch == "" {
		a.BaseBranch, b.BaseBranch = "", ""
	}
	a.Author, b.Author = "", ""
	a.MergedAt, b.MergedAt = time.Time{}, time.Time{} // The state says the same.
	a.Rejected, b.Rejected = false, false
	a.Draft, b.Draft = false, false
	a.HTML, b.HTML = "", "" // It comes from the body.
	return a == b
}
