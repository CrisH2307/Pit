package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrConflict means that the two sides change the same lines.
var ErrConflict = errors.New("a text conflict")

// errConflictAnswer is the status 409. It is a text conflict only as the answer to a merge.
var errConflictAnswer = errors.New("conflict")

// ErrNothingNew means that the base has all commits already.
var ErrNothingNew = errors.New("there is nothing to merge")

// noRun in a message tells GitHub Actions not to start for the commit.
const noRun = "Temporary merge by Pit [skip ci]"

// Branch returns the newest commit of a branch, or ErrNotFound.
func (c *Client) Branch(ctx context.Context, name string) (sha string, err error) {
	var ref struct{ Object struct{ SHA string } }
	if _, err := c.do(ctx, http.MethodGet, c.path("/git/ref/heads/%s", name), nil, &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", errors.New("GitHub sent no commit for a branch")
	}
	return ref.Object.SHA, nil
}

// CreateBranch makes a new branch. This starts the workflows that run on it.
func (c *Client) CreateBranch(ctx context.Context, name, sha string) error {
	return c.write(ctx, http.MethodPost, c.path("/git/refs"), map[string]string{"ref": "refs/heads/" + name, "sha": sha}, nil)
}

// DeleteBranch removes a branch. It is no error if there is none.
func (c *Client) DeleteBranch(ctx context.Context, name string) error {
	err := c.write(ctx, http.MethodDelete, c.path("/git/refs/heads/%s", name), nil, nil)
	if err == nil {
		return nil
	}
	if _, now := c.Branch(ctx, name); errors.Is(now, ErrNotFound) {
		return nil
	}
	return err
}

type gitCommit struct {
	SHA  string
	Tree struct{ SHA string }
}

// Merge makes a merge commit of two commits, first the base. The commit is on no branch, so nothing runs for it yet.
//
// GitHub can only merge into a branch, so this needs a temporary one that does not exist. After a crash, it can be left
// over.
func (c *Client) Merge(ctx context.Context, temporary, base, head, message string) (sha string, err error) {
	var old, start, made gitCommit
	if _, err := c.do(ctx, http.MethodGet, c.path("/git/commits/%s", base), nil, &old); err != nil {
		return "", fmt.Errorf("read the base: %w", err)
	}
	if start, err = c.commit(ctx, noRun, old.Tree.SHA, base); err != nil {
		return "", err
	}
	if err := c.CreateBranch(ctx, temporary, start.SHA); err != nil {
		return "", err
	}
	defer func() {
		if gone := c.DeleteBranch(ctx, temporary); err == nil && gone != nil {
			sha, err = "", gone
		}
	}()
	var merged struct{ Commit gitCommit }
	in := map[string]string{"base": temporary, "head": head, "commit_message": noRun}
	switch err := c.write(ctx, http.MethodPost, c.path("/merges"), in, &merged); {
	case errors.Is(err, errConflictAnswer):
		return "", ErrConflict
	case err != nil:
		return "", fmt.Errorf("merge: %w", err)
	case merged.Commit.Tree.SHA == "":
		return "", ErrNothingNew
	}
	if made, err = c.commit(ctx, message, merged.Commit.Tree.SHA, base, head); err != nil {
		return "", err
	}
	return made.SHA, nil
}

func (c *Client) commit(ctx context.Context, message, tree string, parents ...string) (made gitCommit, err error) {
	in := map[string]any{"message": message, "tree": tree, "parents": parents}
	if err := c.write(ctx, http.MethodPost, c.path("/git/commits"), in, &made); err != nil {
		return made, fmt.Errorf("make a commit: %w", err)
	}
	if made.SHA == "" {
		return made, errors.New("GitHub sent no name for a commit")
	}
	return made, nil
}

// Run is one run of a workflow in GitHub Actions.
type Run struct {
	ID       int64
	Workflow string // the file in .github/workflows, like ci.yml
	Attempt  int    // More than 1: somebody started it again.
	Result   string // like success, failure or cancelled. Empty: it is not finished.
	Created  time.Time
	URL      string
}

// Runs lists the runs that a push of this commit to this branch started. The same commit can also be on other branches.
func (c *Client) Runs(ctx context.Context, branch, sha string) (list []Run, err error) {
	type run struct {
		ID         int64
		Path       string
		Event      string
		Branch     string `json:"head_branch"`
		SHA        string `json:"head_sha"`
		Attempt    int    `json:"run_attempt"`
		Status     string
		Conclusion string
		Created    time.Time `json:"created_at"`
		URL        string    `json:"html_url"`
	}
	path := c.path("/actions/runs?%s", url.Values{"head_sha": {sha}, "branch": {branch}, "event": {"push"}, "per_page": {"100"}}.Encode())
	var all struct {
		Total int   `json:"total_count"`
		Runs  []run `json:"workflow_runs"`
	}
	if _, err := c.do(ctx, http.MethodGet, path, nil, &all); err != nil {
		return nil, err
	}
	if all.Total > len(all.Runs) {
		// Nobody has so many. A part of the list could hide a failure.
		return nil, fmt.Errorf("GitHub lists only %d of %d runs", len(all.Runs), all.Total)
	}
	for _, r := range all.Runs {
		if r.SHA != sha || r.Branch != branch || r.Event != "push" {
			continue
		}
		file, _, _ := strings.Cut(r.Path, "@")
		one := Run{ID: r.ID, Workflow: strings.TrimPrefix(file, ".github/workflows/"), Attempt: r.Attempt, Created: r.Created, URL: r.URL}
		if r.Status == "completed" {
			if one.Result = r.Conclusion; one.Result == "" {
				one.Result = "unknown"
			}
		}
		list = append(list, one)
	}
	return list, nil
}

// MoveBranch sets a branch to a commit that contains its newest one. Otherwise GitHub refuses it.
func (c *Client) MoveBranch(ctx context.Context, name, sha string) error {
	return c.write(ctx, http.MethodPatch, c.path("/git/refs/heads/%s", name), map[string]any{"sha": sha, "force": false}, nil)
}

// Contains reports if a commit has an older one in its history, or if they are the same.
func (c *Client) Contains(ctx context.Context, sha, old string) (bool, error) {
	var all struct{ Status string }
	_, err := c.do(ctx, http.MethodGet, c.path("/compare/%s...%s?per_page=1", old, sha), nil, &all)
	if errors.Is(err, ErrNotFound) { // They have nothing in common.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return all.Status == "ahead" || all.Status == "identical", nil
}
