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
	Number  int
	IsPR    bool
	State   State
	Title   string
	Body    string
	HeadSHA string // Empty for issues. Also empty when it is not known.
}

// Same reports whether two views of an item have the same content. An unknown head SHA is not a difference.
func (a Item) Same(b Item) bool {
	if a.HeadSHA == "" || b.HeadSHA == "" {
		a.HeadSHA, b.HeadSHA = "", ""
	}
	return a == b
}
