// Second landing test for Pit, for docs/design/merge-queue.md. Throwaway.
// Usage: go run . <app-id> <key.pem> <PR one> <PR conflict> <PR workflow> <PR last> [ready]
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
	"strconv"
	"strings"
	"time"
)

const repo = "/repos/CrisH2307/pit-spike"

type M = map[string]any

var (
	token  string
	client = http.Client{Timeout: 30 * time.Second}
)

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
	res, err := client.Do(req)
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

// merge combines main and the head of a PR on a temporary branch, and returns the real merge commit. The status is
// that of the merge request.
func merge(n int, base string) (sha string, temporary []string, status int) {
	head := str(pull(n), "head", "sha")
	id := fmt.Sprintf("%d-%d", n, time.Now().Unix())
	baseTree := str(get("/git/commits/"+base), "tree", "sha")
	start := str(must(api("POST", "/git/commits", M{"message": "Temporary merge by Pit [skip ci]", "tree": baseTree, "parents": []string{base}})), "sha")
	tmp := "pit-tmp/" + id
	must(api("POST", "/git/refs", M{"ref": "refs/heads/" + tmp, "sha": start}))
	defer api("DELETE", "/git/refs/heads/"+tmp, nil)
	status, m := api("POST", "/merges", M{"base": tmp, "head": head, "commit_message": "Temporary merge by Pit [skip ci]"})
	temporary = []string{start}
	if status != 201 {
		return "", temporary, status
	}
	temporary = append(temporary, str(m, "sha"))
	tree := str(m, "commit", "tree", "sha")
	c := must(api("POST", "/git/commits", M{"message": fmt.Sprintf("Merge pull request #%d", n), "tree": tree, "parents": []string{base, head}}))
	fmt.Printf("  merge commit for PR %d: %v, author %v\n", n, c["sha"], c["author"])
	return str(c, "sha"), temporary, status
}

func runs(sha string) (list []M) {
	for _, r := range get("/actions/runs?per_page=100&head_sha=" + sha)["workflow_runs"].([]any) {
		list = append(list, r.(M))
	}
	return list
}

func show(sha string) {
	for _, r := range runs(sha) {
		fmt.Printf("  run %.0f: path=%v event=%v branch=%v attempt=%v status=%v conclusion=%v\n", r["id"], r["path"], r["event"], r["head_branch"], r["run_attempt"], r["status"], r["conclusion"])
	}
}

// wait waits until there are n finished runs.
func wait(sha string, n int) bool {
	began := time.Now()
	seen := false
	for time.Since(began) < 5*time.Minute {
		done := 0
		list := runs(sha)
		if len(list) > 0 && !seen {
			seen = true
			fmt.Printf("  first run seen after %v\n", time.Since(began).Round(time.Second))
		}
		for _, r := range list {
			if r["status"] == "completed" {
				done++
			}
		}
		if done >= n {
			fmt.Printf("  finished after %v\n", time.Since(began).Round(time.Second))
			return true
		}
		time.Sleep(3 * time.Second)
	}
	return false
}

func land(sha string) (int, M) {
	return api("PATCH", "/git/refs/heads/main", M{"sha": sha, "force": false})
}

// is reads main until it is this commit.
func is(sha string) bool {
	for range 6 {
		if mainSHA() == sha {
			return true
		}
		time.Sleep(2 * time.Second)
	}
	return false
}

func merged(n int) bool {
	for range 40 {
		if pull(n)["merged"] == true {
			return true
		}
		time.Sleep(3 * time.Second)
	}
	return false
}

func result(check string, pass bool, note string) {
	word := "FAIL"
	if pass {
		word = "PASS"
	}
	fmt.Printf("RESULT %s: %s. %s\n", check, word, note)
}

func main() {
	if len(os.Args) != 7 && len(os.Args) != 8 {
		die("wrong arguments. The first lines of this file show them")
	}
	var pr [4]int
	for i := range pr {
		n, err := strconv.Atoi(os.Args[3+i])
		if err != nil {
			die("%v", err)
		}
		pr[i] = n
	}
	one, conflict, workflow, last := pr[0], pr[1], pr[2], pr[3]
	login(os.Args[1], os.Args[2])
	base := mainSHA()
	fmt.Println("main starts at", base)
	for _, n := range pr {
		p := pull(n)
		fmt.Printf("PR %d: state=%v title=%v\n", n, p["state"], p["title"])
		if p["state"] != "open" {
			die("PR %d is not open", n)
		}
	}
	if len(os.Args) == 8 {
		show(base) // This stops if the App may not read the runs.
		fmt.Println("Ready. Nothing was changed.")
		return
	}

	fmt.Println("\nCHECK 1: the way over the temporary branch")
	sha, temporary, status := merge(one, base)
	if sha == "" {
		die("no merge: %d", status)
	}
	branch := fmt.Sprintf("pit/%d-a", one)
	must(api("POST", "/git/refs", M{"ref": "refs/heads/" + branch, "sha": sha}))
	ok := wait(sha, 1)
	show(sha)
	result("1a the tests run once", ok && len(runs(sha)) == 1, "")

	fmt.Println("\nCHECK 2: the same branch deleted and made again for the same commit")
	api("DELETE", "/git/refs/heads/"+branch, nil)
	time.Sleep(3 * time.Second)
	must(api("POST", "/git/refs", M{"ref": "refs/heads/" + branch, "sha": sha}))
	again := wait(sha, 2)
	show(sha)
	fmt.Printf("RECORD 2: a second run for the same branch and commit: %v\n", again)

	land(sha)
	ok = is(sha)
	result("1c it lands", ok, "")
	if !ok {
		die("the App cannot land this commit")
	}
	result("1d the PR shows as merged", merged(one), "")
	api("DELETE", "/git/refs/heads/"+branch, nil)

	fmt.Println("\nCHECK 3: a text conflict")
	base = sha
	none, _, status := merge(conflict, base)
	result("3", none == "" && status == 409, fmt.Sprintf("status %d", status))

	fmt.Println("\nCHECK 4: a lost answer, then the same request again")
	sha, _, status = merge(last, base)
	if sha == "" {
		die("no merge: %d", status)
	}
	branch = fmt.Sprintf("pit/%d-a", last)
	must(api("POST", "/git/refs", M{"ref": "refs/heads/" + branch, "sha": sha}))
	wait(sha, 1)
	client.Timeout = 150 * time.Millisecond
	code, _ := land(sha)
	client.Timeout = 30 * time.Second
	fmt.Printf("  status of the first request: %d (0: no answer). main moved: %v\n", code, mainSHA() == sha)
	code, _ = land(sha)
	code2, _ := land(sha)
	result("4", code == 200 && code2 == 200 && is(sha) && merged(last), fmt.Sprintf("status %d and %d", code, code2))
	api("DELETE", "/git/refs/heads/"+branch, nil)

	fmt.Println("\nCHECK 5: a PR that changes a workflow")
	base = sha
	sha, _, status = merge(workflow, base)
	fmt.Printf("RECORD 5a: status of the merge request: %d\n", status)
	if sha != "" {
		branch = fmt.Sprintf("pit/%d-a", workflow)
		code, m := api("POST", "/git/refs", M{"ref": "refs/heads/" + branch, "sha": sha})
		fmt.Printf("RECORD 5b: status of the test branch: %d %v\n", code, m["message"])
		if code == 201 {
			wait(sha, 1)
			show(sha)
		}
		code, m = land(sha)
		fmt.Printf("RECORD 5c: status of the landing: %d %v. main moved: %v\n", code, m["message"], mainSHA() == sha)
		api("DELETE", "/git/refs/heads/"+branch, nil)
	}
	quiet := 0
	for _, t := range temporary {
		quiet += len(runs(t))
	}
	result("1b no run on the temporary branch", quiet == 0, fmt.Sprintf("%d runs", quiet))
	fmt.Println("main ends at", mainSHA())
}
