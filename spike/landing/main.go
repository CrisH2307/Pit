// Landing test for Pit. Throwaway. Usage: go run . <app-id> <key.pem> <clone of pit-spike>
package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const repo = "/repos/CrisH2307/pit-spike"

type M = map[string]any

var token string

func die(f string, a ...any) { fmt.Printf("STOP: "+f+"\n", a...); os.Exit(1) }

// call prints every write and its answer, and never prints a token.
func call(auth, method, path string, in any) (code int, out M) {
	for i := 1; ; i++ {
		code, out = callOnce(auth, method, path, in)
		if method != "GET" || i == 6 || (code != 0 && code != 429 && code < 500) {
			return
		}
		time.Sleep(time.Duration(i) * 2 * time.Second)
	}
}

// callOnce returns code 0 on a network error.
func callOnce(auth, method, path string, in any) (int, M) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "https://api.github.com"+path, body)
	if err != nil {
		die("%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	c := http.Client{Timeout: 30 * time.Second}
	res, err := c.Do(req)
	if err != nil {
		fmt.Printf("  %s %s: %v\n", method, path, err)
		return 0, M{"message": "network error"}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out M
	json.Unmarshal(raw, &out)
	if method != "GET" && !strings.Contains(path, "access_tokens") {
		fmt.Printf("  %s %s %v -> %d %v %v\n", method, path, in, res.StatusCode, out["message"], out["errors"])
	}
	return res.StatusCode, out
}

func api(method, path string, in any) (int, M) { return call(token, method, repo+path, in) }

func must(code int, m M) M {
	if code < 200 || code >= 300 {
		die("unexpected answer %d: %v", code, m)
	}
	return m
}

func get(path string) M { return must(api("GET", path, nil)) }

func login(app, keyFile string) {
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		die("%v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		die("not a PEM file")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		die("%v", err)
	}
	e := base64.RawURLEncoding
	now := time.Now().Unix()
	claims, _ := json.Marshal(M{"iat": now - 60, "exp": now + 540, "iss": app})
	msg := e.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + e.EncodeToString(claims)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		die("%v", err)
	}
	jwt := msg + "." + e.EncodeToString(sig)
	inst := must(call(jwt, "GET", repo+"/installation", nil))
	fmt.Println("installation:", inst["id"], "repositories:", inst["repository_selection"], "permissions:", inst["permissions"])
	if inst["repository_selection"] != "selected" {
		die("the App is installed on more than the selected repository")
	}
	t := must(call(jwt, "POST", fmt.Sprintf("/app/installations/%.0f/access_tokens", inst["id"]), M{"repositories": []string{"pit-spike"}}))
	token = t["token"].(string)
}

func str(m M, keys ...string) string {
	var v any = m
	for _, k := range keys {
		v = v.(M)[k]
	}
	return v.(string)
}

func mainSHA() string { return str(get("/git/ref/heads/main"), "object", "sha") }

func pull(n int) M { return get(fmt.Sprintf("/pulls/%d", n)) }

// candidate builds a merge commit of the PR head on top of base, as Pit would. Each PR adds one own file.
func candidate(n int, base string) string {
	head := str(pull(n), "head", "sha")
	names := []string{"", "one", "two", "three", "four", "five"}
	file := names[n] + ".txt"
	blob := ""
	for _, f := range get("/git/trees/" + head)["tree"].([]any) {
		if f.(M)["path"] == file {
			blob = f.(M)["sha"].(string)
		}
	}
	if blob == "" {
		die("%s is not in PR %d", file, n)
	}
	baseTree := str(get("/git/commits/"+base), "tree", "sha")
	tree := must(api("POST", "/git/trees", M{"base_tree": baseTree, "tree": []M{{"path": file, "mode": "100644", "type": "blob", "sha": blob}}}))
	c := must(api("POST", "/git/commits", M{"message": fmt.Sprintf("Candidate for PR %d", n), "tree": tree["sha"], "parents": []string{base, head}}))
	fmt.Printf("  candidate for PR %d: %v on base %s with head %s\n", n, c["sha"], base, head)
	return c["sha"].(string)
}

func land(sha string, force bool) (int, M) {
	return api("PATCH", "/git/refs/heads/main", M{"sha": sha, "force": force})
}

func landOK(sha string) bool {
	land(sha, false)
	for range 6 { // Read main itself, because an answer can be lost after the update.
		if mainSHA() == sha {
			return true
		}
		time.Sleep(3 * time.Second)
	}
	return false
}

// refused says if the answer names the expected reason. Any other refusal is unclear, not a pass.
func refused(code int, m M, moved bool, reasons ...string) string {
	b, _ := json.Marshal(m)
	text := strings.ToLower(string(b))
	fmt.Printf("  full answer: %d %s\n", code, b)
	if moved || (code >= 200 && code < 300) {
		return "FAIL"
	}
	for _, want := range reasons {
		if code == 422 && strings.Contains(text, want) {
			return "PASS"
		}
	}
	return "UNCLEAR"
}

func waitMerged(n int, start time.Time) (bool, time.Duration) {
	for time.Since(start) < 2*time.Minute {
		if p := pull(n); p["merged"] == true {
			fmt.Printf("  PR %d: merged=true state=%v merge_commit=%v\n", n, p["state"], p["merge_commit_sha"])
			return true, time.Since(start)
		}
		time.Sleep(3 * time.Second)
	}
	p := pull(n)
	fmt.Printf("  PR %d: merged=%v state=%v\n", n, p["merged"], p["state"])
	return false, time.Since(start)
}

func runs(sha string) (out []string) {
	// The App has no Actions permission, so this read uses the owner's gh.
	var raw []byte
	var err error
	for i := range 5 {
		raw, err = exec.Command("gh", "api", repo+"/actions/runs?head_sha="+sha).Output()
		if err == nil {
			break
		}
		time.Sleep(time.Duration(i+1) * 2 * time.Second)
	}
	var list M
	if err != nil || json.Unmarshal(raw, &list) != nil {
		die("gh cannot read the workflow runs: %v", err)
	}
	for _, r := range list["workflow_runs"].([]any) {
		r := r.(M)
		out = append(out, fmt.Sprintf("%v (branch %v, event %v)", r["id"], r["head_branch"], r["event"]))
	}
	return
}

func git(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	b, err := c.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func gitMust(dir string, args ...string) string {
	out, err := git(dir, args...)
	if err != nil {
		die("git %v: %s", args, out)
	}
	return out
}

func word(pass bool) string {
	if pass {
		return "PASS"
	}
	return "FAIL"
}

func result(check, word, note string) {
	fmt.Printf("RESULT %s: %s. %s\n", check, word, note)
}

func main() {
	if len(os.Args) != 4 && len(os.Args) != 5 {
		die("usage: go run . <app-id> <key.pem> <clone> [ready]")
	}
	dir := os.Args[3]
	login(os.Args[1], os.Args[2])
	start := mainSHA()
	fmt.Println("main starts at", start)
	url := gitMust(dir, "remote", "get-url", "--push", "--all", "origin")
	clean := strings.TrimSuffix(url, ".git")
	if clean != "https://github.com/CrisH2307/pit-spike" && clean != "git@github.com:CrisH2307/pit-spike" {
		die("the clone pushes to %q, not to pit-spike", url)
	}
	if len(runs(start)) == 0 {
		die("no workflow run for main, so check 5 would prove nothing")
	}
	for n := 1; n <= 5; n++ {
		p := pull(n)
		fmt.Printf("PR %d: state=%v head=%v\n", n, p["state"], str(p, "head", "sha"))
		if p["state"] != "open" {
			die("PR %d is not open", n)
		}
	}
	if len(os.Args) == 5 && os.Args[4] == "ready" {
		fmt.Println("Ready. Nothing was changed.")
		return
	}

	fmt.Println("\nCHECK 0: the owner pushes one new commit on top of main")
	gitMust(dir, "fetch", "-q", "origin")
	gitMust(dir, "checkout", "-q", "-B", "owner-push", "origin/main")
	gitMust(dir, "commit", "-q", "--allow-empty", "-m", "test: owner push that must fail")
	out, err := git(dir, "push", "origin", "HEAD:main")
	fmt.Println(out)
	moved := mainSHA() != start
	named := strings.Contains(out, "GH013") && strings.Contains(strings.ToLower(out), "cannot update this protected ref")
	switch {
	case err == nil || moved:
		result("0", "FAIL", "")
		die("the protection does not work")
	case !named:
		result("0", "UNCLEAR", "")
		die("the push failed, but not clearly because of the update rule. Read the text above")
	}
	result("0", "PASS", "the update rule refused it")

	fmt.Println("\nCHECK 1: the App lands PR 1")
	c1 := candidate(1, start)
	t1 := time.Now()
	ok := landOK(c1)
	result("1", word(ok), "")
	if !ok {
		die("the App cannot land")
	}

	fmt.Println("\nCHECK 2: PR 2 lands, then the old candidate of PR 3 must fail")
	c2, c3 := candidate(2, c1), candidate(3, c1)
	t2 := time.Now()
	if !landOK(c2) {
		die("PR 2 did not land")
	}
	code, m := land(c3, false)
	v := refused(code, m, mainSHA() != c2, "fast forward", "fast-forward", "force-push", "force push")
	result("2", v, fmt.Sprint(m["message"]))
	if v == "FAIL" {
		die("landing is not safe")
	}

	fmt.Println("\nCHECK 3: PR 1 and PR 2 show as merged")
	m1, d1 := waitMerged(1, t1)
	m2, d2 := waitMerged(2, t2)
	result("3", word(m1 && m2), fmt.Sprintf("first seen after %v and %v", d1.Round(time.Second), d2.Round(time.Second)))

	fmt.Println("\nCHECK 4: PR 4 gets a newer commit after its candidate was built")
	c4 := candidate(4, c2)
	gitMust(dir, "checkout", "-q", "-B", "pr-4", "origin/pr-4")
	gitMust(dir, "commit", "-q", "--allow-empty", "-m", "test: newer commit on PR 4")
	fmt.Println(gitMust(dir, "push", "origin", "pr-4"))
	newer := gitMust(dir, "rev-parse", "HEAD")
	for i := 0; str(pull(4), "head", "sha") != newer; i++ {
		if i == 20 {
			die("GitHub does not show the newer commit on PR 4")
		}
		time.Sleep(3 * time.Second)
	}
	if !landOK(c4) {
		die("PR 4 did not land")
	}
	merged, _ := waitMerged(4, time.Now())
	p := pull(4)
	fmt.Printf("RECORD 4: merged=%v state=%v commits=%v changed_files=%v\n", merged, p["state"], p["commits"], p["changed_files"])

	fmt.Println("\nCHECK 5: candidate refs do not start Actions")
	tree := str(get("/git/commits/"+c4), "tree", "sha")
	n := must(api("POST", "/git/commits", M{"message": "Actions control", "tree": tree, "parents": []string{c4}}))
	sha := n["sha"].(string)
	id := time.Now().Unix()
	must(api("POST", "/git/refs", M{"ref": fmt.Sprintf("refs/heads/control-%d", id), "sha": sha}))
	branchRan := false
	for i := 0; i < 40 && !branchRan; i++ {
		time.Sleep(3 * time.Second)
		branchRan = len(runs(sha)) > 0
	}
	before := runs(sha)
	fmt.Println("  runs after the branch push:", before)
	ref := fmt.Sprintf("pit/candidate/%d", id)
	code, m = api("POST", "/git/refs", M{"ref": "refs/" + ref, "sha": sha})
	if code != 201 {
		result("5", "FAIL", fmt.Sprintf("GitHub refused the candidate ref: %d %v", code, m["message"]))
	} else {
		back := str(get("/git/ref/"+ref), "object", "sha")
		time.Sleep(2 * time.Minute)
		after := runs(sha)
		fmt.Println("  candidate ref reads back as", back, "runs now:", after)
		result("5", word(branchRan && back == sha && len(after) == len(before)), "")
	}

	fmt.Println("\nCHECK 6: the App cannot rewrite main")
	code, m = land(c2, true)
	v = refused(code, m, mainSHA() != c4, "force-push", "force push")
	last := landOK(candidate(5, mainSHA()))
	if !last {
		v = "FAIL"
	}
	result("6", v, fmt.Sprintf("normal landing afterwards: %v", last))
	fmt.Println("main ends at", mainSHA())
}
