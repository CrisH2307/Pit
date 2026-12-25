package queue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

// TestAC7_RandomQueues plays random days of a project. People, workflows, GitHub and the engine do random things. After
// that, every commit that Pit put on the target branch must have passed all workflows, and nothing may be stuck.
//
// The spec asks for 1,000 days. That takes about 25 minutes, so without PIT_RANDOM_DAYS it plays 20:
//
//	PIT_RANDOM_DAYS=1000 go test -timeout 60m -run TestAC7 ./engine/internal/queue
//
// To play one of them again, use -run 'TestAC7_RandomQueues/day_17$' with the same PIT_RANDOM_DAYS.
//
// These things never happen here, and other tests cover them: warnings and failed comparisons, protected files, forks, a
// change of the policy file, and a computer that loses its power, so that the lease of a job must run out first.
func TestAC7_RandomQueues(t *testing.T) {
	days := 20
	if s := os.Getenv("PIT_RANDOM_DAYS"); s != "" {
		var err error
		if days, err = strconv.Atoi(s); err != nil {
			t.Fatal(err)
		}
	}
	var landed, played atomic.Int64
	t.Cleanup(func() {
		if played.Load() >= 20 && landed.Load() < played.Load()/2 {
			t.Errorf("only %d landings in %d days, so this test proves too little", landed.Load(), played.Load())
		}
	})
	for seed := range days {
		t.Run(fmt.Sprintf("day %d", seed), func(t *testing.T) {
			t.Parallel()
			d := &randomDay{pit: start(t), r: rand.New(rand.NewPCG(uint64(seed), 7)), passed: map[string]bool{}, approved: map[int][]string{}, people: map[string]bool{}, landed: &landed}
			d.play()
			d.calm()
			d.check()
			played.Add(1)
		})
	}
}

type randomDay struct {
	*pit
	r        *rand.Rand
	prs      []int
	passed   map[string]bool  // if all workflows of a commit had passed when Pit looked the last time
	approved map[int][]string // the heads of a pull request that the approver put into the queue
	people   map[string]bool  // commits on the target branch that are not from Pit
	late     []githubtest.Run // runs that GitHub does not show yet
	rewrote  bool             // Somebody removed commits from the target branch.
	landed   *atomic.Int64    // of all days
}

func (d *randomDay) chance(percent int) bool { return d.r.IntN(100) < percent }

func (d *randomDay) play() {
	d.rules.Workflows = []string{"ci.yml", "e2e.yml"}
	d.fake.SetWorkflows("ci.yml", "e2e.yml", "docs.yml") // Pit must ignore the last one.
	d.people[d.main()] = true
	d.fake.Before(d.watch)
	d.pit.approved("Users can log in")
	for range 2 + d.r.IntN(3) {
		d.pullRequest()
	}
	acts := []struct {
		weight int
		name   string
		do     func()
	}{
		{30, "engine", d.engine},
		{25, "workflow", d.workflow},
		{8, "read", d.read},
		{6, "queue", func() { d.queue(d.any()) }},
		{4, "new pull request", d.pullRequest},
		{8, "late runs", d.lateRuns},
		{3, "commit", func() { d.fake.Push(d.any()) }},
		{2, "silent commit", func() { d.fake.PushSilently(d.any()) }},
		{2, "hold", d.hold},
		{3, "commit on main", d.commitOnMain},
		{1, "conflict", func() { d.fake.Conflict(d.head(d.any())) }},
		{1, "draft", func() { d.fake.Edit(d.any(), func(it *domain.Item) { it.Draft = !it.Draft }) }},
		{1, "close", func() { d.toggle(d.any()) }},
		{1, "text", func() { d.fake.Edit(1, func(it *domain.Item) { it.Body += " now" }) }},
		{2, "approve", d.approve},
		{3, "resume", func() { d.say(d.any(), "/pit resume") }},
		{3, "repair", func() { d.say(d.any(), "/pit queue repair") }},
		{2, "hours pass", func() { d.older(61) }},
		{1, "force push", d.forcePush},
	}
	total := 0
	for _, a := range acts {
		total += a.weight
	}
	for range 50 {
		n := d.r.IntN(total)
		for _, a := range acts {
			if n -= a.weight; n < 0 {
				d.Logf("%s", a.name)
				a.do()
				break
			}
		}
		if d.chance(50) {
			d.read()
		}
	}
}

func (d *randomDay) any() int { return d.prs[d.r.IntN(len(d.prs))] }

func (d *randomDay) item(n int) domain.Item {
	all := d.fake.Items()
	return all[slices.IndexFunc(all, func(it domain.Item) bool { return it.Number == n })]
}

func (d *randomDay) head(n int) string { return d.item(n).HeadSHA }

func (d *randomDay) pullRequest() {
	n := d.open(true, "Requirement: #1")
	d.prs = append(d.prs, n)
	d.queue(n)
}

// read lets Pit read GitHub. A pull request that is out of the queue needs a new approval.
func (d *randomDay) read() {
	d.sync()
	for _, n := range d.prs {
		if strings.Contains(d.text(n), out) {
			delete(d.approved, n)
		}
	}
}

// queue uses the code of the comment, even if a commit came after it that Pit has not seen.
func (d *randomDay) queue(n int) {
	m := regexp.MustCompile("`(/pit (queue|ack) [a-z2-7]{8})").FindStringSubmatch(d.text(n))
	if m == nil {
		return
	}
	command := m[1]
	if m[2] == "ack" {
		command += " fine"
	}
	// The code stands for the commit that Pit knew when it wrote the comment.
	d.approved[n] = append(d.approved[n], d.one(fmt.Sprintf(
		`SELECT head_sha FROM snapshots s JOIN work_items w ON w.id = work_item_id WHERE number = %d ORDER BY seq DESC LIMIT 1`, n)))
	d.fake.AddComment(n, boss, command)
	d.read()
}

func (d *randomDay) hold() {
	n := d.any()
	d.say(n, "/pit hold wait")
	if !strings.Contains(d.text(n), "**Pit is merging this pull request.**") {
		delete(d.approved, n)
	}
}

func (d *randomDay) approve() {
	if m := regexp.MustCompile("`(/pit approve [a-z2-7]{8})").FindStringSubmatch(d.text(1)); m != nil {
		d.say(1, m[1])
	}
}

func (d *randomDay) toggle(n int) {
	d.fake.Edit(n, func(it *domain.Item) {
		switch it.State {
		case domain.Open:
			it.State = domain.Closed
		case domain.Closed:
			it.State = domain.Open
		}
	})
}

func (d *randomDay) commitOnMain() {
	d.people[d.fake.PushTo(githubtest.DefaultBranch, "from a person")] = true
}

func (d *randomDay) forcePush() {
	if parents := d.fake.Commit(d.main()).Parents; len(parents) > 0 {
		d.rewrote = true
		d.fake.Rewrite(githubtest.DefaultBranch, parents[0])
	}
}

// lateRuns hides some new runs, or shows the hidden ones. GitHub can need a while until it shows a run.
func (d *randomDay) lateRuns() {
	d.fake.EditRuns(func(runs []githubtest.Run) (shown []githubtest.Run) {
		if len(d.late) > 0 {
			runs, d.late = append(runs, d.late...), nil
			return runs
		}
		for _, r := range runs {
			if r.Status == "queued" && d.chance(50) {
				d.late = append(d.late, r)
			} else {
				shown = append(shown, r)
			}
		}
		return shown
	})
}

// workflow gives one or all open runs a result. Most of them pass.
func (d *randomDay) workflow() {
	all, good := d.chance(60), d.chance(85)
	d.fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		for _, i := range d.r.Perm(len(runs)) {
			r := &runs[i]
			if r.Status == "completed" {
				if d.chance(4) { // Somebody starts it again.
					r.Status, r.Conclusion, r.Attempt = "queued", "", r.Attempt+1
				}
				continue
			}
			r.Status, r.Conclusion = "completed", "success"
			if !good && d.chance(50) {
				r.Conclusion = []string{"failure", "cancelled", "timed_out", "skipped"}[d.r.IntN(4)]
			}
			if !all {
				break
			}
		}
		return runs
	})
}

// good reports if every run of a commit on a branch of Pit has passed. It does not use the code of Pit.
func (d *randomDay) good(sha string) bool {
	paths, bad := map[string]bool{}, false
	d.fake.EditRuns(func(runs []githubtest.Run) []githubtest.Run {
		for _, r := range runs {
			if r.SHA != sha || !strings.HasPrefix(r.Branch, "pit/") || strings.HasSuffix(r.Path, "/docs.yml") {
				continue
			}
			paths[r.Path] = true
			bad = bad || r.Status != "completed" || r.Conclusion != "success" || r.Attempt != 1
		}
		return runs
	})
	return len(paths) == 2 && !bad
}

// watch looks at some requests before GitHub gets them. When Pit reads the runs of a commit, watch remembers if they are
// good at this moment. When Pit wants to move the target branch, the last look must have been good.
func (d *randomDay) watch(r *http.Request) {
	if q := r.URL.Query(); strings.HasSuffix(r.URL.Path, "/actions/runs") && strings.HasPrefix(q.Get("branch"), "pit/") {
		d.passed[q.Get("head_sha")] = d.good(q.Get("head_sha"))
	}
	if r.Method != "PATCH" || !strings.HasSuffix(r.URL.Path, "/git/refs/heads/"+githubtest.DefaultBranch) {
		return
	}
	b, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	var in struct{ SHA string }
	if err := json.Unmarshal(b, &in); err != nil {
		d.Error(err)
	}
	if err != nil || !d.passed[in.SHA] {
		d.Errorf("Pit wants to move the target branch to %s, which did not pass", in.SHA)
	}
	if c := d.fake.Commit(in.SHA); len(c.Parents) != 2 || !slices.ContainsFunc(d.prs, func(n int) bool { return slices.Contains(d.approved[n], c.Parents[1]) }) {
		d.Errorf("Pit wants to land %+v, which nobody put into the queue", c)
	}
	if d.chance(5) { // Somebody is faster than Pit, after it read the target branch.
		d.commitOnMain()
	}
}

// engine lets the queue do some steps. GitHub can be broken, and Pit can stop in the middle of a step.
func (d *randomDay) engine() {
	trouble := 0
	if d.chance(40) {
		trouble = 25
	}
	var stop context.CancelFunc
	d.fake.Fault(func(w http.ResponseWriter, r *http.Request) bool {
		if !d.chance(trouble) {
			return false
		}
		switch d.r.IntN(4) {
		case 0: // The request never arrives.
			w.WriteHeader(502)
		case 1: // The answer is lost.
			d.fake.Do(&silent{header: http.Header{}}, r)
			w.WriteHeader(502)
		case 2: // Pit stops before the answer.
			d.fake.Do(&silent{header: http.Header{}}, r)
			stop()
			w.WriteHeader(502)
		case 3:
			w.WriteHeader(422)
		}
		return true
	})
	defer d.fake.Fault(nil)
	for range 1 + d.r.IntN(8) {
		if d.chance(10) { // Somebody is faster than Pit.
			d.commitOnMain()
		}
		if _, err := d.sql.Exec(d.Context(), `UPDATE jobs SET run_after = now() WHERE state = 'pending' AND kind IN ('test', 'clean')`); err != nil {
			d.Fatal(err)
		}
		ctx, cancel := context.WithCancel(d.Context())
		stop = cancel
		_, err := d.tests.Once(ctx)
		stopped := ctx.Err() != nil
		cancel()
		if err != nil && !stopped {
			d.Fatal(err)
		}
		if stopped { // The next start of the engine.
			if err := d.db.ContinueQueue(d.Context()); err != nil {
				d.Fatal(err)
			}
		}
	}
}

// calm is the evening. GitHub works, all workflows pass, and nobody disturbs Pit.
func (d *randomDay) calm() {
	d.Log("calm")
	if len(d.late) > 0 {
		d.lateRuns()
	}
	d.fake.Before(d.watch)
	for range 40 {
		d.read()
		d.look()
		if d.one(`SELECT count(*)::text FROM queue_entries WHERE ended_at IS NULL`) == "0" && len(d.branches()) == 0 {
			return
		}
		d.finish("success")
		if d.one(`SELECT count(*)::text FROM pauses WHERE ended_at IS NULL`) != "0" {
			d.say(d.any(), "/pit resume")
		}
	}
	for _, n := range d.prs {
		d.Logf("%+v\n%s", d.item(n), d.text(n))
	}
	d.Fatalf("the queue is stuck, branches %q", d.branches())
}

func (d *randomDay) check() {
	var ours []string
	for at := d.main(); at != ""; {
		c := d.fake.Commit(at)
		if !d.people[at] {
			ours = append(ours, at)
			if !d.passed[at] || len(c.Parents) != 2 {
				d.Errorf("%+v is on the target branch, but did not pass", c)
			}
		}
		at = ""
		if len(c.Parents) > 0 {
			at = c.Parents[0]
		}
	}
	slices.Sort(ours)
	saved := strings.Fields(d.one(`SELECT coalesce(string_agg(merge_sha, ' ' ORDER BY merge_sha), '') FROM candidates WHERE result = 'landed'`))
	if d.rewrote { // Then commits of Pit can be gone.
		saved = slices.DeleteFunc(saved, func(sha string) bool { return !slices.Contains(ours, sha) })
	}
	if !slices.Equal(ours, saved) {
		d.Errorf("on the target branch %q, in the database %q", ours, saved)
	}
	d.Logf("landed %d", len(ours))
	d.landed.Add(int64(len(ours)))
}
