package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/policy"
)

type page struct {
	*testing.T
	*setup
	owner  string // of the App that the fake GitHub creates
	status int
	codes  []string
	during func() // while GitHub makes the key
}

func start(t *testing.T) *page {
	s, err := newSetup(t.TempDir(), "8099")
	if err != nil {
		t.Fatal(err)
	}
	p := &page{T: t, setup: s, owner: "Octo", status: http.StatusCreated}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.codes = append(p.codes, r.Method+" "+r.URL.Path)
		if p.during != nil {
			p.during()
		}
		w.WriteHeader(p.status)
		json.NewEncoder(w).Encode(map[string]any{
			"id": 42, "slug": "pit-octo", "pem": string(githubtest.Key()), "webhook_secret": "not needed", "owner": map[string]any{"login": p.owner},
		})
	}))
	t.Cleanup(fake.Close)
	s.api = fake.URL
	return p
}

func (p *page) ask(method, path string, form url.Values, change func(*http.Request)) (int, string) {
	r := httptest.NewRequest(method, "http://127.0.0.1:8099"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w.Code, html.UnescapeString(w.Body.String())
}

func filled(change ...string) url.Values {
	form := url.Values{
		"repo": {"octo/shop"}, "approvers": {"octo, hubot"}, "ai": {"on"}, "address": {"http://localhost:3001/v1"}, "ai_key": {"visibletext"},
		"model": {"m"}, "input_price": {"0.15"}, "output_price": {"0"}, "budget": {"5"}, "max_output": {"4000"},
	}
	for i := 0; i < len(change); i += 2 {
		form.Set(change[i], change[i+1])
	}
	return form
}

var stateInForm = regexp.MustCompile(`action="([^"]*)\?state=([A-Z2-7]+)"`)

// send sends the form and returns the address on GitHub, the state and the manifest.
func (p *page) send(form url.Values) (target, state string, manifest map[string]any) {
	p.Helper()
	code, text := p.ask("POST", "/"+p.secret+"/", form, nil)
	m := stateInForm.FindStringSubmatch(text)
	if code != 200 || m == nil {
		p.Fatalf("status %d:\n%s", code, text)
	}
	_, text, _ = strings.Cut(text, `name="manifest" value="`)
	text, _, _ = strings.Cut(text, "\">\n")
	if err := json.Unmarshal([]byte(text), &manifest); err != nil {
		p.Fatalf("%v in %s", err, text)
	}
	return m[1], m[2], manifest
}

func (p *page) files() (names []string) {
	list, err := os.ReadDir(p.dir)
	if err != nil {
		p.Fatal(err)
	}
	for _, f := range list {
		info, err := f.Info()
		if err != nil || info.Mode().Perm() != 0o600 {
			p.Fatalf("%s: %v, %v", f.Name(), info.Mode(), err)
		}
		names = append(names, f.Name())
	}
	return names
}

func (p *page) read(name string) string {
	data, err := os.ReadFile(filepath.Join(p.dir, name))
	if err != nil {
		p.Fatal(err)
	}
	return string(data)
}

func TestTheWholeWay(t *testing.T) {
	p := start(t)
	if code, text := p.ask("GET", "/"+p.secret+"/", nil, nil); code != 200 || !strings.Contains(text, `name="repo"`) || !strings.Contains(text, `id="ai" >`) {
		t.Fatalf("status %d, or the AI has a tick:\n%s", code, text)
	}
	target, state, manifest := p.send(filled())
	if target != "https://github.com/settings/apps/new" || manifest["redirect_url"] != "http://127.0.0.1:8099/created" ||
		manifest["public"] != false || manifest["name"] != "pit-octo" {
		t.Fatalf("target %s, manifest %v", target, manifest)
	}
	if got, _ := json.Marshal(manifest["default_permissions"]); string(got) != `{"checks":"write","issues":"write","pull_requests":"write"}` {
		t.Fatalf("permissions %s", got)
	}
	if hook := manifest["hook_attributes"].(map[string]any); hook["active"] != false || hook["url"] == "" {
		t.Fatalf("webhook %v", hook)
	}
	if len(p.files()) != 0 {
		t.Fatal("files before the App exists")
	}
	code, text := p.ask("GET", "/created?code=abc123&state="+state, nil, nil)
	if code != 200 || !strings.Contains(text, `href="https://github.com/apps/pit-octo/installations/new"`) {
		t.Fatalf("status %d:\n%s", code, text)
	}
	if strings.Contains(text, "PRIVATE KEY") || strings.Contains(text, "visibletext") {
		t.Fatal("the page shows a key")
	}
	if !slices.Equal(p.codes, []string{"POST /app-manifests/abc123/conversions"}) {
		t.Fatalf("asked %q", p.codes)
	}
	if got := p.files(); !slices.Equal(got, []string{"ai-key", "app.pem", "policy.json", "setup.env"}) {
		t.Fatalf("files %q", got)
	}
	if p.read("app.pem") != string(githubtest.Key()) || p.read("ai-key") != "visibletext\n" ||
		p.read("setup.env") != "PIT_APP_ID=42\nPIT_REPO=octo/shop\nPIT_AI_KEY_FILE=/config/ai-key\n" {
		t.Fatalf("wrong text in the files: %s", p.read("setup.env"))
	}
	rules, err := policy.Load(filepath.Join(p.dir, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := rules.AI.Models[0]
	if !rules.IsApprover("hubot") || rules.AI.Address != "http://host.docker.internal:3001/v1" || rules.AI.PrivateRepositories ||
		!slices.Equal(m.Answers, []string{"m"}) || *m.InputPrice != 0.15 || *m.OutputPrice != 0 || m.MaxOutputTokens != 4000 {
		t.Fatalf("policy %s", p.read("policy.json"))
	}
	select {
	case <-p.done:
	default:
		t.Fatal("the program does not end")
	}
	// Nothing works a second time.
	if code, _ := p.ask("GET", "/created?code=abc123&state="+state, nil, nil); code != 403 || len(p.codes) != 1 {
		t.Fatalf("the code works again: status %d", code)
	}
	if code, _ := p.ask("POST", "/"+p.secret+"/", filled(), nil); code != 409 {
		t.Fatalf("the form works again: status %d", code)
	}
}

func TestOrganizationWithoutAI(t *testing.T) {
	p := start(t)
	form := filled("organization", "on", "readme", "on")
	form.Del("ai")
	form.Set("repo", "a_long_name_of_a_company_with_40_letters/shop")
	p.owner = "a_long_name_of_a_company_with_40_letters"
	target, state, manifest := p.send(form)
	if len(manifest["name"].(string)) != 34 { // GitHub's limit
		t.Fatalf("name %q", manifest["name"])
	}
	if target != "https://github.com/organizations/a_long_name_of_a_company_with_40_letters/settings/apps/new" || manifest["default_permissions"].(map[string]any)["contents"] != "read" {
		t.Fatalf("target %s, manifest %v", target, manifest)
	}
	p.ask("GET", "/created?code=c&state="+state, nil, nil)
	if got := p.files(); !slices.Equal(got, []string{"app.pem", "policy.json", "setup.env"}) || strings.Contains(p.read("setup.env"), "AI") || strings.Contains(p.read("policy.json"), "ai") {
		t.Fatalf("files %q, policy %s", got, p.read("policy.json"))
	}
}

func TestStrangersCannotUseThePage(t *testing.T) {
	p := start(t)
	host := func(name string) func(*http.Request) { return func(r *http.Request) { r.Host = name } }
	for name, tc := range map[string]struct {
		path   string
		change func(*http.Request)
		want   int
	}{
		"no secret":         {"/", nil, 404},
		"wrong secret":      {"/ABC/", nil, 404},
		"another name":      {"/" + p.secret + "/", host("evil.example:8099"), 403},
		"another port":      {"/" + p.secret + "/", host("127.0.0.1:80"), 403},
		"code without form": {"/created?code=evil&state=", nil, 403},
	} {
		if code, text := p.ask("GET", tc.path, nil, tc.change); code != tc.want || strings.Contains(text, p.secret) {
			t.Errorf("%s: status %d, want %d", name, code, tc.want)
		}
	}
	if code, _ := p.ask("POST", "/ABC/", filled(), nil); code != 404 || p.state != "" {
		t.Errorf("a form without the secret: status %d", code)
	}
	r := httptest.NewRequest("POST", p.address()+"/", strings.NewReader(filled().Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://github.com" {
		t.Errorf("Content-Security-Policy: %s", got)
	}
	if strings.Contains(w.Body.String(), "visibletext") {
		t.Error("the page shows the key of the AI")
	}
	_, old, _ := p.send(filled())
	_, state, _ := p.send(filled())
	for _, s := range []string{"", "x", old, state + "x"} {
		if code, _ := p.ask("GET", "/created?code=evil&state="+s, nil, nil); code != 403 {
			t.Errorf("state %q: status %d", s, code)
		}
	}
	if len(p.codes) != 0 || len(p.files()) != 0 {
		t.Fatalf("codes %q, files %q", p.codes, p.files())
	}
}

func TestMistakesInTheForm(t *testing.T) {
	p := start(t)
	for want, change := range map[string][]string{
		"must look like owner/name":  {"repo", "https://github.com/octo/shop/issues"},
		"name at least one person":   {"approvers", " , "},
		"not an email address":       {"approvers", "octo@example.com"},
		"must start with https":      {"address", "http://example.com/v1"},
		"The input price":            {"input_price", ""},
		"The output price":           {"output_price", "-1"},
		"The budget":                 {"budget", "NaN"},
		"a whole number":             {"max_output", "4000.5"},
		"name one model":             {"model", ""},
		"must be one word":           {"ai_key", "two words"},
		"max_output_tokens must be ": {"max_output", "0"},
	} {
		code, text := p.ask("POST", "/"+p.secret+"/", filled(change...), nil)
		if code != 400 || !strings.Contains(text, want) || !strings.Contains(text, `name="repo"`) || strings.Contains(text, "visibletext") || !strings.Contains(text, "type the key of the AI again") {
			t.Errorf("%s: status %d:\n%s", want, code, text)
		}
	}
	if p.state != "" {
		t.Fatal("a wrong form counts")
	}
}

// People copy these from the browser, from git clone or from a comment.
func TestCopiedNames(t *testing.T) {
	for _, repo := range []string{"octo/shop", "https://github.com/octo/shop", "https://github.com/octo/shop/", "https://github.com/octo/shop.git",
		"http://www.github.com/octo/shop", "github.com/octo/shop", "git@github.com:octo/shop.git", "ssh://git@github.com/octo/shop.git",
		"https://GitHub.com/octo/shop?tab=readme-ov-file#set-up", "octo/shop.git"} {
		p := start(t)
		_, state, manifest := p.send(filled("repo", repo, "approvers", "@octo, @hubot"))
		if manifest["name"] != "pit-octo" {
			t.Errorf("%s: name %q", repo, manifest["name"])
		}
		p.ask("GET", "/created?code=c&state="+state, nil, nil)
		if got := p.read("setup.env"); !strings.Contains(got, "PIT_REPO=octo/shop\n") {
			t.Errorf("%s: %s", repo, got)
		}
		if rules, err := policy.Load(filepath.Join(p.dir, "policy.json")); err != nil || !slices.Equal(rules.Approvers, []string{"octo", "hubot"}) {
			t.Errorf("%s: policy %+v, %v", repo, rules, err)
		}
	}
	p := start(t)
	for _, repo := range []string{"https://example.com/octo/shop", "https://github.com/octo", "https://github.com/", "https://github.com.example.com/octo/shop",
		"https://github.com/orgs/octo", "https://github.com/settings/apps", "https://intranet/shop", "https://www.octo/shop", "github.com/octo/shop/pulls"} {
		if code, text := p.ask("POST", "/"+p.secret+"/", filled("repo", repo), nil); code != 400 || !strings.Contains(text, "must look like owner/name") {
			t.Errorf("%s: status %d", repo, code)
		}
	}
}

// A real name with a space becomes two accounts of other people. The page shows them before the App exists.
func TestPageShowsWhoMayApprove(t *testing.T) {
	p := start(t)
	_, text := p.ask("POST", "/"+p.secret+"/", filled("approvers", "Mona Lisa"), nil)
	for _, name := range []string{"Mona", "Lisa"} {
		if !strings.Contains(text, `<a href="https://github.com/`+name+`" target="_blank" rel="noreferrer">`+name+`</a>`) {
			t.Errorf("no link for %s:\n%s", name, text)
		}
	}
}

func TestAppOfAnotherOwner(t *testing.T) {
	p := start(t)
	p.owner = "somebody"
	_, state, _ := p.send(filled())
	if code, text := p.ask("GET", "/created?code=c&state="+state, nil, nil); code != 409 || !strings.Contains(text, "Delete this App") {
		t.Fatalf("status %d:\n%s", code, text)
	}
	if len(p.files()) != 0 {
		t.Fatal("files for a wrong App")
	}
	if code, _ := p.ask("GET", "/created?code=c&state="+state, nil, nil); code != 403 {
		t.Fatalf("the state still works: %d", code)
	}
}

// GitHub gives the key only once, so a problem on this computer must not lose it.
func TestTryAgain(t *testing.T) {
	p := start(t)
	_, state, _ := p.send(filled())
	path := "/created?code=c&state=" + state
	p.status = 500
	if code, _ := p.ask("GET", path, nil, nil); code != 502 {
		t.Fatalf("status %d", code)
	}
	p.status = 201
	block := filepath.Join(p.dir, "policy.json")
	if err := os.WriteFile(block, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, text := p.ask("GET", path, nil, nil); code != 500 || !strings.Contains(text, "reload this page") {
		t.Fatalf("status %d:\n%s", code, text)
	}
	if got := p.files(); !slices.Equal(got, []string{"policy.json"}) || p.read("policy.json") != "mine" {
		t.Fatalf("files %q", got)
	}
	// A new form does not throw the key away. It shows the way back.
	if code, text := p.ask("POST", "/"+p.secret+"/", filled(), nil); code != 409 || !strings.Contains(text, p.address()[:21]+"/created?state="+state) {
		t.Fatalf("status %d:\n%s", code, text)
	}
	path = "/created?state=" + state
	os.Remove(block)
	if code, _ := p.ask("GET", path, nil, nil); code != 200 || len(p.codes) != 2 || len(p.files()) != 4 {
		t.Fatalf("status %d, asked %q, files %q", code, p.codes, p.files())
	}
}

func TestReloadDuringTheExchange(t *testing.T) {
	p := start(t)
	_, state, _ := p.send(filled())
	ctx, cancel := context.WithCancel(t.Context())
	p.during = cancel // The browser closes the connection.
	p.ask("GET", "/created?code=c&state="+state, nil, func(r *http.Request) { *r = *r.WithContext(ctx) })
	if len(p.files()) != 4 {
		t.Fatalf("the key is lost: files %q", p.files())
	}
}

func TestEnd(t *testing.T) {
	p := start(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ended := make(chan error, 1)
	go func() { ended <- p.serve(t.Context(), l, &out) }()
	// Browsers open connections that they do not use.
	idle, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	_, state, _ := p.send(filled())
	p.ask("GET", "/created?code=c&state="+state, nil, nil)
	select {
	case err := <-ended:
		if err != nil || !strings.Contains(out.String(), "https://github.com/apps/pit-octo/installations/new") {
			t.Fatalf("serve() = %v, %s", err, out.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the program does not end")
	}
}

func TestNeverOverwrites(t *testing.T) {
	for _, name := range []string{"app.pem", "policy.json", "ai-key", "setup.env"} {
		dir := t.TempDir()
		if err := os.Symlink("nowhere", filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := newSetup(dir, "1"); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	vars := map[string]string{"PIT_SETUP_DIR": t.TempDir(), "PIT_SETUP_PORT": "0"}
	var out bytes.Buffer
	if err := run(ctx, func(k string) string { return vars[k] }, &out); err == nil || !strings.Contains(out.String(), "http://127.0.0.1:0/") {
		t.Fatalf("run() = %v, %q", err, out.String())
	}
	if err := run(t.Context(), func(string) string { return "" }, io.Discard); err == nil {
		t.Fatal("runs without the script")
	}
}
