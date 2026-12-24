package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/testdb"
)

func env(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

// stopAt collects the logs and cancels the run when a text appears.
type stopAt struct {
	bytes.Buffer
	text   string
	cancel context.CancelFunc
}

func (s *stopAt) Write(p []byte) (int, error) {
	if strings.Contains(string(p), s.text) {
		s.cancel()
	}
	return s.Buffer.Write(p)
}

func TestRunStopsWhenCancelled(t *testing.T) {
	url := testdb.URL(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logs := &stopAt{text: "engine started", cancel: cancel}
	if err := run(ctx, env(map[string]string{"DATABASE_URL": url}), logs); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	if got := logs.String(); !strings.Contains(got, "engine stopped") {
		t.Fatalf("logs = %q", got)
	}
}

func TestStopDuringTheStartIsNotAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, env(map[string]string{"DATABASE_URL": testdb.URL(t)}), &bytes.Buffer{}); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
}

func TestRunUsesLogLevel(t *testing.T) {
	url := testdb.URL(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	time.AfterFunc(time.Second, cancel)
	var logs bytes.Buffer
	if err := run(ctx, env(map[string]string{"DATABASE_URL": url, "PIT_LOG_LEVEL": "error"}), &logs); err != nil {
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

func TestRunDoesNotShowThePassword(t *testing.T) {
	hidden := "visibletext"
	address := url.URL{Scheme: "postgres", User: url.UserPassword("pit", hidden), Host: "127.0.0.1:1", Path: "/pit"}
	err := run(t.Context(), env(map[string]string{"DATABASE_URL": address.String()}), &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), hidden) {
		t.Fatalf("run() = %v, want an error without the password", err)
	}
}
