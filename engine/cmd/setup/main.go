// Command setup shows a page that creates the GitHub App and writes the settings of Pit. The script ./setup starts it.
//
// It handles a private key, so only this computer can open the page, and only with the secret address from the
// terminal. It never overwrites a file.
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/policy"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "setup:", err)
		os.Exit(1)
	}
}

// The files in the folder of the settings. The script makes the file .env out of the last one.
const (
	keyFile    = "app.pem"
	policyFile = "policy.json"
	aiKeyFile  = "ai-key"
	envFile    = "setup.env"
)

func run(ctx context.Context, getenv func(string) string, out io.Writer) error {
	dir, port := getenv("PIT_SETUP_DIR"), getenv("PIT_SETUP_PORT")
	if dir == "" || port == "" {
		return errors.New("start this program with the script ./setup")
	}
	// Docker sends only the requests of this computer to this address.
	l, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return err
	}
	defer l.Close()
	s, err := newSetup(dir, port)
	if err != nil {
		return err
	}
	return s.serve(ctx, l, out)
}

func (s *setup) serve(ctx context.Context, l net.Listener, out io.Writer) error {
	fmt.Fprintf(out, "Open this address in your browser:\n\n  %s/\n\nIt works only on this computer. Press Ctrl+C to stop.\n", s.address())
	server := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(l) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		return errors.New("stopped before the end")
	case <-s.done:
	}
	fmt.Fprintf(out, "\nThe App exists. Install it on your repository:\n\n  %s\n", s.install)
	end, cancel := context.WithTimeout(ctx, 5*time.Second) // The last page must reach the browser.
	defer cancel()
	// All files are there, so a browser that keeps a connection open does not make this an error.
	if server.Shutdown(end) != nil {
		server.Close()
	}
	return nil
}

// setup is one run of the page.
type setup struct {
	dir, port string
	secret    string // part of the address, so that no other website and no other program can use the page
	github    string // the addresses of GitHub. Only tests change them.
	api       string
	done      chan struct{}

	mu       sync.Mutex
	state    string // proves that a code belongs to the newest form. Empty: no form was sent, or the setup is finished
	form     form
	app      *app // what GitHub created, if the files could not be written yet. GitHub gives the key only once
	finished bool
	install  string // the address where people install the App, set before done closes
}

func newSetup(dir, port string) (*setup, error) {
	for _, name := range []string{keyFile, policyFile, aiKeyFile, envFile} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return nil, fmt.Errorf("the file %s exists already. Setup never overwrites a file. Move it away to start again", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return &setup{
		dir: dir, port: port, secret: rand.Text(), github: "https://github.com", api: "https://api.github.com",
		done: make(chan struct{}),
	}, nil
}

func (s *setup) address() string { return "http://127.0.0.1:" + s.port + "/" + s.secret }

// form is what the person typed.
type form struct {
	Repo, Approvers                string
	Organization, Private, Readme  bool
	AI                             bool
	Address, Model, Answers, AIKey string
	InputPrice, OutputPrice        string
	Budget, MaxOutput              string
}

//go:embed page.html
var pageText string

var pages = template.Must(template.New("page").Parse(pageText))

// view is what a page shows. Exactly one of the parts is set.
type view struct {
	Error    string
	Form     *form
	Confirm  *confirm
	Finished *finished
}

type confirm struct {
	Form             form
	Target, Manifest string
	Back             string
	Approvers        []string
}

type finished struct{ Repo, Install string }

func (s *setup) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "strict-origin") // GitHub may want to know which website sent the form. It does not get the secret.
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; "+
		"form-action 'self' "+s.github)
	// Another name for this computer could be a trick of a website, so that the browser thinks it is the same site.
	if r.Host != "127.0.0.1:"+s.port {
		http.Error(w, "Open the address that the terminal shows.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	switch r.Method + " " + r.URL.Path {
	case "GET /" + s.secret + "/":
		show(w, http.StatusOK, view{Form: &form{Budget: "5", MaxOutput: "4000"}})
	case "POST /" + s.secret + "/":
		s.send(w, r)
	case "GET /created": // GitHub sends people here. The state takes the place of the secret.
		s.created(w, r)
	default:
		http.Error(w, "Open the address that the terminal shows.", http.StatusNotFound)
	}
}

func show(w http.ResponseWriter, status int, v view) {
	var b bytes.Buffer
	if err := pages.Execute(&b, v); err != nil {
		http.Error(w, "The page has a mistake.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// send checks the form and shows the button that leads to GitHub.
func (s *setup) send(w http.ResponseWriter, r *http.Request) {
	get := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	f := form{
		Repo: repoOf(get("repo")), Approvers: get("approvers"),
		Organization: get("organization") != "", Private: get("private") != "", Readme: get("readme") != "", AI: get("ai") != "",
		Address: get("address"), Model: get("model"), Answers: get("answers"), AIKey: get("ai_key"),
		InputPrice: get("input_price"), OutputPrice: get("output_price"), Budget: get("budget"), MaxOutput: get("max_output"),
	}
	if _, err := f.policy(); err != nil {
		text := err.Error()
		if f.AIKey != "" {
			f.AIKey = "" // Do not send it back to the browser.
			text += " Then type the key of the AI again."
		}
		show(w, http.StatusBadRequest, view{Error: text, Form: &f})
		return
	}
	state := rand.Text()
	manifest, err := json.Marshal(f.manifest("http://127.0.0.1:" + s.port + "/created"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	finished, waiting, old := s.finished, s.app != nil, s.state
	if !finished && !waiting {
		s.state, s.form = state, f
	}
	s.mu.Unlock()
	if finished {
		http.Error(w, "The setup is finished already.", http.StatusConflict)
		return
	}
	if waiting { // A new form would lose the key of the App.
		http.Error(w, "GitHub has created the App already, but Pit could not write its files. To try this again, open http://127.0.0.1:"+
			s.port+"/created?state="+old, http.StatusConflict)
		return
	}
	target := s.github + "/settings/apps/new?state=" + state
	if f.Organization {
		target = s.github + "/organizations/" + url.PathEscape(f.owner()) + "/settings/apps/new?state=" + state
	}
	f.AIKey = ""
	show(w, http.StatusOK, view{Confirm: &confirm{f, target, string(manifest), "/" + s.secret + "/", f.names()}})
}

var (
	repoAddress = regexp.MustCompile(`(?i)^(?:(?:https?://)?(?:www\.)?github\.com/|(?:ssh://)?git@github\.com[:/])([^/?#]+/[^/?#]+)/?(?:[?#].*)?$`)
	noOwner     = []string{"apps", "marketplace", "organizations", "orgs", "settings", "sponsors", "topics", "users"} // other pages of GitHub
)

// repoOf also accepts the address of a repository, because people copy it from the browser or from git clone. It changes
// nothing else, so the check refuses it.
func repoOf(text string) string {
	name := text
	if m := repoAddress.FindStringSubmatch(text); m != nil {
		if owner, _, _ := strings.Cut(m[1], "/"); slices.Contains(noOwner, strings.ToLower(owner)) {
			return text
		}
		name = m[1]
	}
	return strings.TrimSuffix(name, ".git") // GitHub allows no name that ends with .git.
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9._-]+$`)

func (f form) owner() string {
	owner, _, _ := strings.Cut(f.Repo, "/")
	return owner
}

// manifest tells GitHub which App to create.
func (f form) manifest(back string) map[string]any {
	permissions := map[string]string{"checks": "write", "issues": "write", "pull_requests": "write"}
	if f.Readme {
		permissions["contents"] = "read"
	}
	name := "pit-" + f.owner() // Another App can have it already. GitHub's form then asks for another one.
	return map[string]any{
		"name": name[:min(len(name), 34)], "url": "https://github.com/CrisH2307/Pit", "public": false, "redirect_url": back,
		// GitHub needs an address, but it sends nothing there.
		"hook_attributes":     map[string]any{"url": "https://github.com/CrisH2307/Pit", "active": false},
		"default_permissions": permissions, "default_events": []string{},
	}
}

// names returns the GitHub names of the approvers. People often write them with @, as in a comment.
func (f form) names() []string {
	names := strings.FieldsFunc(f.Approvers, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
	for i := range names {
		names[i] = strings.TrimPrefix(names[i], "@")
	}
	return names
}

// policy returns the text of the policy file. It checks the whole form, so that nothing fails after the App exists.
func (f form) policy() ([]byte, error) {
	if !repoName.MatchString(f.Repo) {
		return nil, errors.New("The repository must look like owner/name.")
	}
	p := policy.Policy{Approvers: f.names()}
	if f.AI {
		number := func(name, text string) (*float64, error) {
			n, err := strconv.ParseFloat(text, 64)
			if err != nil || !(n >= 0 && n <= 1e6) { // This way round, it also refuses NaN.
				return nil, fmt.Errorf("%s must be a number, for example 0.15.", name)
			}
			return &n, nil
		}
		in, err1 := number("The input price", f.InputPrice)
		out, err2 := number("The output price", f.OutputPrice)
		budget, err3 := number("The budget", f.Budget)
		if err := cmp.Or(err1, err2, err3); err != nil {
			return nil, err
		}
		longest, err := strconv.Atoi(f.MaxOutput)
		if err != nil {
			return nil, errors.New("The longest answer must be a whole number, for example 4000.")
		}
		var answers []string
		for a := range strings.SplitSeq(f.Answers, ",") {
			if a = strings.TrimSpace(a); a != "" {
				answers = append(answers, a)
			}
		}
		if len(answers) == 0 {
			answers = []string{f.Model}
		}
		if strings.ContainsAny(f.AIKey, " \t\r\n") {
			return nil, errors.New("The key of the AI must be one word.")
		}
		p.AI = &policy.AI{
			Address: inDocker(f.Address), MonthlyBudget: budget, PrivateRepositories: f.Private,
			Models: []policy.Model{{Name: f.Model, Answers: answers, InputPrice: in, OutputPrice: out, MaxOutputTokens: longest}},
		}
	}
	data, err := json.Marshal(p, jsontext.WithIndent("  "))
	if err != nil {
		return nil, err
	}
	if _, err := policy.Parse(data); err != nil {
		return nil, fmt.Errorf("The policy file would not work. %w.", err)
	}
	return data, nil
}

// inDocker changes the address of a server on this computer to the name that it has for Pit in its container.
func inDocker(address string) string {
	u, err := url.Parse(address)
	if err != nil || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
		return address
	}
	port := u.Port()
	u.Host = "host.docker.internal"
	if port != "" {
		u.Host += ":" + port
	}
	return u.String()
}

// app is the part of GitHub's answer that Pit needs.
type app struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	PEM   string `json:"pem"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// created gets the code from GitHub, exchanges it for the private key, and writes the files.
func (s *setup) created(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	if s.state == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(s.state)) != 1 {
		// Without this, a website could make Pit use an App whose key belongs to somebody else.
		http.Error(w, "This does not belong to the form that you sent last. "+
			"If GitHub has just created an App, delete it there. Then open the address that the terminal shows.", http.StatusForbidden)
		return
	}
	if s.app == nil {
		// The code works once, so the answer must not get lost when the browser reloads the page.
		a, err := s.convert(context.WithoutCancel(r.Context()), q.Get("code"))
		if err != nil {
			show(w, http.StatusBadGateway, view{Error: err.Error()})
			return
		}
		if !strings.EqualFold(a.Owner.Login, s.form.owner()) {
			s.state = ""
			show(w, http.StatusConflict, view{Error: fmt.Sprintf("GitHub created the App %s for %s, but the repository belongs to %s. "+
				"Delete this App on GitHub, open the address from the terminal, and check the tick at \"It belongs to an organization\".",
				a.Slug, a.Owner.Login, s.form.owner())})
			return
		}
		s.app = a
	}
	if err := s.write(); err != nil {
		show(w, http.StatusInternalServerError, view{Error: "Pit cannot write its files: " + err.Error() + ". Correct this and reload this page. Do not stop the program, because GitHub sends the key only once."})
		return
	}
	s.install = s.github + "/apps/" + url.PathEscape(s.app.Slug) + "/installations/new"
	show(w, http.StatusOK, view{Finished: &finished{s.form.Repo, s.install}})
	s.state, s.finished, s.form.AIKey, s.app = "", true, "", nil
	close(s.done)
}

var codeForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

func (s *setup) convert(ctx context.Context, code string) (*app, error) {
	if !codeForm.MatchString(code) {
		return nil, errors.New("GitHub sent no usable code.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+"/app-manifests/"+code+"/conversions", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "pit")
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Pit cannot reach GitHub. Reload this page to try again.")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, errors.New("The answer of GitHub stopped in the middle. Reload this page to try again.")
	}
	if res.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("GitHub did not accept the code (status %d). Reload this page once. If this does not help, delete the new App on GitHub and open the address from the terminal again.", res.StatusCode)
	}
	var a app
	if err := json.Unmarshal(data, &a); err != nil || a.ID <= 0 {
		return nil, errors.New("GitHub sent an answer that Pit cannot read.")
	}
	if _, err := github.New(s.api, strconv.FormatInt(a.ID, 10), []byte(a.PEM), s.form.Repo); err != nil {
		return nil, errors.New("GitHub sent no usable private key.")
	}
	return &a, nil
}

// write creates all files or none. Only their owner can read them.
func (s *setup) write() (err error) {
	rules, err := s.form.policy()
	if err != nil {
		return err
	}
	env := fmt.Sprintf("PIT_APP_ID=%d\nPIT_REPO=%s\n", s.app.ID, s.form.Repo)
	files := []struct{ name, text string }{{keyFile, s.app.PEM}, {policyFile, string(rules) + "\n"}}
	if s.form.AI && s.form.AIKey != "" {
		files = append(files, struct{ name, text string }{aiKeyFile, s.form.AIKey + "\n"})
		env += "PIT_AI_KEY_FILE=/config/" + aiKeyFile + "\n"
	}
	files = append(files, struct{ name, text string }{envFile, env}) // The last one tells the script that all is there.
	var made []string
	defer func() {
		if err != nil {
			for _, path := range made {
				os.Remove(path)
			}
		}
	}()
	for _, file := range files {
		path := filepath.Join(s.dir, file.name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		made = append(made, path)
		_, err = f.WriteString(file.text)
		if err = cmp.Or(err, f.Sync()); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}
