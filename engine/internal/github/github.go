// Package github reads and writes one repository through a GitHub App.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNotFound means that GitHub does not show the thing. It can be deleted, moved, or hidden from the App.
var ErrNotFound = errors.New("not found on GitHub")

// ErrForbidden means that the App has no permission for this.
var ErrForbidden = errors.New("the App has no permission")

var errSignIn = errors.New("GitHub did not accept the App's sign-in")

// Wait means that GitHub cannot answer now. It is not a fault of the request.
type Wait struct {
	For    time.Duration
	Reason string
	limit  bool // A rate limit is for all requests, not only for this one.
}

func (w *Wait) Error() string {
	return fmt.Sprintf("GitHub is not available (%s), try again in %v", w.Reason, w.For)
}

// RetryAfter tells the job runner to postpone the job instead of counting a failure.
func (w *Wait) RetryAfter() time.Duration { return w.For }

const (
	// requestTimeout is much shorter than a job lease, so a slow request ends before the job is given away.
	requestTimeout = 10 * time.Second
	outageWait     = 30 * time.Second
	limitWait      = time.Minute // GitHub asks for at least one minute if it names no time.
	maxAnswer      = 32 << 20
)

// Client is safe for use by many goroutines.
type Client struct {
	base  string
	appID string
	key   *rsa.PrivateKey
	repo  string // owner/name
	http  *http.Client

	mu      sync.Mutex // guards what is known about the App
	token   string
	expires time.Time
	slug    string
	notMe   string // a name that turned out not to be the one GitHub shows on the App's comments

	// WriteGap is the shortest time between two writes. Only tests change it.
	WriteGap time.Duration
	writing  sync.Mutex  // One write at a time.
	writes   []time.Time // the writes of the last hour

	blocked atomic.Pointer[time.Time] // No requests before this time.
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9._-]+$`)

// New checks the settings. It sends nothing yet.
func New(base, appID string, keyPEM []byte, repo string) (*Client, error) {
	if !repoName.MatchString(repo) {
		return nil, fmt.Errorf("repository %q should look like owner/name", repo)
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	return &Client{
		base: strings.TrimSuffix(base, "/"), appID: appID, key: key, repo: repo, WriteGap: writeGap,
		http: &http.Client{
			Timeout: requestTimeout,
			// A redirect means that the item or the repository has moved. Following it could reach another repository.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func parseKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the private key is not a PEM file")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the private key file does not hold an RSA key")
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the private key file does not hold an RSA key")
	}
	return rsaKey, nil
}

// Repo returns the owner/name that this client works on.
func (c *Client) Repo() string { return c.repo }

// CheckRepo returns nil if the App can read the repository.
func (c *Client) CheckRepo(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, c.path(""), nil, nil)
	return err
}

// DefaultBranch returns the name of the repository's default branch.
func (c *Client) DefaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := c.do(ctx, http.MethodGet, c.path(""), nil, &repo); err != nil {
		return "", err
	}
	if repo.DefaultBranch == "" {
		return "", errors.New("GitHub sent no default branch")
	}
	return repo.DefaultBranch, nil
}

// IsPrivate reports if the repository is private now. An owner can change it at any time.
func (c *Client) IsPrivate(ctx context.Context) (bool, error) {
	var repo struct {
		Private *bool `json:"private"`
	}
	if _, err := c.do(ctx, http.MethodGet, c.path(""), nil, &repo); err != nil {
		return false, err
	}
	if repo.Private == nil {
		return false, errors.New("GitHub did not say if the repository is private")
	}
	return *repo.Private, nil
}

func (c *Client) path(format string, args ...any) string {
	return "/repos/" + c.repo + fmt.Sprintf(format, args...)
}

// do sends one request as the App's installation.
func (c *Client) do(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	token, err := c.installationToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("sign in as the App: %w", err)
	}
	header, err := c.send(ctx, token, method, path, in, out)
	if err != nil {
		if errors.Is(err, errSignIn) { // The token was withdrawn. The next try gets a new one.
			c.mu.Lock()
			if c.token == token {
				c.token = ""
			}
			c.mu.Unlock()
		}
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return header, nil
}

func (c *Client) send(ctx context.Context, auth, method, path string, in, out any) (http.Header, error) {
	if until := c.blocked.Load(); until != nil {
		if left := time.Until(*until); left > 0 {
			return nil, &Wait{For: left, Reason: "rate limit"}
		}
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	if special, ok := out.(interface{ accept() string }); ok {
		req.Header.Set("Accept", special.accept())
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "pit")
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // The rest repeats the address.
		}
		return nil, &Wait{For: outageWait, Reason: err.Error()}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return nil, &Wait{For: outageWait, Reason: "the answer stopped in the middle"}
	}
	if err := check(res, data); err != nil {
		if wait, ok := err.(*Wait); ok && wait.limit {
			until := time.Now().Add(wait.For)
			c.blocked.Store(&until)
		}
		return nil, err
	}
	switch out := out.(type) {
	case nil:
	case *page:
		*out = page(clean(strings.ToValidUTF8(string(data), "?")))
	default:
		if res.StatusCode == http.StatusNoContent {
			break
		}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, fmt.Errorf("GitHub sent an answer that Pit cannot read: %w", err)
		}
	}
	return res.Header, nil
}

// check turns a status into an error.
func check(res *http.Response, body []byte) error {
	code := res.StatusCode
	if code >= 200 && code < 300 {
		return nil
	}
	var answer struct{ Message string }
	_ = json.Unmarshal(body, &answer) // Without a message the status is enough.

	limited := code == http.StatusTooManyRequests || code == http.StatusForbidden &&
		(res.Header.Get("Retry-After") != "" || res.Header.Get("X-RateLimit-Remaining") == "0" ||
			strings.Contains(strings.ToLower(answer.Message), "rate limit"))
	switch {
	case limited:
		return &Wait{limit(res.Header), "rate limit", true}
	case code >= 500:
		return &Wait{For: outageWait, Reason: res.Status}
	case code == http.StatusNotFound, code == http.StatusGone, code >= 300 && code < 400:
		return ErrNotFound
	}
	err := fmt.Errorf("GitHub answered %s: %s", res.Status, answer.Message)
	switch code {
	case http.StatusUnauthorized:
		return errors.Join(errSignIn, err)
	case http.StatusForbidden:
		return errors.Join(ErrForbidden, err)
	case http.StatusConflict:
		return errors.Join(errConflictAnswer, err)
	}
	return err
}

// limit reads how long to wait. It uses GitHub's own clock, because this computer's clock can be wrong.
func limit(h http.Header) time.Duration {
	if seconds, err := strconv.Atoi(h.Get("Retry-After")); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
		now, err2 := http.ParseTime(h.Get("Date"))
		if err == nil && err2 == nil {
			return max(time.Unix(reset, 0).Sub(now), time.Second)
		}
	}
	return limitWait
}

// installationToken returns a token for this one repository. GitHub gives it a life of one hour.
func (c *Client) installationToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.expires) > 0 {
		return c.token, nil
	}
	jwt, err := c.jwt(time.Now())
	if err != nil {
		return "", err
	}
	var installation struct{ ID int64 }
	if _, err := c.send(ctx, jwt, http.MethodGet, c.path("/installation"), nil, &installation); err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", fmt.Errorf("the App is not installed on %s, or the repository was renamed", c.repo)
		}
		return "", err
	}
	_, name, _ := strings.Cut(c.repo, "/")
	var answer struct{ Token string }
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installation.ID)
	in := map[string]any{"repositories": []string{name}}
	if _, err := c.send(ctx, jwt, http.MethodPost, path, in, &answer); err != nil {
		return "", err
	}
	// Count from the local clock, not from the time in the answer, because the clocks can differ.
	c.token, c.expires = answer.Token, time.Now().Add(50*time.Minute)
	return c.token, nil
}

// jwt proves that Pit is the App. It starts one minute in the past, as GitHub advises, for clocks that differ.
func (c *Client) jwt(now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{
		"iss": c.appID, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	unsigned := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(signature), nil
}
