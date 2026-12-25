package github_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

func head(fake *githubtest.Server, number int) string {
	for _, it := range fake.Items() {
		if it.Number == number {
			return it.HeadSHA
		}
	}
	return ""
}

func TestMerge(t *testing.T) {
	c, fake := client(t)
	c.WriteGap = 0
	pr, base := head(fake, fake.Open("[skip ci]", true)), fake.Branches()["main"]
	made, err := c.Merge(t.Context(), "pit-tmp/x", base, pr, "Merge pull request #1")
	if err != nil {
		t.Fatal(err)
	}
	got := fake.Commit(made)
	if !slices.Equal(got.Parents, []string{base, pr}) || got.Message != "Merge pull request #1" || !strings.Contains(got.Tree, "tree of "+pr) {
		t.Fatalf("commit = %+v", got)
	}
	if b := fake.Branches(); !maps.Equal(b, map[string]string{"main": base}) {
		t.Fatalf("branches = %v", b)
	}
	fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		if len(runs) != 0 {
			t.Errorf("the merge started %+v", runs)
		}
		return runs
	})

	fake.Conflict(pr)
	if _, err := c.Merge(t.Context(), "pit-tmp/x", base, pr, "x"); !errors.Is(err, github.ErrConflict) {
		t.Fatalf("a conflict gives %v", err)
	}
	if _, err := c.Merge(t.Context(), "pit-tmp/x", base, base, "x"); !errors.Is(err, github.ErrNothingNew) {
		t.Fatalf("an old commit gives %v", err)
	}
	if b := fake.Branches(); len(b) != 1 {
		t.Fatalf("branches = %v", b)
	}
	if err := c.DeleteBranch(t.Context(), "pit-tmp/x"); err != nil {
		t.Fatalf("no branch to delete: %v", err)
	}
	fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete {
			w.WriteHeader(422)
			return true
		}
		return false
	})
	if err := c.CreateBranch(t.Context(), "pit/1-a", base); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteBranch(t.Context(), "pit/1-a"); err == nil {
		t.Fatal("the branch is still there, but there is no error")
	}
}

func TestRuns(t *testing.T) {
	c, fake := client(t)
	c.WriteGap = 0
	fake.SetWorkflows("ci.yml", "e2e.yml")
	base := fake.PushTo("main", "x") // This starts runs for the same commit on another branch.
	if err := c.CreateBranch(t.Context(), "pit/1-a", base); err != nil {
		t.Fatal(err)
	}
	fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		runs[2].Path += "@refs/heads/main"
		runs[2].Status, runs[2].Conclusion, runs[2].Attempt = "completed", "success", 2
		runs[3].Status = "completed"
		return runs
	})
	runs, err := c.Runs(t.Context(), "pit/1-a", base)
	if err != nil || len(runs) != 2 {
		t.Fatalf("Runs() = %+v, %v", runs, err)
	}
	if r := runs[0]; r.Workflow != "ci.yml" || r.Attempt != 2 || r.Result != "success" || r.URL == "" || r.Created.IsZero() {
		t.Errorf("run = %+v", r)
	}
	if r := runs[1]; r.Workflow != "e2e.yml" || r.Result != "unknown" {
		t.Errorf("run = %+v", r)
	}
	fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/runs") {
			w.Write([]byte(`{"total_count": 101, "workflow_runs": []}`))
			return true
		}
		return false
	})
	if _, err := c.Runs(t.Context(), "pit/1-a", base); err == nil {
		t.Error("a list that is not complete is no error")
	}
}
