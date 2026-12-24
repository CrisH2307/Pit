package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

func env(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

// settings returns a complete set of settings with a fake GitHub.
func settings(t *testing.T) map[string]string {
	key := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(key, githubtest.Key(), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(rules, []byte(`{"approvers": ["maintainer"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"DATABASE_URL": testdb.URL(t), "PIT_APP_ID": githubtest.AppID, "PIT_PRIVATE_KEY_FILE": key, "PIT_POLICY_FILE": rules,
		"PIT_REPO": githubtest.Repo, "PIT_GITHUB_API": githubtest.New(t).URL,
	}
}

// stopAt collects the logs and cancels the run when a text appears.
type stopAt struct {
	mu sync.Mutex
	bytes.Buffer
	text   string
	cancel context.CancelFunc
}

func (s *stopAt) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(string(p), s.text) {
		s.cancel()
	}
	return s.Buffer.Write(p)
}

func TestRunStopsWhenCancelled(t *testing.T) {
	vars := settings(t)
	vars["PIT_WEBHOOK_SECRET"], vars["PIT_WEBHOOK_ADDR"] = "webhook test", "127.0.0.1:0"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logs := &stopAt{text: "engine started", cancel: cancel}
	if err := run(ctx, env(vars), logs); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	if got := logs.String(); !strings.Contains(got, "engine stopped") {
		t.Fatalf("logs = %q", got)
	}
}

// Some versions of Go give the context a special cause when a signal ends it.
func TestStopBySignalIsNotAnError(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	logs := &stopAt{text: "engine started", cancel: func() { cancel(errors.New("interrupt signal received")) }}
	if err := run(ctx, env(settings(t)), logs); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	if got := logs.String(); !strings.Contains(got, "engine stopped") {
		t.Fatalf("logs = %q", got)
	}
}

func TestStopDuringTheStartIsNotAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, env(settings(t)), &bytes.Buffer{}); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
}

func TestRunUsesLogLevel(t *testing.T) {
	vars := settings(t)
	vars["PIT_LOG_LEVEL"] = "error"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	time.AfterFunc(time.Second, cancel)
	var logs bytes.Buffer
	if err := run(ctx, env(vars), &logs); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Fatalf("logs = %q, want none at level error", logs.String())
	}
}

func TestRunRejectsBadSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		vars map[string]string
		want string
	}{
		"unknown level": {map[string]string{"PIT_LOG_LEVEL": "loud", "DATABASE_URL": "postgres://x"}, "PIT_LOG_LEVEL"},
		"no database":   {nil, "DATABASE_URL"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel() // If the setting is accepted by mistake, run returns instead of waiting.
			err := run(ctx, env(tc.vars), &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run() = %v, want an error that names %s", err, tc.want)
			}
		})
	}
}

func TestRunNeedsACorrectPolicyFile(t *testing.T) {
	vars := settings(t)
	if err := os.WriteFile(vars["PIT_POLICY_FILE"], []byte(`{"approvers": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := run(ctx, env(vars), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "PIT_POLICY_FILE: approvers") {
		t.Fatalf("run() = %v, want an error about the policy file", err)
	}
}

// The whole engine, with its real settings: only the approver of the policy file gets an answer.
func TestRunUsesThePolicyFileAndTheTargetBranch(t *testing.T) {
	vars := settings(t)
	fake := githubtest.New(t)
	vars["PIT_GITHUB_API"], vars["PIT_TARGET_BRANCH"] = fake.URL, "qa"
	sql, err := pgxpool.New(t.Context(), vars["DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	defer sql.Close()
	runUntil := func(done func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		go func() {
			for ctx.Err() == nil && !done() {
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
		}()
		if err := run(ctx, env(vars), &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	runUntil(func() bool {
		var target string
		return sql.QueryRow(t.Context(), `SELECT target_branch FROM repos WHERE polled_at IS NOT NULL`).Scan(&target) == nil && target == "qa"
	})
	forStranger, forApprover := fake.Open("one", false), fake.Open("two", false)
	fake.AddComment(forStranger, "stranger", "/pit queue")
	fake.AddComment(forApprover, "maintainer", "/pit queue")
	answered := func(number int) bool {
		return slices.ContainsFunc(fake.Comments(number), func(c githubtest.Comment) bool {
			return strings.Contains(c.Body, "Last command")
		})
	}
	runUntil(func() bool {
		var waiting int
		err := sql.QueryRow(t.Context(), `SELECT count(*) FROM commands WHERE outcome IS NULL`).Scan(&waiting)
		return err == nil && waiting == 0 && answered(forApprover)
	})
	if !answered(forApprover) || answered(forStranger) {
		t.Fatalf("answers: approver %v, stranger %v", answered(forApprover), answered(forStranger))
	}
	var target string
	if err := sql.QueryRow(t.Context(), `SELECT target_branch FROM repos`).Scan(&target); err != nil || target != "qa" {
		t.Fatalf("target branch = %q, %v", target, err)
	}
}

func TestRunStopsIfTheWebhookServerCannotStart(t *testing.T) {
	vars := settings(t)
	vars["PIT_WEBHOOK_SECRET"], vars["PIT_WEBHOOK_ADDR"] = "webhook test", "not an address"
	err := run(t.Context(), env(vars), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "webhook server") {
		t.Fatalf("run() = %v, want an error about the webhook server", err)
	}
}

func TestServeWaitsForARunningRequest(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	ctx, cancel := context.WithCancel(t.Context())
	var finished atomic.Bool
	hook := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		cancel()
		time.Sleep(200 * time.Millisecond)
		finished.Store(true)
	})
	go func() {
		for ctx.Err() == nil { // until the server listens
			if res, err := http.Post("http://"+addr+"/webhook", "", nil); err == nil {
				res.Body.Close()
			}
		}
	}()
	if err := serve(ctx, addr, hook); err != nil || !finished.Load() {
		t.Fatalf("serve() = %v, request finished: %v", err, finished.Load())
	}
}

func TestRunDoesNotShowThePassword(t *testing.T) {
	hidden := "visibletext"
	address := url.URL{Scheme: "postgres", User: url.UserPassword("pit", hidden), Host: "127.0.0.1:1", Path: "/pit"}
	vars := settings(t)
	vars["DATABASE_URL"] = address.String()
	err := run(t.Context(), env(vars), &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), hidden) {
		t.Fatalf("run() = %v, want an error without the password", err)
	}
}
