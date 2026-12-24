// Package ai asks a language model, within the budget. The model has no tools. Its answer is only text, and the
// caller decides if the text has the right form.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/domain"
	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

const (
	callTime     = 45 * time.Second
	saveTime     = 5 * time.Second
	maxAnswer    = 1 << 20
	busyWait     = time.Minute      // The server is busy, or the answer was bad or from a wrong model.
	outageWait   = 10 * time.Minute // The server did not answer, or not correctly. Give it time, because a text has only 2 calls.
	largeWait    = 5 * time.Minute  // The request was too large. Some free servers mean the tokens of the last minute.
	settingsWait = time.Hour        // The server refused the request, for example because of a wrong key.
)

// These two answers can be better later, without a change of the settings.
const (
	busy     = "the AI server is busy"
	tooLarge = "the request was too large for the AI server at this moment (status 413)"
)

// Client asks the one model of the policy file.
type Client struct {
	Store *store.Store
	Log   *slog.Logger
	Time  time.Duration // the longest time for one call

	private func(context.Context) (bool, error)
	rules   policy.AI
	key     string
	http    *http.Client
}

// New needs a policy that was loaded with policy.Load. The key may be empty for a server that needs none. private
// reports if the text comes from a private repository.
func New(rules policy.AI, key string, private func(context.Context) (bool, error), db *store.Store, log *slog.Logger) *Client {
	return &Client{Store: db, Log: log, Time: callTime, private: private, rules: rules, key: strings.TrimSpace(key), http: &http.Client{
		// A redirect could send the key and the text to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Question is what Pit asks.
type Question struct {
	WorkItemID    int64
	ByApprover    bool // The question uses the budget of the approvers.
	Compare       bool // It compares clauses. Otherwise it drafts them.
	PromptVersion string
	Prompt        string                    // Pit's own words
	Input         string                    // text from people, which can hold anything
	Check         func(output string) error // says if the answer has the right form
}

// Answer holds the output, or the reason why there is none. The reason is safe to show in a comment.
type Answer struct {
	Output string
	Reason string
	Again  time.Duration // When it makes sense to ask again. Zero means never for this input.
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Ask returns the stored answer if there is one. Otherwise it calls the model. An error is about the database
// or GitHub, or means that Pit is stopping. Everything that goes wrong with the AI is an Answer with a reason.
func (c *Client) Ask(ctx context.Context, q Question) (Answer, error) {
	if !c.rules.PrivateRepositories {
		if private, err := c.private(ctx); err != nil {
			return Answer{}, err
		} else if private {
			return Answer{Reason: "the repository is private, and the policy file does not allow to send its text to the AI"}, nil
		}
	}
	model := c.rules.Models[0]
	body, err := request(model, q)
	if err != nil {
		return Answer{}, err
	}
	// Not the prices, because they do not change an answer.
	settings := fmt.Sprintf("%q %q %q %d", c.rules.Address, model.Name, model.Answers, model.MaxOutputTokens)
	r, err := c.Store.ReserveCall(ctx, store.Call{
		Settings: domain.Hash(settings), PromptVersion: q.PromptVersion, InputHash: domain.Hash(q.Input), Model: model.Name,
		WorkItemID: q.WorkItemID, ByApprover: q.ByApprover, Compare: q.Compare,
		// A token is at least one byte, so the request has at most as many tokens as bytes.
		Cost: cost(model, len(body), model.MaxOutputTokens),
	}, millionths(*c.rules.MonthlyBudget*1e6))
	if err != nil || r.ID == 0 {
		return Answer{r.Output, r.Reason, r.Again}, err
	}

	result, again := c.checked(ctx, model, body, q)
	// Save the result also if Pit is stopping, because the money is spent.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTime)
	defer cancel()
	if err := c.Store.EndCall(end, r.ID, result); err != nil {
		return Answer{}, err
	}
	if result.Reason != "" {
		c.Log.Warn("no AI answer", "call", r.ID, "reason", result.Reason)
	}
	if ctx.Err() != nil {
		return Answer{}, ctx.Err()
	}
	return Answer{result.Output, result.Reason, again}, nil
}

// Trial is the result of one call outside the budget. The costs are in millionths of a US dollar.
type Trial struct {
	Answer
	Refused bool  // The server did no work.
	Busy    bool  // The server can do it later.
	Cost    int64 // the highest possible one if the real one is not known
	Highest int64 // what Pit would reserve for this call
}

// Try asks once, without the database and the budget. It is only for tests of a model with prepared texts.
func (c *Client) Try(ctx context.Context, q Question) (Trial, error) {
	model := c.rules.Models[0]
	body, err := request(model, q)
	if err != nil {
		return Trial{}, err
	}
	r, again := c.checked(ctx, model, body, q)
	t := Trial{Answer: Answer{r.Output, r.Reason, again}, Refused: r.Refused, Busy: r.Reason == busy || r.Reason == tooLarge, Highest: cost(model, len(body), model.MaxOutputTokens)}
	if r.Cost != nil {
		t.Cost = *r.Cost
	} else if !r.Refused {
		t.Cost = t.Highest
	}
	return t, ctx.Err()
}

func request(model policy.Model, q Question) ([]byte, error) {
	return json.Marshal(map[string]any{
		"model":           model.Name,
		"messages":        []message{{"system", q.Prompt}, {"user", q.Input}},
		"max_tokens":      model.MaxOutputTokens,
		"response_format": map[string]string{"type": "json_object"},
	})
}

// checked sends one request and refuses an answer with the wrong form.
func (c *Client) checked(ctx context.Context, model policy.Model, body []byte, q Question) (store.CallResult, time.Duration) {
	r, again := c.call(ctx, model, body)
	if r.Reason == "" && q.Check(r.Output) != nil {
		r.Output, r.Reason, again = "", "the AI answer did not have the right form", busyWait
	}
	return r, again
}

// cost returns the price in millionths of a US dollar. A price of 3 dollars per million tokens is 3
// millionths of a dollar per token.
func cost(m policy.Model, input, output int) int64 {
	return millionths(math.Ceil(float64(input)**m.InputPrice + float64(output)**m.OutputPrice))
}

// millionths limits a number to one million dollars, so that a very high setting cannot overflow.
func millionths(n float64) int64 { return int64(min(n, 1e12)) }

// call sends one request.
func (c *Client) call(ctx context.Context, model policy.Model, body []byte) (r store.CallResult, again time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, c.Time)
	defer cancel()
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	url := strings.TrimSuffix(c.rules.Address, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return store.CallResult{Reason: "the AI address is wrong", Refused: true}, settingsWait
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if !sent.Load() {
			return store.CallResult{Reason: "Pit cannot reach the AI server", Refused: true}, outageWait
		}
		return store.CallResult{Reason: "the AI server did not answer"}, outageWait
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return store.CallResult{Reason: "the AI server did not answer"}, outageWait
	}
	switch code := res.StatusCode; code {
	case http.StatusOK:
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529: // Some providers use 529 for "too much to do".
		if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
			again = min(time.Duration(seconds)*time.Second, settingsWait)
		}
		return store.CallResult{Reason: busy, Refused: true}, max(again, busyWait)
	case http.StatusRequestEntityTooLarge:
		return store.CallResult{Reason: tooLarge, Refused: true}, largeWait
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
		http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		// The key, the account or the address is wrong. This has nothing to do with the text.
		return store.CallResult{Reason: fmt.Sprintf("the AI server refused the request (status %d)", code), Refused: true}, settingsWait
	default:
		return store.CallResult{Reason: fmt.Sprintf("the AI server sent an error (status %d)", code)}, outageWait
	}

	var answer struct {
		Model   string
		Choices []struct {
			Message      struct{ Content string }
			FinishReason string `json:"finish_reason"`
		}
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		}
	}
	if json.Unmarshal(data, &answer) != nil || len(answer.Choices) == 0 {
		return store.CallResult{Reason: "the AI server sent an answer that Pit cannot read"}, busyWait
	}
	// A router names the model that really answered in a header.
	r.AnsweredBy = clean(res.Header.Get("X-Routed-Via"))
	if r.AnsweredBy == "" {
		r.AnsweredBy = clean(answer.Model)
	}
	allowed := slices.Contains(model.Answers, r.AnsweredBy)
	if u := answer.Usage; allowed && u.PromptTokens > 0 && u.CompletionTokens > 0 {
		// Some servers show the tokens for thinking only in the total.
		price := cost(model, u.PromptTokens, max(u.CompletionTokens, u.TotalTokens-u.PromptTokens))
		r.Cost = &price
	}
	first := answer.Choices[0]
	output := clean(first.Message.Content)
	switch {
	case !allowed:
		r.Reason = "the answer came from an AI model that is not allowed"
	case first.FinishReason != "stop":
		r.Reason = "the AI answer was not complete"
	case output == "":
		r.Reason = "the AI answer was empty"
	default:
		r.Output = output
		return r, 0
	}
	return r, busyWait
}

// clean makes text safe for Postgres.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "")
}
