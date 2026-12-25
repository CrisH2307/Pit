// Command modeltest checks if the AI model of a policy file is good enough for the warnings of Pit. It asks the real
// model about prepared issues of an invoicing app. It needs no database and no GitHub.
package main

import (
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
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

// An issue has a text that the AI must read first, or a finished clause.
type issue struct {
	Title, Text, Clause string

	Clash int   // the baseline clause that the AI must find, or 0
	Must  bool  // The model fails if it misses this one, however many others it finds.
	Maybe []int // Clauses for which a warning is neither right nor wrong. People can see it both ways.
}

const (
	// A model must find 9 of 10 clashes. Of 14 issues, one may have a false warning, and of 20, one may have no result.
	minFound, maxFalse, maxBroken = 0.9, 1.0 / 14, 1.0 / 20

	goodCalls   = 2                // Pit also gives a model two calls for one text.
	longestWait = 30 * time.Minute // for a busy server, in the whole test. Free servers are often busy.
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, os.Stdout, sleep); err != nil {
		fmt.Fprintln(os.Stderr, "modeltest:", err)
		os.Exit(1)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// patient asks again if there is no good answer, and adds up the costs.
type patient struct {
	client *ai.Client
	out    io.Writer
	sleep  func(context.Context, time.Duration) error
	perDay int64 // what Pit may use per day
	cost   int64
	waited time.Duration // for a busy server
	warned bool
}

func (p *patient) Ask(ctx context.Context, q ai.Question) (ai.Answer, error) {
	calls := 0
	for {
		t, err := p.client.Try(ctx, q)
		p.cost += t.Cost
		switch {
		case err != nil:
			return ai.Answer{}, err
		case t.Highest > p.perDay:
			return ai.Answer{}, fmt.Errorf("one call can cost %s US dollars, but Pit uses at most a tenth of monthly_budget per day, which is %s. "+
				"Use a cheaper model, a lower max_output_tokens or a higher monthly_budget", dollars(t.Highest), dollars(p.perDay))
		case t.Highest > p.perDay/2 && !p.warned:
			p.warned = true
			fmt.Fprintf(p.out, "  Attention: one call can cost %s US dollars. This is too much for issues of people who are not approvers, so Pit will not analyse these.\n", dollars(t.Highest))
		}
		if t.Reason == "" {
			return t.Answer, nil
		}
		wait := 5 * time.Second
		if t.Refused {
			wait = t.Again
			if p.waited += wait; !t.Busy || p.waited > longestWait {
				return ai.Answer{}, fmt.Errorf("the test stopped, because %s", t.Reason)
			}
		} else if calls++; calls == goodCalls {
			return t.Answer, nil
		}
		fmt.Fprintf(p.out, "  %s. Next try in %s.\n", t.Reason, wait)
		if err := p.sleep(ctx, wait); err != nil {
			return ai.Answer{}, err
		}
	}
}

func dollars(millionths int64) string { return fmt.Sprintf("%.4f", float64(millionths)/1e6) }

func run(ctx context.Context, getenv func(string) string, out io.Writer, sleep func(context.Context, time.Duration) error) error {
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
	c, err := load(getenv("PIT_CASES_FILE"))
	if err != nil {
		return fmt.Errorf("PIT_CASES_FILE: %w", err)
	}
	size := compare.GroupSize
	if v := getenv("PIT_GROUP_SIZE"); v != "" {
		if size, err = strconv.Atoi(v); err != nil || size < 1 || size > compare.GroupSize {
			return fmt.Errorf("PIT_GROUP_SIZE must be a number from 1 to %d", compare.GroupSize)
		}
	}
	model := &patient{
		client: ai.New(*rules.AI, key, nil, nil, slog.New(slog.DiscardHandler)), out: out, sleep: sleep,
		perDay: int64(min(*rules.AI.MonthlyBudget*1e6, 1e12)) / 10,
	}
	fmt.Fprintf(out, "Model: %s. %d issues, %d clauses that count already.\n", rules.AI.Models[0].Name, len(c.Issues), len(c.Baseline))
	if size < len(c.Baseline) {
		fmt.Fprintf(out, "Each question has at most %d of these clauses, so an issue needs %d questions.\n", size, (len(c.Baseline)+size-1)/size)
	}

	var found, clashes, wrong, broken int
	missed := "" // an issue that the model must not miss
	total := func() {
		fmt.Fprintf(out, "\nClashes found: %d of %d. False warnings: %d. No result: %d. Cost: at most %s US dollars.\n",
			found, clashes, wrong, broken, dollars(model.cost))
	}
	for i, it := range c.Issues {
		fmt.Fprintf(out, "\n%d of %d. %s\n", i+1, len(c.Issues), it.Title+it.Clause)
		number := len(c.Baseline) + i + 1
		warned, complete, reason, err := warnings(ctx, out, model, number, it, c.Baseline, size)
		if err != nil {
			total()
			return err
		}
		if it.Clash > 0 {
			clashes++
		}
		if it.Must && !slices.Contains(warned, it.Clash) {
			missed = it.Title + it.Clause
		}
		if reason != "" {
			broken++
			fmt.Fprintf(out, "  NO RESULT: %s\n", reason)
			continue
		}
		if !complete {
			wrong++
			fmt.Fprintln(out, "  A PART OF THE ANSWER was not usable. This counts as a false warning.")
		}
		switch {
		case slices.Contains(warned, it.Clash):
			found++
			fmt.Fprintf(out, "  found the clash with #%d.1\n", it.Clash)
		case it.Clash > 0:
			fmt.Fprintf(out, "  MISSED the clash with #%d.1: %s\n", it.Clash, c.Baseline[it.Clash-1])
		case len(warned) == 0 && complete:
			fmt.Fprintln(out, "  no warning, which is right")
		}
		for _, w := range warned {
			if w != it.Clash && !slices.Contains(it.Maybe, w) {
				wrong++
				fmt.Fprintf(out, "  FALSE WARNING about #%d.1: %s\n", w, c.Baseline[w-1])
			}
		}
	}
	total()
	n := float64(len(c.Issues))
	needed, wrongLimit, brokenLimit := int(math.Ceil(float64(clashes)*minFound)), int(n*maxFalse), int(n*maxBroken)
	if found < needed || wrong > wrongLimit || broken > brokenLimit {
		return fmt.Errorf("the model did NOT pass. It must find %d clashes, with at most %d false warnings and at most %d issues without a result", needed, wrongLimit, brokenLimit)
	}
	if missed != "" {
		return fmt.Errorf("the model did NOT pass, because it must find the clash of the issue %q", missed)
	}
	fmt.Fprintln(out, "The model passed. It can still miss a clash in your repository.")
	return nil
}

// load reads the cases from a file, or takes the prepared ones if there is no file.
func load(path string) (c cases, err error) {
	text := prepared
	if path != "" {
		if text, err = os.ReadFile(path); err != nil {
			return c, err
		}
	}
	if err := json.Unmarshal(text, &c, json.MatchCaseInsensitiveNames(true), json.RejectUnknownMembers(true)); err != nil {
		return c, err
	}
	if len(c.Baseline) == 0 || len(c.Baseline) > compare.GroupSize || len(c.Issues) == 0 {
		return c, fmt.Errorf("it needs 1 to %d baseline clauses and at least one issue", compare.GroupSize)
	}
	if !slices.ContainsFunc(c.Issues, func(it issue) bool { return it.Clash > 0 }) {
		return c, errors.New("at least one issue needs a clash, or a model that finds nothing would pass")
	}
	for i, it := range c.Issues {
		if (it.Text == "") == (it.Clause == "") {
			return c, fmt.Errorf("issue %d needs a text or a clause, and not both", i+1)
		}
		for _, n := range append([]int{it.Clash}, it.Maybe...) {
			if n < 0 || n > len(c.Baseline) {
				return c, fmt.Errorf("issue %d names the baseline clause %d, which does not exist", i+1, n)
			}
		}
	}
	return c, nil
}

// warnings does the same steps as Pit: it lets the AI read the clauses out of a text, and then compare them. It
// returns the numbers of the baseline clauses with a warning and if the whole answer was usable, or a reason why there is no result.
func warnings(ctx context.Context, out io.Writer, model compare.AI, number int, it issue, baseline []string, size int) (warned []int, complete bool, reason string, err error) {
	clauses := []string{it.Clause}
	if it.Text != "" {
		text := domain.IssueText(it.Title, "<p>"+strings.ReplaceAll(html.EscapeString(it.Text), "\n\n", "</p><p>")+"</p>")
		read, answer, err := draft.Ask(ctx, model, ai.Question{Input: text})
		if err != nil || answer.Reason != "" {
			return nil, false, answer.Reason, err
		}
		if clauses = read.Clauses; len(clauses) == 0 {
			return nil, false, "the AI found no requirement in the text", nil
		}
		for i, c := range clauses {
			fmt.Fprintf(out, "  #%d.%d %s\n", number, i+1, c)
		}
	}
	var old []store.Clause
	for i, c := range baseline {
		old = append(old, store.Clause{ClauseRef: domain.ClauseRef{Issue: i + 1, Position: 1}, Text: c})
	}
	complete = true
	for group := range slices.Chunk(old, size) {
		list, all, answer, err := compare.Ask(ctx, model, ai.Question{}, number, &store.Requirement{Clauses: clauses}, group)
		if err != nil || answer.Reason != "" {
			return nil, false, answer.Reason, err
		}
		complete = complete && all
		for _, c := range list {
			fmt.Fprintf(out, "  #%d.%d and %s: %s\n", number, c.Position, c.Old.ClauseRef, c.Why)
			if !slices.Contains(warned, c.Old.Issue) {
				warned = append(warned, c.Old.Issue)
			}
		}
	}
	return warned, complete, "", nil
}
