package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

type issue struct {
	Number      int
	State       string
	Title, Body string
	User        struct{ Login string }
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
}

// fullIssue also has the text as GitHub shows it.
type fullIssue struct {
	issue
	HTML        string `json:"body_html"`
	StateReason string `json:"state_reason"`
}

func (*fullIssue) accept() string { return "application/vnd.github.full+json" }

func (i issue) item() domain.Item {
	it := domain.Item{
		Number: i.Number, IsPR: i.PullRequest != nil, State: domain.State(i.State),
		Title: clean(i.Title), Body: clean(i.Body), Author: i.User.Login,
	}
	if it.IsPR && i.PullRequest.MergedAt != nil {
		it.State, it.MergedAt = domain.Merged, *i.PullRequest.MergedAt
	}
	return it
}

// clean removes the one character that Postgres cannot store in a text.
func clean(s string) string { return strings.ReplaceAll(s, "\x00", "") }

type pull struct {
	Number int
	Draft  bool
	Head   struct {
		SHA  string
		Repo *struct{ ID int64 } // Nil: it was deleted.
	}
	Base struct {
		Ref  string
		Repo struct{ ID int64 }
	}
	ChangedFiles int `json:"changed_files"`
}

func (p pull) head() domain.Head { return domain.Head{HeadSHA: p.Head.SHA, BaseBranch: p.Base.Ref} }

// Changed lists all issues and pull requests that changed at or after a time, or all of them if it is zero.
// It also returns GitHub's time from before the list was read. The next call can start there.
func (c *Client) Changed(ctx context.Context, since time.Time) ([]domain.Item, time.Time, error) {
	// Newest first. An item that changes while the pages are read moves to the front, and the next call finds it.
	// If an item is deleted in that moment, the next one slides onto a page that was already read, and this call
	// misses it. The hourly full scan repairs that.
	q := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"100"}}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	var start time.Time
	items := map[int]domain.Item{} // An item can appear on two pages.
	err := pages(ctx, c, c.path("/issues?%s", q.Encode()), func(h http.Header, page []issue) error {
		if start.IsZero() {
			var err error
			if start, err = http.ParseTime(h.Get("Date")); err != nil {
				return fmt.Errorf("GitHub sent no usable time: %w", err)
			}
		}
		for _, i := range page {
			if _, seen := items[i.Number]; !seen { // The first one is the newest.
				items[i.Number] = i.item()
			}
		}
		return nil
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	list := make([]domain.Item, 0, len(items))
	for _, it := range items {
		list = append(list, it)
	}
	return list, start, nil
}

// Heads returns the head and the base branch of every open pull request.
func (c *Client) Heads(ctx context.Context) (map[int]domain.Head, error) {
	heads := map[int]domain.Head{}
	err := pages(ctx, c, c.path("/pulls?state=open&sort=created&direction=asc&per_page=100"), func(_ http.Header, page []pull) error {
		for _, p := range page {
			heads[p.Number] = p.head()
		}
		return nil
	})
	return heads, err
}

// Item reads the current content of one issue or pull request.
func (c *Client) Item(ctx context.Context, number int) (domain.Item, error) {
	var i fullIssue
	if _, err := c.do(ctx, http.MethodGet, c.path("/issues/%d", number), nil, &i); err != nil {
		if errors.Is(err, ErrNotFound) {
			// The App may have lost its access. Then nothing is known about the item.
			if repoErr := c.CheckRepo(ctx); repoErr != nil {
				return domain.Item{}, fmt.Errorf("check the repository: %w", repoErr)
			}
			return domain.Item{Number: number, State: domain.Gone}, nil
		}
		return domain.Item{}, err
	}
	it := i.item()
	it.HTML, it.Rejected = clean(i.HTML), i.StateReason == "not_planned" || i.StateReason == "duplicate"
	if it.IsPR {
		var p pull
		if _, err := c.do(ctx, http.MethodGet, c.path("/pulls/%d", number), nil, &p); err != nil {
			return domain.Item{}, err
		}
		it.Head, it.Draft = p.head(), p.Draft
	}
	return it, nil
}

// Files says what a pull request changes.
type Files struct {
	Names    []string // also the old names of moved files
	Complete bool     // Otherwise GitHub did not list all of them.
	Fork     bool     // The commits are in another repository.
}

// Files reads what a pull request changes at one commit. If GitHub has another commit or base branch now, the error is
// a Wait, because Pit first has to notice that.
func (c *Client) Files(ctx context.Context, number int, at domain.Head) (Files, error) {
	type file struct {
		Filename string
		Previous string `json:"previous_filename"`
	}
	var f Files
	count := 0
	err := pages(ctx, c, c.path("/pulls/%d/files?per_page=100", number), func(_ http.Header, page []file) error {
		for _, one := range page {
			count++
			f.Names = append(f.Names, clean(one.Filename))
			if one.Previous != "" {
				f.Names = append(f.Names, clean(one.Previous))
			}
		}
		return nil
	})
	if err != nil {
		return Files{}, err
	}
	var p pull // Read it last. If it is unchanged now, the list belongs to it.
	if _, err := c.do(ctx, http.MethodGet, c.path("/pulls/%d", number), nil, &p); err != nil {
		return Files{}, err
	}
	if p.head() != at {
		return Files{}, &Wait{For: 30 * time.Second, Reason: "the pull request changed"}
	}
	f.Complete = count == p.ChangedFiles
	f.Fork = p.Head.Repo == nil || p.Head.Repo.ID != p.Base.Repo.ID
	return f, nil
}

// page is a text that GitHub sends as HTML and not as JSON.
type page string

func (*page) accept() string { return "application/vnd.github.html+json" }

// Readme returns the README of the default branch as GitHub shows it. In a private repository, the App needs a
// permission for it. Otherwise the error is ErrForbidden or ErrNotFound.
func (c *Client) Readme(ctx context.Context) (string, error) {
	var html page
	_, err := c.do(ctx, http.MethodGet, c.path("/readme"), nil, &html)
	return string(html), err
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// pages reads a list to its end.
func pages[T any](ctx context.Context, c *Client, path string, use func(http.Header, []T) error) error {
	for path != "" {
		var page []T
		h, err := c.do(ctx, http.MethodGet, path, nil, &page)
		if err != nil {
			return err
		}
		if err := use(h, page); err != nil {
			return err
		}
		path = ""
		if m := nextLink.FindStringSubmatch(h.Get("Link")); m != nil {
			next, ok := strings.CutPrefix(m[1], c.base)
			if !ok {
				return fmt.Errorf("GitHub sent a next page on another server: %s", m[1])
			}
			path = next
		}
	}
	return nil
}
