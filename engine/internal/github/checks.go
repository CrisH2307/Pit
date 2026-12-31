package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// CheckLine is one line of the App in the checks box of a pull request.
type CheckLine struct {
	ID      int64 // 0 if there is none
	Neutral bool  // GitHub shows it as finished and grey.
	Title   string
	Summary string // Markdown on the page behind the line
}

type checkRun struct {
	ID         int64
	Conclusion string
	App        struct{ ID int64 }
	Output     struct{ Title, Summary string }
}

// CheckLine returns the App's newest line with this name on a commit. The ID is 0 if there is none.
func (c *Client) CheckLine(ctx context.Context, sha, name string) (line CheckLine, err error) {
	q := url.Values{"check_name": {name}, "app_id": {c.appID}, "filter": {"latest"}, "per_page": {"100"}}
	var all struct {
		Runs []checkRun `json:"check_runs"`
	}
	if _, err := c.do(ctx, http.MethodGet, c.path("/commits/%s/check-runs?%s", sha, q.Encode()), nil, &all); err != nil {
		return line, err
	}
	for _, r := range all.Runs {
		if strconv.FormatInt(r.App.ID, 10) == c.appID && r.ID > line.ID {
			line = CheckLine{r.ID, r.Conclusion == "neutral", r.Output.Title, r.Output.Summary}
		}
	}
	return line, nil
}

// WriteCheckLine makes a new grey line on a commit, or changes the one with the ID. Grey counts as passed for GitHub, so
// it stops no merge.
func (c *Client) WriteCheckLine(ctx context.Context, sha, name string, line CheckLine) error {
	in := map[string]any{
		"name": name, "status": "completed", "conclusion": "neutral",
		"output": map[string]string{"title": line.Title, "summary": line.Summary},
	}
	if line.ID != 0 {
		return c.write(ctx, http.MethodPatch, c.path("/check-runs/%d", line.ID), in, nil)
	}
	in["head_sha"] = sha
	if err := c.write(ctx, http.MethodPost, c.path("/check-runs"), in, nil); err != nil {
		return fmt.Errorf("make a line in the checks box: %w", err)
	}
	return nil
}
