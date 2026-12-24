// Package domain holds pure rules. It has no database, network or clock.
package domain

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
	Author string // Empty when it is not known.
	Head
}

// Head is the part of a pull request that some lists of GitHub leave out. It is empty for issues.
type Head struct {
	HeadSHA    string // Empty when it is not known.
	BaseBranch string // the branch that it wants to change. Empty when it is not known.
}

// Same reports whether two views of an item have the same content. Something that one of
// them does not know is not a difference.
func (a Item) Same(b Item) bool {
	if a.HeadSHA == "" || b.HeadSHA == "" {
		a.HeadSHA, b.HeadSHA = "", ""
	}
	if a.BaseBranch == "" || b.BaseBranch == "" {
		a.BaseBranch, b.BaseBranch = "", ""
	}
	if a.Author == "" || b.Author == "" {
		a.Author, b.Author = "", ""
	}
	return a == b
}
