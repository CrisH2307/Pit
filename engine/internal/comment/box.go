package comment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

// LineName is what GitHub shows at the start of the line. Pit finds its line by this name.
const LineName = "Pit"

// noBoxFor is the wait after GitHub refused a line. Without it, each refused write would ask for one more look, and
// that look would write again.
const noBoxFor = time.Hour

// Checks is the part of GitHub that the line needs.
type Checks interface {
	CheckLine(ctx context.Context, sha, name string) (github.CheckLine, error)
	WriteCheckLine(ctx context.Context, sha, name string, line github.CheckLine) error
}

// Box shows the requirements and the open warnings of a pull request as a line in its checks box. An App that was
// created before this line existed does not have the permission for it. Pit then works without the line.
func Box(gh Checks, db *store.Store, log *slog.Logger) jobs.Handler {
	var refused atomic.Pointer[time.Time]
	nothing := func(pgx.Tx) error { return nil }
	return func(ctx context.Context, j *store.Job) (func(pgx.Tx) error, error) {
		if at := refused.Load(); at != nil && time.Since(*at) < noBoxFor {
			return nothing, nil
		}
		view, err := load(ctx, db, j.WorkItemID, nil)
		if err != nil {
			return nil, err
		}
		if !view.IsPR || view.State != domain.Open || view.HeadSHA == "" {
			return nothing, nil
		}
		if first, err := db.FirstWithHead(ctx, j.WorkItemID, view.HeadSHA); err != nil {
			return nil, err
		} else if !first {
			return nothing, nil
		}
		wrote, err := showLine(ctx, gh, view, func() error { return db.BeforeWrite(ctx, j, writeTime, checkAfter) })
		if errors.Is(err, github.ErrForbidden) {
			now := time.Now()
			refused.Store(&now)
			log.Warn("Pit cannot show its line in the checks box. Give the App the permission Checks: Read and write, accept it, and restart Pit. The rest works without it", "error", err)
			return nothing, nil
		}
		if err != nil {
			return nil, err
		}
		return func(tx pgx.Tx) error {
			if wrote { // A worker that lost its job can still write late, so look again. After the comment, the look comes here.
				return store.RequestLater(ctx, tx, j.WorkItemID, store.Check, checkAfter)
			}
			return nil
		}, nil
	}
}

func showLine(ctx context.Context, gh Checks, v View, mayWrite func() error) (wrote bool, err error) {
	want := line(v)
	have, err := gh.CheckLine(ctx, v.HeadSHA, LineName)
	if err != nil {
		return false, err
	}
	if want.ID = have.ID; have == want {
		return false, nil
	}
	if err := mayWrite(); err != nil {
		return false, err
	}
	return true, gh.WriteCheckLine(ctx, v.HeadSHA, LineName, want)
}

// line is what the box shows. It never says that there is no warning, because the AI can miss a clash.
func line(v View) github.CheckLine {
	title := "No requirement linked"
	switch len(v.Links) {
	case 0:
	case 1:
		title = fmt.Sprintf("Requirement #%d: %s", v.Links[0].Issue, short(v.Links[0]))
	default:
		ready := 0
		for _, l := range v.Links {
			if s := short(l); s == "active" || s == "approved" {
				ready++
			}
		}
		title = fmt.Sprintf("%d requirements, %d active or approved", len(v.Links), ready)
	}
	open := map[int64]bool{} // Two linked issues can have the same warning.
	for _, l := range v.Links {
		for _, w := range l.Warnings {
			if !w.Dismissed {
				open[w.Number] = true
			}
		}
	}
	if len(open) == 1 {
		title += ", 1 open warning"
	} else if len(open) > 1 {
		title += fmt.Sprintf(", %d open warnings", len(open))
	}
	return github.CheckLine{
		Neutral: true, Title: title,
		Summary: strings.TrimSpace(pull(v, maxRules)) + "\n\nThis line only informs and does not block the merge. The AI can miss a clash.",
	}
}

// short is state without its explanation, because the line has little room.
func short(l store.Link) string {
	switch r := l.Requirement; {
	case !l.Known:
		return "not found"
	case r != nil && !r.Active && !l.SameText:
		return "changed"
	case r != nil && !r.Active && !r.Approved && r.Reason == "":
		return "not approved yet"
	}
	return state(l)
}
