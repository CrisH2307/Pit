package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Comment is a comment on an issue or pull request.
type Comment struct {
	ID      int64
	Item    int // number of the issue or pull request
	Author  string
	Body    string
	Created time.Time
	Edited  bool
}

type comment struct {
	ID       int64
	Body     string
	IssueURL string                 `json:"issue_url"`
	User     struct{ Login string } // empty if the account was deleted
	Created  time.Time              `json:"created_at"`
	Updated  time.Time              `json:"updated_at"`
}

func (m comment) comment() (Comment, error) {
	item, err := strconv.Atoi(m.IssueURL[strings.LastIndex(m.IssueURL, "/")+1:])
	if err != nil {
		return Comment{}, fmt.Errorf("comment %d has no item number", m.ID)
	}
	return Comment{m.ID, item, m.User.Login, clean(m.Body), m.Created, !m.Updated.Equal(m.Created)}, nil
}

// Comments lists the App's own comments on an item, oldest first. Text from other people is never returned,
// because anybody can copy Pit's marker.
func (c *Client) Comments(ctx context.Context, number int) ([]Comment, error) {
	return c.ownComments(ctx, c.path("/issues/%d/comments?per_page=100", number))
}

// AllComments lists the App's own comments in the whole repository, oldest first.
func (c *Client) AllComments(ctx context.Context) ([]Comment, error) {
	return c.ownComments(ctx, c.path("/issues/comments?sort=created&direction=asc&per_page=100"))
}

// ChangedComments lists all comments that are new or edited since a time, also those of the App.
// GitHub gives times in whole seconds, so an edit in the same second as the writing is not noticed.
func (c *Client) ChangedComments(ctx context.Context, since time.Time) (list []Comment, err error) {
	// Newest first, for the same reason as in Changed. Comments can be long, so the pages are short.
	q := url.Values{"sort": {"updated"}, "direction": {"desc"}, "per_page": {"50"}, "since": {since.UTC().Format(time.RFC3339)}}
	err = pages(ctx, c, c.path("/issues/comments?%s", q.Encode()), func(_ http.Header, page []comment) error {
		for _, m := range page {
			one, err := m.comment()
			if err != nil {
				return err
			}
			list = append(list, one)
		}
		return nil
	})
	return list, err
}

func (c *Client) ownComments(ctx context.Context, path string) (own []Comment, err error) {
	me, err := c.login(ctx)
	if err != nil {
		return nil, err
	}
	err = pages(ctx, c, path, func(_ http.Header, page []comment) error {
		for _, m := range page {
			if m.User.Login != me {
				continue
			}
			one, err := m.comment()
			if err != nil {
				return err
			}
			own = append(own, one)
		}
		return nil
	})
	return own, err
}

// login returns the name under which the App writes. People cannot have brackets in their name.
func (c *Client) login(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slug == "" {
		jwt, err := c.jwt(time.Now())
		if err != nil {
			return "", err
		}
		var app struct{ Slug string }
		if _, err := c.send(ctx, jwt, http.MethodGet, "/app", nil, &app); err != nil {
			return "", fmt.Errorf("read the App's name: %w", err)
		}
		if app.Slug == "" {
			return "", errors.New("GitHub sent no name for the App")
		}
		c.slug = app.Slug
	}
	return c.slug + "[bot]", nil
}

// CreateComment writes a new comment on an item. It then checks that the App would find it again. Otherwise Pit
// would write one comment after the other.
func (c *Client) CreateComment(ctx context.Context, number int, body string) error {
	me, err := c.login(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	wrong := me == c.notMe
	c.mu.Unlock()
	if wrong {
		return fmt.Errorf("GitHub does not show the App's comments under the name %s, so Pit cannot find them again", me)
	}
	var made comment
	path := c.path("/issues/%d/comments", number)
	if err := c.write(ctx, http.MethodPost, path, map[string]string{"body": body}, &made); err != nil {
		return err
	}
	if made.User.Login != me {
		c.mu.Lock()
		c.notMe, c.slug = me, "" // The App may have a new name. Read it again for the next try.
		c.mu.Unlock()
		return fmt.Errorf("the App wrote as %s, not as %s", made.User.Login, me)
	}
	return nil
}

// EditComment replaces the text of a comment.
func (c *Client) EditComment(ctx context.Context, id int64, body string) error {
	return c.write(ctx, http.MethodPatch, c.path("/issues/comments/%d", id), map[string]string{"body": body}, nil)
}

// DeleteComment removes a comment.
func (c *Client) DeleteComment(ctx context.Context, id int64) error {
	return c.write(ctx, http.MethodDelete, c.path("/issues/comments/%d", id), nil, nil)
}

// React puts a reaction on a comment of anybody. If the App did that before, nothing changes.
func (c *Client) React(ctx context.Context, id int64, content string) error {
	return c.write(ctx, http.MethodPost, c.path("/issues/comments/%d/reactions", id), map[string]string{"content": content}, nil)
}

const (
	writeGap      = time.Second
	writesPerHour = 400 // GitHub allows 500 for new content.
)

// write sends a change. It goes slower than GitHub's limits for new content.
func (c *Client) write(ctx context.Context, method, path string, in, out any) error {
	c.writing.Lock()
	defer c.writing.Unlock()
	now := time.Now()
	for len(c.writes) > 0 && now.Sub(c.writes[0]) >= time.Hour {
		c.writes = c.writes[1:]
	}
	if n := len(c.writes); n >= writesPerHour {
		return &Wait{For: time.Hour - now.Sub(c.writes[0]), Reason: "Pit's own limit for writing"}
	} else if n > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.WriteGap - now.Sub(c.writes[n-1])):
		}
	}
	c.writes = append(c.writes, time.Now())
	_, err := c.do(ctx, method, path, in, out)
	return err
}
