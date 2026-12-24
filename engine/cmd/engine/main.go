// Command engine is the Pit service. For now it only starts, reads its settings and stops cleanly.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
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

	log.Info("engine started")
	<-ctx.Done()
	log.Info("engine stopped")
	return nil
}
