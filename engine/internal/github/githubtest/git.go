package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Commit is a commit in the fake. A tree is only a name.
type Commit struct {
	SHA, Tree, Message string
	Parents            []string
}

// Run is a run of a workflow in the fake.
type Run struct {
	ID          int64
	Path        string // like .github/workflows/ci.yml
	Event       string
	Branch, SHA string
	Attempt     int
	Status      string // queued, in_progress or completed
	Conclusion  string
	created     time.Time
}

type gitState struct {
	commits   map[string]Commit
	branches  map[string]string
	conflicts map[string]bool // heads that do not merge
	workflows []string        // files that run on each push
	runs      []Run
}

// SetWorkflows says which files in .github/workflows run on each push. The default is ci.yml.
func (s *Server) SetWorkflows(files ...string) { s.git(func(g *gitState) { g.workflows = files }) }

// Conflict makes the merge of a commit impossible.
func (s *Server) Conflict(head string) { s.git(func(g *gitState) { g.conflicts[head] = true }) }

// Branches returns the newest commit of each branch.
func (s *Server) Branches() map[string]string {
	all := map[string]string{}
	s.git(func(g *gitState) {
		for name, sha := range g.branches {
			all[name] = sha
		}
	})
	return all
}

// Commit returns a commit.
func (s *Server) Commit(sha string) (c Commit) {
	s.git(func(g *gitState) { c = g.commits[sha] })
	return c
}

// PushTo adds a commit to a branch, as a person can do.
func (s *Server) PushTo(branch, message string) (made string) {
	s.git(func(g *gitState) {
		made = g.commit(sha(), message, g.branches[branch]).SHA
		g.move(branch, made, s.now)
	})
	return made
}

// Rewrite sets a branch to any commit, as a force push does. An empty one deletes it.
func (s *Server) Rewrite(branch, sha string) {
	s.git(func(g *gitState) {
		if g.branches[branch] = sha; sha == "" {
			delete(g.branches, branch)
		}
	})
}

// EditRuns changes the runs. The function returns the new list.
func (s *Server) EditRuns(change func([]Run) []Run) {
	s.git(func(g *gitState) { g.runs = change(slices.Clone(g.runs)) })
}

func (s *Server) git(f func(*gitState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.repo)
}

func newGit() gitState {
	g := gitState{commits: map[string]Commit{}, branches: map[string]string{}, conflicts: map[string]bool{}, workflows: []string{"ci.yml"}}
	g.branches[DefaultBranch] = g.commit(sha(), "first").SHA
	return g
}

func (g *gitState) commit(tree, message string, parents ...string) Commit {
	c := Commit{SHA: sha(), Tree: tree, Message: message, Parents: slices.DeleteFunc(parents, func(p string) bool { return p == "" })}
	g.commits[c.SHA] = c
	return c
}

// move sets a branch and starts the workflows.
func (g *gitState) move(branch, sha string, now time.Time) {
	g.branches[branch] = sha
	if strings.Contains(g.commits[sha].Message, "[skip ci]") {
		return
	}
	for _, w := range g.workflows {
		g.runs = append(g.runs, Run{
			ID: int64(len(g.runs) + 1), Path: ".github/workflows/" + w, Event: "push", Branch: branch, SHA: sha, Attempt: 1, Status: "queued", created: now,
		})
	}
}

// contains reports if a commit has another one in its history.
func (g *gitState) contains(sha, old string) bool {
	return sha == old || slices.ContainsFunc(g.commits[sha].Parents, func(p string) bool { return g.contains(p, old) })
}

func (s *Server) handleGit(mux *http.ServeMux) {
	const repo = "/repos/" + Repo
	g := &s.repo
	refuse := func(w http.ResponseWriter, code int, message string) {
		answer(w, code, map[string]any{"message": message})
	}
	show := func(c Commit) map[string]any {
		parents := []any{}
		for _, p := range c.Parents {
			parents = append(parents, map[string]any{"sha": p})
		}
		return map[string]any{"sha": c.SHA, "message": c.Message, "tree": map[string]any{"sha": c.Tree}, "parents": parents}
	}
	// The heads of pull requests are commits too.
	known := func(sha string) bool {
		if _, ok := g.commits[sha]; ok {
			return true
		}
		for _, it := range s.items {
			if it.IsPR && it.HeadSHA == sha {
				g.commits[sha] = Commit{SHA: sha, Tree: "tree of " + sha, Message: it.Title}
				return true
			}
		}
		return false
	}
	mux.HandleFunc("GET "+repo+"/git/ref/heads/{name...}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		sha, ok := g.branches[r.PathValue("name")]
		if !ok {
			refuse(w, 404, "Not Found")
			return
		}
		answer(w, 200, map[string]any{"object": map[string]any{"sha": sha}})
	}))
	mux.HandleFunc("GET "+repo+"/git/commits/{sha}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if !known(r.PathValue("sha")) {
			refuse(w, 404, "Not Found")
			return
		}
		answer(w, 200, show(g.commits[r.PathValue("sha")]))
	}))
	mux.HandleFunc("POST "+repo+"/git/commits", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Message, Tree string
			Parents       []string
		}
		json.NewDecoder(r.Body).Decode(&in)
		if slices.ContainsFunc(in.Parents, func(p string) bool { return !known(p) }) {
			refuse(w, 422, "Object does not exist")
			return
		}
		answer(w, 201, show(g.commit(in.Tree, in.Message, in.Parents...)))
	}))
	mux.HandleFunc("POST "+repo+"/git/refs", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Ref, SHA string }
		json.NewDecoder(r.Body).Decode(&in)
		name, ok := strings.CutPrefix(in.Ref, "refs/heads/")
		if _, exists := g.branches[name]; !ok || exists || !known(in.SHA) {
			refuse(w, 422, "Reference already exists")
			return
		}
		g.move(name, in.SHA, s.now)
		answer(w, 201, map[string]any{"ref": in.Ref})
	}))
	mux.HandleFunc("PATCH "+repo+"/git/refs/heads/{name...}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			SHA   string
			Force *bool
		}
		json.NewDecoder(r.Body).Decode(&in)
		name := r.PathValue("name")
		old, ok := g.branches[name]
		if !ok || in.Force == nil || *in.Force || !g.contains(in.SHA, old) {
			refuse(w, 422, "Update is not a fast forward")
			return
		}
		if old != in.SHA {
			g.move(name, in.SHA, s.now)
		}
		for _, it := range s.items {
			if it.IsPR && it.State == domain.Open && it.BaseBranch == name && g.contains(in.SHA, it.HeadSHA) {
				s.touch(it)
				it.State, it.MergedAt = domain.Merged, it.updated
			}
		}
		answer(w, 200, map[string]any{"object": map[string]any{"sha": in.SHA}})
	}))
	mux.HandleFunc("GET "+repo+"/compare/{range}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		old, sha, _ := strings.Cut(r.PathValue("range"), "...")
		status := "diverged"
		switch {
		case !known(old) || !known(sha):
			refuse(w, 404, "Not Found")
			return
		case old == sha:
			status = "identical"
		case g.contains(sha, old):
			status = "ahead"
		case g.contains(old, sha):
			status = "behind"
		}
		answer(w, 200, map[string]any{"status": status})
	}))
	mux.HandleFunc("DELETE "+repo+"/git/refs/heads/{name...}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := g.branches[r.PathValue("name")]; !ok {
			refuse(w, 422, "Reference does not exist")
			return
		}
		delete(g.branches, r.PathValue("name"))
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST "+repo+"/merges", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Base, Head string
			Message    string `json:"commit_message"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		base, ok := g.branches[in.Base]
		switch {
		case !ok || !known(in.Head):
			refuse(w, 404, "Not Found")
		case g.contains(base, in.Head):
			w.WriteHeader(204)
		case g.conflicts[in.Head]:
			refuse(w, 409, "Merge conflict")
		default:
			c := g.commit(fmt.Sprintf("%s + %s", g.commits[base].Tree, g.commits[in.Head].Tree), in.Message, base, in.Head)
			g.move(in.Base, c.SHA, s.now)
			answer(w, 201, map[string]any{"sha": c.SHA, "commit": show(c)})
		}
	}))
	mux.HandleFunc("GET "+repo+"/actions/runs", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list := []any{}
		for _, one := range g.runs {
			if q.Get("head_sha") != "" && one.SHA != q.Get("head_sha") || q.Get("branch") != "" && one.Branch != q.Get("branch") ||
				q.Get("event") != "" && one.Event != q.Get("event") {
				continue
			}
			m := map[string]any{
				"id": one.ID, "path": one.Path, "event": one.Event, "head_branch": one.Branch, "head_sha": one.SHA, "run_attempt": one.Attempt,
				"status": one.Status, "conclusion": nil, "created_at": one.created, "html_url": "https://github.com/" + Repo + "/actions/runs/" + strconv.FormatInt(one.ID, 10),
			}
			if one.Conclusion != "" {
				m["conclusion"] = one.Conclusion
			}
			list = append(list, m)
		}
		answer(w, 200, map[string]any{"total_count": len(list), "workflow_runs": list})
	}))
}
