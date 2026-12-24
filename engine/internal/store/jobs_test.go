package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Store) item(t *testing.T, number int) (id int64) {
	t.Helper()
	s.mustExec(t, `INSERT INTO repos (full_name) VALUES ('o/r') ON CONFLICT DO NOTHING`)
	err := s.pool.QueryRow(t.Context(),
		`INSERT INTO work_items (repo_id, number) SELECT id, $1 FROM repos RETURNING id`, number).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (s *Store) request(t *testing.T, item int64, kind Kind) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		return Request(t.Context(), tx, item, kind)
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *Store) claim(t *testing.T) *Job {
	t.Helper()
	j, err := s.Claim(t.Context(), Refresh, Comment)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (s *Store) mustClaim(t *testing.T) *Job {
	t.Helper()
	j := s.claim(t)
	if j == nil {
		t.Fatal("no job to claim")
	}
	return j
}

func (s *Store) state(t *testing.T, id int64) (state string) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), `SELECT state FROM jobs WHERE id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func (s *Store) endLease(t *testing.T, j *Job) {
	t.Helper()
	s.mustExec(t, `UPDATE jobs SET lease_until = now() - interval '1 second' WHERE id = $1`, j.ID)
}

// rename is a result that a test can see.
func rename(name string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE repos SET full_name = $1`, name)
		return err
	}
}

func (s *Store) name(t *testing.T) (name string) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), `SELECT full_name FROM repos`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestAC3_ExpiredWorkerCannotSave(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Refresh)

	old := s.mustClaim(t)
	if j := s.claim(t); j != nil {
		t.Fatalf("claimed %+v while its lease was valid", j)
	}
	s.endLease(t, old)
	current := s.mustClaim(t)
	if current.ID != old.ID || current.Token <= old.Token {
		t.Fatalf("second claim = %+v, want the same job as %+v with a higher token", current, old)
	}

	for name, end := range map[string]func() error{
		"Finish":   func() error { return s.Finish(t.Context(), old, rename("old/result")) },
		"Fail":     func() error { return s.Fail(t.Context(), old, errors.New("late")) },
		"Postpone": func() error { return s.Postpone(t.Context(), old, time.Hour) },
	} {
		if err := end(); !errors.Is(err, ErrStale) {
			t.Errorf("%s by the old worker = %v, want ErrStale", name, err)
		}
	}
	if got := s.name(t); got != "o/r" {
		t.Fatalf("the old worker saved %q", got)
	}

	if err := s.Finish(t.Context(), current, rename("new/result")); err != nil {
		t.Fatal(err)
	}
	if got, state := s.name(t), s.state(t, current.ID); got != "new/result" || state != "done" {
		t.Fatalf("name = %q, state = %q", got, state)
	}
	if err := s.Finish(t.Context(), current, rename("again/result")); !errors.Is(err, ErrStale) {
		t.Fatalf("a second Finish = %v, want ErrStale", err)
	}
}

func TestFailedSaveKeepsTheClaim(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Refresh)
	j := s.mustClaim(t)
	broken := errors.New("broken")
	if err := s.Finish(t.Context(), j, func(pgx.Tx) error { return broken }); !errors.Is(err, broken) {
		t.Fatalf("err = %v", err)
	}
	if got := s.state(t, j.ID); got != "running" {
		t.Fatalf("state = %q, want running", got)
	}
}

func TestRequestsAreCombined(t *testing.T) {
	s := open(t)
	item := s.item(t, 1)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { s.request(t, item, Refresh) })
	}
	wg.Wait()
	j := s.mustClaim(t)
	if other := s.claim(t); other != nil {
		t.Fatalf("ten requests gave a second job: %+v", other)
	}

	// A request during the work makes the job run once more.
	s.request(t, item, Refresh)
	if other := s.claim(t); other != nil {
		t.Fatalf("a second worker got the running job: %+v", other)
	}
	if err := s.Finish(t.Context(), j, rename("a/b")); err != nil {
		t.Fatal(err)
	}
	j = s.mustClaim(t)
	if err := s.Finish(t.Context(), j, rename("c/d")); err != nil {
		t.Fatal(err)
	}
	if j := s.claim(t); j != nil {
		t.Fatalf("job ran a third time: %+v", j)
	}
}

func TestRequestIsPartOfTheCallersTransaction(t *testing.T) {
	s := open(t)
	item := s.item(t, 1)
	stop := errors.New("stop")
	err := pgx.BeginFunc(t.Context(), s.pool, func(tx pgx.Tx) error {
		return errors.Join(Request(t.Context(), tx, item, Refresh), stop)
	})
	if !errors.Is(err, stop) || s.claim(t) != nil {
		t.Fatal("a cancelled transaction left a job")
	}
}

func TestOldestRequestFirst(t *testing.T) {
	s := open(t)
	a, b := s.item(t, 1), s.item(t, 2)
	s.request(t, a, Refresh)
	s.request(t, b, Refresh)
	first := s.mustClaim(t)
	if first.WorkItemID != a {
		t.Fatalf("claimed item %d first, want %d", first.WorkItemID, a)
	}
	if err := s.Finish(t.Context(), first, rename("a/b")); err != nil {
		t.Fatal(err)
	}
	s.request(t, a, Refresh) // The row is old, but the request is new.
	if j := s.mustClaim(t); j.WorkItemID != b {
		t.Fatalf("claimed item %d, want %d, which waited longer", j.WorkItemID, b)
	}
}

func TestFailStopsAndStartsAgain(t *testing.T) {
	s := open(t)
	item := s.item(t, 1)
	s.request(t, item, Refresh)
	var id int64
	failUntilStopped := func() {
		t.Helper()
		for i := 1; ; i++ {
			j := s.mustClaim(t)
			id = j.ID
			if err := s.Fail(t.Context(), j, errors.New("no")); err != nil {
				t.Fatal(err)
			}
			if s.state(t, id) == "failed" {
				if i != MaxAttempts {
					t.Fatalf("stopped after %d attempts, want %d", i, MaxAttempts)
				}
				return
			}
			if s.claim(t) != nil {
				t.Fatal("no wait after a failure")
			}
			s.mustExec(t, `UPDATE jobs SET run_after = now()`)
		}
	}
	failUntilStopped()
	if n, err := s.RetryFailed(t.Context()); err != nil || n != 1 {
		t.Fatalf("RetryFailed = %d, %v", n, err)
	}
	failUntilStopped()
	s.request(t, item, Refresh)
	if err := s.Finish(t.Context(), s.mustClaim(t), rename("a/b")); err != nil {
		t.Fatal(err)
	}
}

func TestJobThatAlwaysCrashesStops(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Refresh)
	var j *Job
	for i := range MaxAttempts {
		next := s.claim(t)
		if next == nil {
			t.Fatalf("no job at claim %d", i+1)
		}
		j = next
		s.endLease(t, j)
	}
	if next := s.claim(t); next != nil {
		t.Fatalf("claimed %+v after %d crashes", next, MaxAttempts)
	}
	if got := s.state(t, j.ID); got != "failed" {
		t.Fatalf("state = %q, want failed", got)
	}
}

func TestPostponeIsNotAFailure(t *testing.T) {
	s := open(t)
	item := s.item(t, 1)
	s.request(t, item, Refresh)
	for range MaxAttempts + 2 {
		if err := s.Postpone(t.Context(), s.mustClaim(t), time.Hour); err != nil {
			t.Fatal(err)
		}
		if n := s.number(t, `SELECT attempts FROM jobs`); n != 0 {
			t.Fatalf("attempts = %d, want 0", n)
		}
		s.request(t, item, Refresh) // A new request must not cut the wait short.
		if s.claim(t) != nil {
			t.Fatal("the job did not wait")
		}
		s.mustExec(t, `UPDATE jobs SET run_after = now()`)
	}
}

// Polling asks again each minute for as long as the database differs from GitHub.
func TestNewRequestsDoNotKeepABrokenJobAlive(t *testing.T) {
	for name, breakJob := range map[string]func(*testing.T, *Store, *Job){
		"error": func(t *testing.T, s *Store, j *Job) {
			if err := s.Fail(t.Context(), j, errors.New("no")); err != nil {
				t.Fatal(err)
			}
		},
		"crash": func(t *testing.T, s *Store, j *Job) { s.endLease(t, j) },
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			var logs bytes.Buffer
			s.log = slog.New(slog.NewTextHandler(&logs, nil))
			item := s.item(t, 1)
			s.request(t, item, Refresh)
			for i := range MaxAttempts {
				j := s.mustClaim(t)
				if j.Attempts != i {
					t.Fatalf("attempts = %d, want %d", j.Attempts, i)
				}
				if i < MaxAttempts-1 {
					s.request(t, item, Refresh)
				}
				breakJob(t, s, j)
				if i < MaxAttempts-1 && name == "error" && s.claim(t) != nil {
					t.Fatal("no wait after a failure")
				}
				s.mustExec(t, `UPDATE jobs SET run_after = now()`)
			}
			if j := s.claim(t); j != nil {
				t.Fatal("the broken job still runs")
			}
			if n := strings.Count(logs.String(), "job stopped"); n != 1 {
				t.Fatalf("logged %d times, want 1: %s", n, &logs)
			}
			s.request(t, item, Refresh) // Something new happened, so it gets a new start.
			if j := s.mustClaim(t); j.Attempts != 0 {
				t.Fatalf("attempts = %d, want 0", j.Attempts)
			}
		})
	}
}

func TestBeforeWriteNeedsTheCurrentClaim(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Comment)
	old := s.mustClaim(t)
	if err := s.BeforeWrite(t.Context(), old, time.Second, time.Minute); err != nil {
		t.Fatal(err)
	}
	s.endLease(t, old)
	s.mustClaim(t)
	if err := s.BeforeWrite(t.Context(), old, time.Second, time.Minute); !errors.Is(err, ErrStale) {
		t.Fatalf("BeforeWrite() = %v, want ErrStale", err)
	}
}

func TestFinishForgetsEarlierFailures(t *testing.T) {
	s := open(t)
	item := s.item(t, 1)
	s.request(t, item, Refresh)
	if err := s.Fail(t.Context(), s.mustClaim(t), errors.New("no")); err != nil {
		t.Fatal(err)
	}
	s.mustExec(t, `UPDATE jobs SET run_after = now()`)
	if err := s.Finish(t.Context(), s.mustClaim(t), func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := s.number(t, `SELECT attempts + length(last_error) FROM jobs`); n != 0 {
		t.Fatal("the finished job still shows a failure")
	}
}

func TestFailStoresAnyText(t *testing.T) {
	s := open(t)
	for i, text := range []string{"cut \xe2\x82", "zero \x00 character", strings.Repeat("é", 2000)} {
		s.request(t, s.item(t, i+1), Refresh)
		j := s.mustClaim(t)
		if err := s.Fail(t.Context(), j, errors.New(text)); err != nil {
			t.Errorf("%.20q: %v", text, err)
		}
		if n := s.number(t, `SELECT length(last_error) FROM jobs WHERE id = $1`, j.ID); n < 5 || n > 1000 {
			t.Errorf("%.20q: stored %d characters", text, n)
		}
	}
}

func TestLease(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Refresh)
	s.mustClaim(t)
	if n := s.number(t, `SELECT extract(epoch FROM lease_until - now())::int FROM jobs`); n < 50 || n > 60 {
		t.Fatalf("the lease is %d seconds, want 60", n)
	}
}

func TestEachJobGoesToOneWorker(t *testing.T) {
	s := open(t)
	const jobs = 300
	for n := range jobs {
		s.request(t, s.item(t, n+1), Refresh)
	}
	var mu sync.Mutex
	claims := map[int64]int{}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for {
				j, err := s.Claim(t.Context(), Refresh)
				if err != nil {
					t.Error(err)
				}
				if j == nil {
					return
				}
				mu.Lock()
				claims[j.ID]++
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	for id, n := range claims {
		if n != 1 {
			t.Fatalf("job %d was given out %d times", id, n)
		}
	}
	if len(claims) != jobs {
		t.Fatalf("gave out %d jobs, want %d", len(claims), jobs)
	}
}

func TestClaimSkipsALockedJob(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Refresh)
	second := s.item(t, 2)
	s.request(t, second, Refresh)
	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM jobs ORDER BY requested_at, id LIMIT 1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if j, err := s.Claim(ctx, Refresh); err != nil || j == nil || j.WorkItemID != second {
		t.Fatalf("Claim() = %+v, %v, want the second item without a wait", j, err)
	}
}

func TestClaimOnlyTakesTheGivenKinds(t *testing.T) {
	s := open(t)
	s.request(t, s.item(t, 1), Comment)
	if j, err := s.Claim(t.Context(), Refresh); j != nil || err != nil {
		t.Fatalf("Claim() = %v, %v, want no job", j, err)
	}
}

// Many workers and requests at once, with lost leases. No request may be lost, and two workers may never
// save for the same claim.
func TestManyWorkers(t *testing.T) {
	s := open(t)
	const items, requests, workers = 5, 200, 8
	var ids []int64
	for n := range items {
		ids = append(ids, s.item(t, n+1))
	}
	s.mustExec(t, `CREATE TABLE saved (job bigint, token bigint, PRIMARY KEY (job, token))`)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var requesting, working sync.WaitGroup
	for range 4 {
		requesting.Go(func() {
			for range requests / 4 {
				s.request(t, ids[rand.IntN(items)], Refresh)
			}
		})
	}
	stop := make(chan struct{})
	for range workers {
		working.Go(func() {
			for {
				j, err := s.Claim(ctx, Refresh, Comment)
				if err != nil {
					t.Error(err)
					return
				}
				if j == nil {
					select {
					case <-stop:
						return
					case <-time.After(time.Millisecond):
						continue
					}
				}
				if rand.IntN(10) == 0 { // This worker is too slow and loses its lease.
					if _, err := s.pool.Exec(ctx, `UPDATE jobs SET attempts = 0, lease_until = now() - interval '1 second'
						WHERE id = $1 AND token = $2 AND state = 'running'`, j.ID, j.Token); err != nil {
						t.Error(err)
						return
					}
					time.Sleep(time.Millisecond)
				}
				err = s.Finish(ctx, j, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `INSERT INTO saved VALUES ($1, $2)`, j.ID, j.Token)
					return err
				})
				if err != nil && !errors.Is(err, ErrStale) {
					t.Error(err)
					return
				}
			}
		})
	}
	requesting.Wait()
	for s.number(t, `SELECT count(*) FROM jobs WHERE state <> 'done'`) > 0 {
		if ctx.Err() != nil {
			t.Fatal("the jobs did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	working.Wait()
	if n := s.number(t, `SELECT sum(wanted_rev) FROM jobs`); n != requests {
		t.Errorf("counted %d requests, want %d", n, requests)
	}
	if n := s.number(t, `SELECT count(*) FROM jobs WHERE done_rev <> wanted_rev`); n != 0 {
		t.Errorf("%d jobs lost a request", n)
	}
}

func TestBackoff(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: 10 * time.Second, 1: 20 * time.Second, 6: 640 * time.Second, 99: 640 * time.Second} {
		t.Run(fmt.Sprint(attempts), func(t *testing.T) {
			if got := backoff(attempts); got != want {
				t.Fatalf("backoff(%d) = %v, want %v", attempts, got, want)
			}
		})
	}
}

func TestSavesDoNotBlockEachOther(t *testing.T) {
	s := open(t)
	one, two := s.item(t, 1), s.item(t, 2)
	s.request(t, one, Refresh)
	s.request(t, two, Refresh)
	s.request(t, one, Comment)
	s.request(t, two, Comment)
	first, err := s.Claim(t.Context(), Refresh)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Claim(t.Context(), Refresh)
	if err != nil {
		t.Fatal(err)
	}
	started, met := make(chan bool), make(chan bool)
	done := make(chan error)
	go func() {
		done <- s.Finish(t.Context(), first, func(tx pgx.Tx) error {
			if err := Request(t.Context(), tx, two, Comment); err != nil {
				return err
			}
			close(started)
			select {
			case <-met:
			case <-time.After(300 * time.Millisecond): // The other one waits.
			}
			return Request(t.Context(), tx, one, Comment)
		})
	}()
	<-started
	err = s.Finish(t.Context(), second, func(tx pgx.Tx) error {
		if err := Request(t.Context(), tx, one, Comment); err != nil {
			return err
		}
		close(met)
		return Request(t.Context(), tx, two, Comment)
	})
	if other := <-done; err != nil || other != nil {
		t.Fatalf("%v and %v", err, other)
	}
}
