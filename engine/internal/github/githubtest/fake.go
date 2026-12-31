// Package githubtest is a small GitHub server for tests. It has its own clock, real pages and planned faults.
package githubtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
)

// Repo is the name of the repository in the fake.
const Repo = "Owner/Repo"

// DefaultBranch is the default branch of the fake.
const DefaultBranch = "main"

// Author is the person who opens everything in the fake.
const Author = "author"

// AppID is the App that the fake accepts.
const AppID = "42"

// PageSize is small, so that tests read several pages.
const PageSize = 3

// Key is a private key for tests. It is made new for each run.
var Key = sync.OnceValue(func() []byte {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
})

type item struct {
	domain.Item
	updated time.Time
	files   []File
	fork    bool
}

// File is a file that a pull request changes.
type File struct{ Name, Previous string }

// Bot is the name under which the App writes.
const Bot = "pit-test[bot]"

// Comment is a comment on an issue or pull request.
type Comment struct {
	ID     int64
	Item   int
	Author string
	Body   string

	Reactions []string // of the App, in the order in which they came

	created, updated time.Time
}

// Server holds the state. Its methods are safe for use by many goroutines.
type Server struct {
	URL     string
	Private atomic.Bool            // the repository is private
	Hide    atomic.Bool            // The lists of files leave out the last one.
	Readme  atomic.Pointer[string] // the Markdown of the README. Nil: there is none

	mu     sync.Mutex
	repo   gitState
	now    time.Time
	items  map[int]*item
	next   int
	fault  func(w http.ResponseWriter, r *http.Request) bool // true: the request was answered
	before func(r *http.Request)                             // runs before a request, without the lock
	tokens map[string]bool                                   // the valid ones

	comments []Comment // oldest first
	nextID   int64
	bot      string // the name that new comments of the App get
	delay    int    // how many lists do not show the newest comment yet
	seen     []string
	checks   []CheckRun // oldest first
}

// New starts a server. Its clock is far ahead of the local one.
func New(t *testing.T) *Server {
	s := &Server{now: time.Date(2031, 5, 1, 12, 0, 0, 0, time.UTC), items: map[int]*item{}, tokens: map[string]bool{}, bot: Bot, repo: newGit()}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.URL = server.URL
	return s
}

// Advance moves the clock of the server.
func (s *Server) Advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
}

// Open creates an issue or pull request and returns its number.
func (s *Server) Open(title string, isPR bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	it := &item{Item: domain.Item{Number: s.next, IsPR: isPR, State: domain.Open, Title: title, Author: Author}}
	if isPR {
		it.Head = domain.Head{HeadSHA: sha(), BaseBranch: DefaultBranch}
	}
	s.items[s.next] = it
	s.touch(it)
	return s.next
}

// Edit changes an item and its update time.
func (s *Server) Edit(number int, change func(*domain.Item)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it, ok := s.items[number]; ok {
		was := it.State
		change(&it.Item)
		s.touch(it)
		if it.State == domain.Merged && was != domain.Merged {
			it.MergedAt = it.updated
		}
	}
}

// PushSilently changes the head of a pull request but not its update time.
func (s *Server) PushSilently(number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[number].HeadSHA = sha()
}

// Push changes the head of a pull request.
func (s *Server) Push(number int) { s.Edit(number, func(it *domain.Item) { it.HeadSHA = sha() }) }

// Change sets the files that a pull request changes, and its head.
func (s *Server) Change(number int, files ...File) {
	s.Edit(number, func(it *domain.Item) { it.HeadSHA = sha() })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[number].files = files
}

// Fork moves the commits of a pull request to another repository.
func (s *Server) Fork(number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[number].fork = true
}

// Delete removes an item. GitHub does not show this as a change.
func (s *Server) Delete(number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, number)
}

// AddComment writes a comment as somebody.
func (s *Server) AddComment(number int, author, body string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addComment(number, author, body)
}

func (s *Server) addComment(number int, author, body string) int64 {
	s.nextID++
	s.touch(s.items[number])
	s.comments = append(s.comments, Comment{ID: s.nextID, Item: number, Author: author, Body: body, created: s.now, updated: s.now})
	return s.nextID
}

// EditComment changes the text of any comment, as its author or a maintainer can do.
func (s *Server) EditComment(id int64, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.editComment(slices.IndexFunc(s.comments, func(c Comment) bool { return c.ID == id }), body)
}

func (s *Server) editComment(i int, body string) {
	s.touch(s.items[s.comments[i].Item])
	s.comments[i].Body, s.comments[i].updated = body, s.now
}

// DelayComments hides the newest comment in the next lists. GitHub does not promise to show it at once.
func (s *Server) DelayComments(lists int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = lists
}

// WriteAs changes the name that new comments of the App get, without a new name in the App's own data.
func (s *Server) WriteAs(login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bot = login
}

// RemoveComment deletes a comment, as a maintainer can do.
func (s *Server) RemoveComment(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.comments = slices.DeleteFunc(s.comments, func(c Comment) bool { return c.ID == id })
}

// Comments returns all comments on an item, oldest first.
func (s *Server) Comments(number int) (list []Comment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.comments {
		if c.Item == number {
			c.Reactions = slices.Clone(c.Reactions)
			list = append(list, c)
		}
	}
	return list
}

// Reaction returns the reactions on the newest command on an item.
func (s *Server) Reaction(number int) string {
	list := s.Comments(number)
	for _, c := range slices.Backward(list) {
		if strings.HasPrefix(c.Body, "/pit") {
			return strings.Join(c.Reactions, " ")
		}
	}
	return "no command"
}

// Items returns the current content of everything, ordered by number.
func (s *Server) Items() (list []domain.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.items {
		one := it.Item
		one.MergedAt = time.Time{} // Pit does not keep it with the item.
		list = append(list, one)
	}
	slices.SortFunc(list, func(a, b domain.Item) int { return a.Number - b.Number })
	return list
}

// Fault answers requests in place of the server when it returns true. Nil removes it.
func (s *Server) Fault(f func(w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = f
}

// Before runs a function at the start of each request. It can change the server. Nil removes it.
func (s *Server) Before(f func(r *http.Request)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = f
}

// Requests returns the method and path of all requests so far.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func (s *Server) touch(it *item) {
	s.now = s.now.Add(time.Minute)
	it.updated = s.now
}

func sha() string {
	b := make([]byte, 20)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	before := s.before
	s.mu.Unlock()
	if before != nil {
		before(r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, r.Method+" "+r.URL.Path)
	w.Header().Set("Date", s.now.Format(http.TimeFormat))
	if s.fault != nil && s.fault(w, r) {
		return
	}
	s.Do(w, r)
}

// Do handles a request without faults. Only a Fault may call it, because the lock is held there.
func (s *Server) Do(w http.ResponseWriter, r *http.Request) {
	const repo = "/repos/" + Repo
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+repo+"/installation", asApp(func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"id": 7})
	}))
	mux.HandleFunc("POST /app/installations/7/access_tokens", asApp(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Repositories []string }
		json.NewDecoder(r.Body).Decode(&in)
		if _, name, _ := strings.Cut(Repo, "/"); !slices.Equal(in.Repositories, []string{name}) {
			answer(w, 422, map[string]any{"message": "the token is not limited to one repository"})
			return
		}
		token := sha()
		s.tokens[token] = true
		answer(w, 201, map[string]any{"token": token})
	}))
	mux.HandleFunc("GET "+repo, s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"full_name": Repo, "default_branch": DefaultBranch, "private": s.Private.Load()})
	}))
	mux.HandleFunc("GET "+repo+"/readme", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		text := s.Readme.Load()
		if text == nil {
			answer(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		if r.Header.Get("Accept") != "application/vnd.github.html+json" {
			answer(w, 200, map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(*text))})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.github.html; charset=utf-8")
		fmt.Fprintf(w, `<div id="file" class="md" data-path="README.md"><article class="markdown-body">%s</article></div>`, HTML(*text))
	}))
	mux.HandleFunc("GET "+repo+"/issues", s.signedIn(s.listIssues))
	mux.HandleFunc("GET "+repo+"/pulls", s.signedIn(s.listPulls))
	mux.HandleFunc("GET "+repo+"/issues/{number}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if it := s.find(r); it != nil {
			m := issueMap(it)
			if r.Header.Get("Accept") == "application/vnd.github.full+json" {
				m["body_html"] = HTML(it.Body)
			}
			answer(w, 200, m)
			return
		}
		answer(w, 410, map[string]any{"message": "This issue was deleted"})
	}))
	mux.HandleFunc("GET "+repo+"/pulls/{number}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if it := s.find(r); it != nil && it.IsPR {
			answer(w, 200, pull(it))
			return
		}
		answer(w, 404, map[string]any{"message": "Not Found"})
	}))
	mux.HandleFunc("GET "+repo+"/pulls/{number}/files", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		it := s.find(r)
		if it == nil || !it.IsPR {
			answer(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		files := it.files
		if s.Hide.Load() {
			files = files[:len(files)-1]
		}
		page(w, r, s.URL, files, func(f File) any {
			m := map[string]any{"filename": f.Name}
			if f.Previous != "" {
				m["previous_filename"] = f.Previous
			}
			return m
		})
	}))
	mux.HandleFunc("GET /app", asApp(func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"slug": strings.TrimSuffix(Bot, "[bot]")})
	}))
	mux.HandleFunc("GET "+repo+"/issues/{number}/comments", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		it := s.find(r)
		if it == nil {
			answer(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		s.listComments(w, r, func(c Comment) bool { return c.Item == it.Number })
	}))
	mux.HandleFunc("GET "+repo+"/issues/comments", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		s.listComments(w, r, func(Comment) bool { return true })
	}))
	mux.HandleFunc("POST "+repo+"/issues/{number}/comments", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		it := s.find(r)
		if it == nil {
			answer(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		id := s.addComment(it.Number, s.bot, body(r))
		answer(w, 201, map[string]any{"id": id, "user": map[string]any{"login": s.bot}})
	}))
	mux.HandleFunc("PATCH "+repo+"/issues/comments/{id}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if i := s.ownComment(r); i >= 0 {
			s.editComment(i, body(r))
			answer(w, 200, map[string]any{})
			return
		}
		answer(w, 404, map[string]any{"message": "Not Found"})
	}))
	mux.HandleFunc("DELETE "+repo+"/issues/comments/{id}", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if i := s.ownComment(r); i >= 0 {
			s.comments = slices.Delete(s.comments, i, i+1)
			w.WriteHeader(204)
			return
		}
		answer(w, 404, map[string]any{"message": "Not Found"})
	}))
	mux.HandleFunc("POST "+repo+"/issues/comments/{id}/reactions", s.signedIn(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Content string }
		json.NewDecoder(r.Body).Decode(&in)
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		i := slices.IndexFunc(s.comments, func(c Comment) bool { return c.ID == id })
		switch {
		case i < 0:
			answer(w, 404, map[string]any{"message": "Not Found"})
		case in.Content != "+1" && in.Content != "confused": // GitHub knows more, but Pit uses only these.
			answer(w, 422, map[string]any{"message": "Validation Failed"})
		case slices.Contains(s.comments[i].Reactions, in.Content):
			answer(w, 200, map[string]any{"content": in.Content})
		default: // This changes no update time.
			s.comments[i].Reactions = append(s.comments[i].Reactions, in.Content)
			answer(w, 201, map[string]any{"content": in.Content})
		}
	}))
	s.handleGit(mux)
	s.handleChecks(mux)
	mux.ServeHTTP(w, r)
}

func body(r *http.Request) string {
	var in struct{ Body string }
	json.NewDecoder(r.Body).Decode(&in)
	return in.Body
}

func (s *Server) ownComment(r *http.Request) int {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return slices.IndexFunc(s.comments, func(c Comment) bool { return c.ID == id && c.Author == Bot })
}

func (s *Server) listComments(w http.ResponseWriter, r *http.Request, want func(Comment) bool) {
	var list []Comment
	late := s.nextID + 1
	if s.delay > 0 {
		s.delay--
		late = s.nextID
	}
	q := r.URL.Query()
	since, _ := time.Parse(time.RFC3339, q.Get("since"))
	for _, c := range s.comments {
		if want(c) && c.ID < late && !c.updated.Before(since) {
			list = append(list, c)
		}
	}
	if q.Get("sort") == "updated" && q.Get("direction") == "desc" {
		slices.SortStableFunc(list, func(a, b Comment) int { return b.updated.Compare(a.updated) })
	}
	page(w, r, s.URL, list, func(c Comment) any {
		return map[string]any{
			"id": c.ID, "body": c.Body, "user": map[string]any{"login": c.Author},
			"created_at": c.created, "updated_at": c.updated,
			"issue_url": fmt.Sprintf("%s/repos/%s/issues/%d", s.URL, Repo, c.Item),
		}
	})
}

// RevokeTokens makes all tokens invalid.
func (s *Server) RevokeTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tokens)
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// asApp accepts only a correct JWT of the App. It compares with the local clock, because the client uses it too.
func asApp(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := checkJWT(bearer(r)); err != nil {
			answer(w, 401, map[string]any{"message": err.Error()})
			return
		}
		next(w, r)
	}
}

func checkJWT(token string) error {
	unsigned, sig, _ := cutLast(token, ".")
	_, payload, _ := strings.Cut(unsigned, ".")
	signature, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return err
	}
	block, _ := pem.Decode(Key())
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(unsigned))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], signature); err != nil {
		return err
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return err
	}
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	if err := json.Unmarshal(data, &claims); err != nil {
		return err
	}
	now := time.Now().Unix()
	if claims.Iss != AppID || claims.Iat > now || claims.Exp <= now || claims.Exp > now+600 {
		return fmt.Errorf("wrong claims %+v", claims)
	}
	return nil
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func (s *Server) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.tokens[bearer(r)] {
			answer(w, 401, map[string]any{"message": "Bad credentials"})
			return
		}
		next(w, r)
	}
}

func (s *Server) find(r *http.Request) *item {
	n, _ := strconv.Atoi(r.PathValue("number"))
	return s.items[n]
}

func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, _ := time.Parse(time.RFC3339, q.Get("since"))
	var list []*item
	for _, it := range s.items {
		if (q.Get("state") == "all" || it.State == domain.Open) && !it.updated.Before(since) {
			list = append(list, it)
		}
	}
	slices.SortFunc(list, func(a, b *item) int {
		if q.Get("sort") == "updated" {
			if q.Get("direction") == "asc" {
				return a.updated.Compare(b.updated)
			}
			return b.updated.Compare(a.updated)
		}
		return b.Number - a.Number
	})
	page(w, r, s.URL, list, issue)
}

func (s *Server) listPulls(w http.ResponseWriter, r *http.Request) {
	var list []*item
	for _, it := range s.items {
		if it.IsPR && it.State == domain.Open {
			list = append(list, it)
		}
	}
	slices.SortFunc(list, func(a, b *item) int { return a.Number - b.Number })
	page(w, r, s.URL, list, pull)
}

func page[T any](w http.ResponseWriter, r *http.Request, base string, list []T, show func(T) any) {
	q := r.URL.Query()
	n, _ := strconv.Atoi(q.Get("page"))
	n = max(n, 1)
	start, end := min((n-1)*PageSize, len(list)), min(n*PageSize, len(list))
	if end < len(list) {
		q.Set("page", strconv.Itoa(n+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next", <%s/x>; rel="last"`, base, r.URL.Path, q.Encode(), base))
	}
	out := []any{}
	for _, it := range list[start:end] {
		out = append(out, show(it))
	}
	answer(w, 200, out)
}

func issue(it *item) any { return issueMap(it) }

func issueMap(it *item) map[string]any {
	m := map[string]any{"number": it.Number, "title": it.Title, "body": it.Body, "state": "closed", "user": map[string]any{"login": it.Author}}
	if it.Body == "" {
		m["body"] = nil
	}
	if it.State == domain.Open {
		m["state"] = "open"
	}
	if it.Rejected {
		m["state_reason"] = "not_planned"
	}
	if it.IsPR {
		pr := map[string]any{"merged_at": nil}
		if it.State == domain.Merged {
			pr["merged_at"] = it.MergedAt
		}
		m["pull_request"] = pr
	}
	return m
}

func pull(it *item) any {
	from := 1
	if it.fork {
		from = 2
	}
	return map[string]any{
		"number": it.Number, "draft": it.Draft, "changed_files": len(it.files),
		"head": map[string]any{"sha": it.HeadSHA, "repo": map[string]any{"id": from}},
		"base": map[string]any{"ref": it.BaseBranch, "repo": map[string]any{"id": 1}},
	}
}

func answer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
