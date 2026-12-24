// Command modeltest checks if the AI model of a policy file is good enough for the warnings of Pit. It asks the real
// model about prepared issues of an invoicing app. It needs no database and no GitHub.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/ai"
	"github.com/CrisH2307/Pit/engine/internal/compare"
	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/draft"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

//go:embed cases.json
var prepared []byte

type cases struct {
	Baseline []string // The first one is clause #1.1, the second one #2.1.
	Issues   []issue
}

type issue struct {
	Title, Text string
	Clash       int   // the baseline clause that the AI must find, or 0
	Maybe       []int // Clauses for which a warning is neither right nor wrong. People can see it both ways.
}

const (
	maxFalse = 1
	tries    = 3 // for one question. Free servers are often busy
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, os.Stdout, time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, "modeltest:", err)
		os.Exit(1)
	}
}

// patient asks again if there is no good answer, and adds up the costs.
type patient struct {
	client *ai.Client
	out    io.Writer
	wait   time.Duration // the longest one
	cost   int64
}

func (p *patient) Ask(ctx context.Context, q ai.Question) (answer ai.Answer, err error) {
	for try := 1; ; try++ {
		var cost int64
		answer, cost, err = p.client.Try(ctx, q)
		p.cost += cost
		if err != nil || answer.Reason == "" || try == tries {
			return answer, err
		}
		wait := min(answer.Again, p.wait)
		fmt.Fprintf(p.out, "  %s. Next try in %s.\n", answer.Reason, wait)
		select {
		case <-ctx.Done():
			return answer, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func run(ctx context.Context, getenv func(string) string, out io.Writer, wait time.Duration) error {
	if getenv("PIT_POLICY_FILE") == "" {
		return errors.New("PIT_POLICY_FILE is not set")
	}
	rules, err := policy.Load(getenv("PIT_POLICY_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_POLICY_FILE: %w", err)
	}
	if rules.AI == nil {
		return errors.New("the policy file has no AI")
	}
	key, err := policy.ReadKey(getenv("PIT_AI_KEY_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_AI_KEY_FILE: %w", err)
	}
	var c cases
	if err := json.Unmarshal(prepared, &c); err != nil {
		return err
	}
	model := &patient{client: ai.New(*rules.AI, key, nil, nil, slog.New(slog.DiscardHandler)), out: out, wait: wait}
	fmt.Fprintf(out, "Model: %s. %d issues, %d clauses that count already.\n", rules.AI.Models[0].Name, len(c.Issues), len(c.Baseline))

	var found, clashes, wrong, broken int
	for i, it := range c.Issues {
		fmt.Fprintf(out, "\n%s\n", it.Title)
		number := len(c.Baseline) + i + 1
		warned, reason, err := warnings(ctx, out, model, number, it, c.Baseline)
		if err != nil {
			return err
		}
		if it.Clash > 0 {
			clashes++
		}
		if reason != "" {
			broken++
			fmt.Fprintf(out, "  NO RESULT: %s\n", reason)
			continue
		}
		switch {
		case slices.Contains(warned, it.Clash):
			found++
			fmt.Fprintf(out, "  found the clash with #%d.1\n", it.Clash)
		case it.Clash > 0:
			fmt.Fprintf(out, "  MISSED the clash with #%d.1: %s\n", it.Clash, c.Baseline[it.Clash-1])
		case len(warned) == 0:
			fmt.Fprintln(out, "  no warning, which is right")
		}
		for _, w := range warned {
			if w != it.Clash && !slices.Contains(it.Maybe, w) {
				wrong++
				fmt.Fprintf(out, "  FALSE WARNING about #%d.1: %s\n", w, c.Baseline[w-1])
			}
		}
	}
	fmt.Fprintf(out, "\nClashes found: %d of %d. False warnings: %d. No result: %d. Cost: at most %.4f US dollars.\n",
		found, clashes, wrong, broken, float64(model.cost)/1e6)
	if found < clashes || wrong > maxFalse || broken > 0 {
		return fmt.Errorf("the model did NOT pass. It must find all clashes, with at most %d false warning and a result for each issue", maxFalse)
	}
	fmt.Fprintln(out, "The model passed. This is a small test, so it can still miss a clash in your repository.")
	return nil
}

// warnings does the same two steps as Pit: it lets the AI read the clauses out of the issue, and then compare them. It
// returns the numbers of the baseline clauses with a warning, or a reason why there is no result.
func warnings(ctx context.Context, out io.Writer, model compare.AI, number int, it issue, baseline []string) (warned []int, reason string, err error) {
	text := domain.IssueText(it.Title, "<p>"+strings.ReplaceAll(html.EscapeString(it.Text), "\n\n", "</p><p>")+"</p>")
	read, answer, err := draft.Ask(ctx, model, ai.Question{Input: text})
	if err != nil || answer.Reason != "" {
		return nil, answer.Reason, err
	}
	if len(read.Clauses) == 0 {
		return nil, "the AI found no requirement in the text", nil
	}
	for i, c := range read.Clauses {
		fmt.Fprintf(out, "  #%d.%d %s\n", number, i+1, c)
	}
	var old []store.Clause
	for i, c := range baseline {
		old = append(old, store.Clause{ClauseRef: domain.ClauseRef{Issue: i + 1, Position: 1}, Text: c})
	}
	list, complete, answer, err := compare.Ask(ctx, model, ai.Question{}, number, &store.Requirement{Clauses: read.Clauses}, old)
	if err != nil || answer.Reason != "" {
		return nil, answer.Reason, err
	}
	if !complete {
		return nil, "a part of the AI answer was not usable", nil
	}
	for _, c := range list {
		fmt.Fprintf(out, "  #%d.%d and %s: %s\n", number, c.Position, c.Old.ClauseRef, c.Why)
		if !slices.Contains(warned, c.Old.Issue) {
			warned = append(warned, c.Old.Issue)
		}
	}
	return warned, "", nil
}
