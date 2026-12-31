// Command engine is the Pit service. For now it copies the issues and pull requests of one repository into its
// database, reads clauses out of the issues, and keeps one comment on each new or changed item.
package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/ai"
	"github.com/CrisH2307/Pit/engine/internal/approval"
	"github.com/CrisH2307/Pit/engine/internal/command"
	"github.com/CrisH2307/Pit/engine/internal/comment"
	"github.com/CrisH2307/Pit/engine/internal/compare"
	"github.com/CrisH2307/Pit/engine/internal/draft"
	"github.com/CrisH2307/Pit/engine/internal/github"
	"github.com/CrisH2307/Pit/engine/internal/intake"
	"github.com/CrisH2307/Pit/engine/internal/jobs"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/propose"
	"github.com/CrisH2307/Pit/engine/internal/queue"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Getenv, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "engine:", err)
		os.Exit(1)
	}
}

// run takes its settings and output as arguments so that tests need no real process.
func run(ctx context.Context, getenv func(string) string, logs io.Writer) error {
	var level slog.Level // The zero value is info.
	if v := getenv("PIT_LOG_LEVEL"); v != "" {
		if err := level.UnmarshalText([]byte(v)); err != nil {
			return fmt.Errorf("PIT_LOG_LEVEL: %w", err)
		}
	}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level}))

	for _, name := range []string{"DATABASE_URL", "PIT_APP_ID", "PIT_PRIVATE_KEY_FILE", "PIT_REPO", "PIT_POLICY_FILE"} {
		if getenv(name) == "" {
			return fmt.Errorf("%s is not set", name)
		}
	}
	key, err := os.ReadFile(getenv("PIT_PRIVATE_KEY_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_PRIVATE_KEY_FILE: %w", err)
	}
	rules, err := policy.Load(getenv("PIT_POLICY_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_POLICY_FILE: %w", err)
	}
	aiKey, err := policy.ReadKey(getenv("PIT_AI_KEY_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_AI_KEY_FILE: %w", err)
	}
	api := cmp.Or(getenv("PIT_GITHUB_API"), "https://api.github.com")
	gh, err := github.New(api, getenv("PIT_APP_ID"), key, getenv("PIT_REPO"))
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, getenv("DATABASE_URL"), log)
	if ctx.Err() != nil {
		return nil // Pit was told to stop during the start.
	}
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.DraftAgain(ctx); ctx.Err() != nil {
		return nil
	} else if err != nil {
		return fmt.Errorf("ask for new drafts: %w", err)
	}
	if err := db.CompareAgain(ctx); ctx.Err() != nil {
		return nil
	} else if err != nil {
		return fmt.Errorf("ask for new comparisons: %w", err)
	}
	if err := db.ShowPulls(ctx); ctx.Err() != nil {
		return nil
	} else if err != nil {
		return fmt.Errorf("ask for new comments: %w", err)
	}
	if err := db.ContinueQueue(ctx); ctx.Err() != nil {
		return nil
	} else if err != nil {
		return fmt.Errorf("continue the queue: %w", err)
	}
	var model draft.AI // stays nil without an AI
	if rules.AI != nil {
		model = ai.New(*rules.AI, aiKey, gh.IsPrivate, db, log)
	}

	// If one part cannot go on, the others stop too.
	asked := ctx // ends when somebody stops Pit
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var parts sync.WaitGroup
	poller := &intake.Poller{
		GitHub: gh, Store: db, Repo: gh.Repo(), Target: getenv("PIT_TARGET_BRANCH"), Log: log,
		Every: intake.PollEvery, FullEvery: intake.FullEvery,
	}
	parts.Go(func() { poller.Run(ctx) })
	commands := queue.Commands(rules.Queue)
	maps.Copy(commands, approval.Commands)
	runner := &jobs.Runner{
		Store: db, Log: log, Idle: time.Second,
		Handlers: map[store.Kind]jobs.Handler{
			store.Refresh: intake.Refresh(gh, db),
			store.Comment: comment.Write(gh, db, rules.Queue),
			store.Check:   comment.Check,
			store.Box:     comment.Box(gh, db, log),

			store.RunCommands: command.Run(gh, db, rules.IsApprover, commands, log),
			store.ReadFiles:   queue.ReadFiles(gh, db),
		},
	}
	parts.Go(func() { runner.Run(ctx) })
	// The AI has its own runner, because the comments must not wait for it. There is only one, so the clauses of an
	// issue do not change while they are compared.
	drafts := &jobs.Runner{
		Store: db, Log: log, Idle: time.Second,
		Handlers: map[store.Kind]jobs.Handler{
			store.Draft:   draft.Run(db, model, rules.IsApprover),
			store.Compare: compare.Run(db, model, rules.IsApprover),

			store.ProposeRules: propose.Run(gh, db, model, rules.IsApprover),
		},
	}
	parts.Go(func() { drafts.Run(ctx) })
	// The tests have their own runner too. A step can take many requests. With one runner, no two steps run at once.
	tests := &jobs.Runner{
		Store: db, Log: log, Idle: time.Second,
		Handlers: map[store.Kind]jobs.Handler{store.RunTest: queue.Test(gh, db, rules.Queue), store.CleanUp: queue.Clean(gh, db)},
	}
	parts.Go(func() { tests.Run(ctx) })
	if secret := getenv("PIT_WEBHOOK_SECRET"); secret != "" {
		hook := &intake.Webhook{Store: db, Repo: gh.Repo(), Secret: secret, Log: log}
		parts.Go(func() {
			if err := serve(ctx, cmp.Or(getenv("PIT_WEBHOOK_ADDR"), "127.0.0.1:8080"), hook); err != nil {
				stop(fmt.Errorf("webhook server: %w", err))
			}
		})
	}

	log.Info("engine started", "repository", gh.Repo())
	parts.Wait()
	if asked.Err() == nil {
		return context.Cause(ctx)
	}
	log.Info("engine stopped")
	return nil
}

// serve receives webhooks until the context ends.
func serve(ctx context.Context, addr string, hook http.Handler) error {
	mux := http.NewServeMux()
	mux.Handle("/webhook", hook)
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Let running requests finish before the database closes.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return server.Shutdown(end)
}
