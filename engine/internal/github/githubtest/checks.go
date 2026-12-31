package githubtest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
)

// CheckRun is a line in the checks box of a commit.
type CheckRun struct {
	ID                    int64
	SHA, Name, Conclusion string
	Title, Summary        string
	App                   int64
}

// CheckRuns returns all lines on a commit, oldest first.
func (s *Server) CheckRuns(sha string) (list []CheckRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.checks {
		if c.SHA == sha {
			list = append(list, c)
		}
	}
	return list
}

// AddCheckRun writes a line as any App, or changes the one with the same ID.
func (s *Server) AddCheckRun(c CheckRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.checks, func(old CheckRun) bool { return old.ID == c.ID }); i >= 0 {
		s.checks[i] = c
		return
	}
	s.nextID++
	c.ID = s.nextID
	s.checks = append(s.checks, c)
}

func (s *Server) handleChecks(mux *http.ServeMux) {
	const repo = "/repos/" + Repo
	type input struct {
		Name       string
		SHA        string `json:"head_sha"`
		Conclusion string
		Output     struct{ Title, Summary string }
	}
	mux.HandleFunc("GET "+repo+"/commits/{sha}/check-runs", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		runs := []any{}
		for _, c := range s.checks {
			if c.SHA == r.PathValue("sha") && c.Name == q.Get("check_name") && strconv.FormatInt(c.App, 10) == q.Get("app_id") {
				runs = append(runs, map[string]any{
					"id": c.ID, "conclusion": c.Conclusion, "app": map[string]any{"id": c.App},
					"output": map[string]any{"title": c.Title, "summary": c.Summary},
				})
			}
		}
		answer(w, 200, map[string]any{"total_count": len(runs), "check_runs": runs})
	}))
	mux.HandleFunc("POST "+repo+"/check-runs", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in input
		json.NewDecoder(r.Body).Decode(&in)
		app, _ := strconv.ParseInt(AppID, 10, 64)
		s.nextID++
		s.checks = append(s.checks, CheckRun{s.nextID, in.SHA, in.Name, in.Conclusion, in.Output.Title, in.Output.Summary, app})
		answer(w, 201, map[string]any{"id": s.nextID})
	}))
	mux.HandleFunc("PATCH "+repo+"/check-runs/{id}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		i := slices.IndexFunc(s.checks, func(c CheckRun) bool { return c.ID == id })
		if i < 0 {
			answer(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		var in input
		json.NewDecoder(r.Body).Decode(&in)
		s.checks[i].Conclusion, s.checks[i].Title, s.checks[i].Summary = in.Conclusion, in.Output.Title, in.Output.Summary
		answer(w, 200, map[string]any{"id": id})
	}))
}
