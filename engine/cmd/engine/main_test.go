package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

func env(level string) func(string) string {
	return func(key string) string {
		if key == "PIT_LOG_LEVEL" {
			return level
		}
		return ""
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var logs bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- run(ctx, env(""), &logs) }()

		synctest.Wait()
		if got := logs.String(); !strings.Contains(got, "engine started") || strings.Contains(got, "engine stopped") {
			t.Fatalf("before cancel, logs = %q", got)
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("run() = %v, want nil", err)
		}
		if got := logs.String(); !strings.Contains(got, "engine stopped") {
			t.Fatalf("after cancel, logs = %q", got)
		}
	})
}

func TestRunUsesLogLevel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var logs bytes.Buffer
	if err := run(ctx, env("error"), &logs); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Fatalf("logs = %q, want none at level error", logs.String())
	}
}

func TestRunRejectsUnknownLogLevel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // If the level is accepted by mistake, run returns instead of waiting.
	err := run(ctx, env("loud"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "PIT_LOG_LEVEL") {
		t.Fatalf("run() = %v, want an error that names PIT_LOG_LEVEL", err)
	}
}
