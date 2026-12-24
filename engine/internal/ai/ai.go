// Package ai asks a language model, within the budget. The model has no tools. Its answer is only text, and the
// caller decides if the text has the right form.
package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/policy"
	"github.com/CrisH2307/Pit/engine/internal/store"
)

const (
	callTime     = 45 * time.Second
	saveTime     = 5 * time.Second
	maxAnswer    = 1 << 20
	busyWait     = time.Minute      // The server has too much to do, or its answer was bad.
	outageWait   = 10 * time.Minute // The next call can be the last one for this text, so give the server time.
	settingsWait = time.Hour        // The server refused the request, for example because of a wrong key.
)

// Client asks the one model of the policy file.
type Client struct {
	Store *store.Store
	Log   *slog.Logger
	Time  time.Duration // the longest time for one call

	rules policy.AI
	key   string
	http  *http.Client
}

// New needs a policy that was loaded with policy.Load. The key may be empty for a server that needs none.
func New(rules policy.AI, key string, db *store.Store, log *slog.Logger) *Client {
	return &Client{Store: db, Log: log, Time: callTime, rules: rules, key: key, http: &http.Client{
		// A redirect could send the key and the text to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Question is what Pit asks.
type Question struct {
	WorkItemID    int64
	ByApprover    bool // An approver wrote the input.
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

// Ask returns the stored answer if there is one. Otherwise it calls the model. An error is about the database, or
// means that Pit is stopping. Everything that goes wrong with the AI is an Answer with a reason.
func (c *Client) Ask(ctx context.Context, q Question) (Answer, error) {
	model := c.rules.Models[0]
	body, err := json.Marshal(map[string]any{
		"model":           model.Name,
		"messages":        []message{{"system", q.Prompt}, {"user", q.Input}},
		"max_tokens":      model.MaxOutputTokens,
		"response_format": map[string]string{"type": "json_object"},
	})
	if err != nil {
		return Answer{}, err
	}
	sum := sha256.Sum256([]byte(q.Input))
	r, err := c.Store.ReserveCall(ctx, store.Call{
		Model: model.Name, PromptVersion: q.PromptVersion, InputHash: hex.EncodeToString(sum[:]),
		WorkItemID: q.WorkItemID, ByApprover: q.ByApprover,
		// A token is at least one byte, so the length of the request is more than its number of tokens.
		Cost: cost(model, len(body), model.MaxOutputTokens),
	}, int64(*c.rules.MonthlyBudget*1e6))
	if err != nil || r.ID == 0 {
		return Answer{r.Output, r.Reason, r.Again}, err
	}

	result, again := c.call(ctx, model, body)
	if result.Reason == "" {
		if err := q.Check(result.Output); err != nil {
			c.Log.Info("the AI answer has the wrong form", "call", r.ID, "error", err)
			result.Output, result.Reason, again = "", "the AI answer did not have the right form", busyWait
		}
	}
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

// cost returns the price in millionths of a US dollar. A price per million tokens is the same number per token.
func cost(m policy.Model, input, output int) int64 {
	return int64(math.Ceil(float64(input)**m.InputPrice + float64(output)**m.OutputPrice))
}

// call sends one request.
func (c *Client) call(ctx context.Context, model policy.Model, body []byte) (r store.CallResult, again time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, c.Time)
	defer cancel()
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
		if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
			return store.CallResult{Reason: "Pit cannot reach the AI server", Refused: true}, outageWait
		}
		return store.CallResult{Reason: "the AI server did not answer"}, outageWait
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return store.CallResult{Reason: "the AI server did not answer"}, outageWait
	}
	switch code := res.StatusCode; {
	case code == http.StatusTooManyRequests:
		if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
			again = min(time.Duration(seconds)*time.Second, settingsWait)
		}
		return store.CallResult{Reason: "the AI server is busy", Refused: true}, max(again, busyWait)
	case code >= 500:
		return store.CallResult{Reason: fmt.Sprintf("the AI server has a problem (status %d)", code)}, outageWait
	case code != http.StatusOK:
		return store.CallResult{Reason: fmt.Sprintf("the AI server refused the request (status %d)", code), Refused: true}, settingsWait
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
		price := cost(model, u.PromptTokens, u.CompletionTokens)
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
