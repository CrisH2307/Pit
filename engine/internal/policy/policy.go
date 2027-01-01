// Package policy reads the file in which the owner of this computer sets the rules. Nothing on GitHub can
// change them.
package policy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Policy holds the rules. It does not change while Pit runs.
type Policy struct {
	Approvers []string `json:"approvers"`      // GitHub names
	AI        *AI      `json:"ai,omitzero"`    // Nil: Pit sends nothing to an AI.
	Queue     *Queue   `json:"queue,omitzero"` // Nil: Pit merges nothing.
}

// Queue says what must pass before Pit merges a pull request.
type Queue struct {
	Workflows      []string `json:"workflows"`       // file names in .github/workflows
	TimeoutMinutes *int     `json:"timeout_minutes"` // how long a test may take, 1 to 1440, or 60 if it is left out
	// A change of one of these files needs a reason of an approver. "go.mod" is a name in any folder, "db/schema.sql" is
	// one file, and "db/" is everything in a folder. The folder .github is always protected.
	ProtectedFiles []string `json:"protected_files"`
}

// AI says which provider Pit may use and how much it may spend. All money is in US dollars.
type AI struct {
	Address       string   `json:"address"` // OpenAI-compatible, for example https://example.com/v1
	Models        []Model  `json:"models"`
	MonthlyBudget *float64 `json:"monthly_budget"`
	// The owner allows that text from a private repository goes to this provider.
	PrivateRepositories bool `json:"private_repositories"`
}

// Model is a model that Pit may ask. The prices have no default. A forgotten price would look like a free model.
type Model struct {
	Name            string   `json:"name"`
	Answers         []string `json:"answers"`      // the names that the provider may send back
	InputPrice      *float64 `json:"input_price"`  // per million tokens
	OutputPrice     *float64 `json:"output_price"` // per million tokens
	MaxOutputTokens int      `json:"max_output_tokens"`
}

const defaultBudget = 5.0

// Load reads the file and refuses anything that is unclear.
func Load(path string) (*Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads the text of a policy file.
func Parse(data []byte) (*Policy, error) {
	var p Policy
	// Version 2 of the package also refuses a name that appears twice, wrong upper or lower case, and more text
	// after the end.
	if err := json.Unmarshal(data, &p, json.RejectUnknownMembers(true)); err != nil {
		return nil, place(data, err)
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &p, nil
}

// place adds the line of a mistake, because people edit this file by hand.
func place(data []byte, err error) error {
	var offset int64
	var form *jsontext.SyntacticError
	var meaning *json.SemanticError
	switch {
	case errors.As(err, &form):
		offset = form.ByteOffset
	case errors.As(err, &meaning):
		offset = meaning.ByteOffset
	default:
		return err
	}
	data = bytes.TrimRight(data, " \t\r\n") // If the end is missing, the last line with text is the place.
	line := 1 + bytes.Count(data[:min(offset, int64(len(data)))], []byte("\n"))
	if form == nil || errors.Is(err, jsontext.ErrDuplicateName) || line == 1 {
		return fmt.Errorf("look at line %d: %w", line, err)
	}
	return fmt.Errorf("look at line %d and at the end of the line before it: %w", line, err) // A comma can be missing there.
}

// IsApprover reports whether a person may use commands. GitHub names ignore upper and lower case.
func (p *Policy) IsApprover(login string) bool {
	return slices.ContainsFunc(p.Approvers, func(a string) bool { return strings.EqualFold(a, login) })
}

// placeholder is the name in policy/example.json. Somebody could register it.
const placeholder = "your-github-name"

var githubName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (p *Policy) check() error {
	if len(p.Approvers) == 0 {
		return errors.New("approvers: name at least one person")
	}
	for _, a := range p.Approvers {
		if !githubName.MatchString(a) {
			return fmt.Errorf("approvers: %q is not a GitHub name. Write the name without @, and not an email address", a)
		}
		if a == placeholder {
			return fmt.Errorf("approvers: replace %q with your own GitHub name", a)
		}
	}
	if p.AI != nil {
		if err := p.AI.check(); err != nil {
			return fmt.Errorf("ai: %w", err)
		}
	}
	if p.Queue != nil {
		if err := p.Queue.check(); err != nil {
			return fmt.Errorf("queue: %w", err)
		}
	}
	return nil
}

const defaultTimeout = 60 // minutes

var workflowName = regexp.MustCompile(`^[^/\\]+\.ya?ml$`)

func (q *Queue) check() error {
	if len(q.Workflows) == 0 {
		return errors.New("workflows: name at least one file, for example ci.yml")
	}
	for _, w := range q.Workflows {
		if !workflowName.MatchString(w) {
			return fmt.Errorf("workflows: %q is not the name of a file in .github/workflows, like ci.yml", w)
		}
	}
	if q.TimeoutMinutes == nil {
		minutes := defaultTimeout
		q.TimeoutMinutes = &minutes
	}
	if *q.TimeoutMinutes < 1 || *q.TimeoutMinutes > 24*60 {
		return errors.New("timeout_minutes must be from 1 to 1440")
	}
	for _, f := range q.ProtectedFiles {
		if f == "" || f[0] == '/' || strings.ContainsAny(f, "*?\\") {
			return fmt.Errorf("protected_files: %q must be a file name, a path like db/schema.sql or a folder like db/", f)
		}
	}
	return nil
}

func (a *AI) check() error {
	if err := checkAddress(a.Address); err != nil {
		return err
	}
	if a.MonthlyBudget == nil {
		budget := defaultBudget
		a.MonthlyBudget = &budget
	}
	if *a.MonthlyBudget < 0 {
		return errors.New("monthly_budget is below zero")
	}
	if len(a.Models) != 1 {
		return errors.New("models: this version needs exactly one model")
	}
	m := a.Models[0]
	switch {
	case strings.TrimSpace(m.Name) == "" || automatic.MatchString(m.Name):
		return errors.New("models: name one model. Automatic routing is not allowed")
	case len(m.Answers) == 0 || slices.Contains(m.Answers, ""):
		return errors.New("models: answers must list the names that the provider may send back")
	case m.InputPrice == nil || m.OutputPrice == nil:
		return errors.New("models: input_price and output_price are needed. Write 0 for a free model")
	case *m.InputPrice < 0 || *m.OutputPrice < 0:
		return errors.New("models: a price is below zero")
	case m.MaxOutputTokens <= 0:
		return errors.New("models: max_output_tokens must be more than zero")
	}
	return nil
}

var automatic = regexp.MustCompile(`(?i)(^|/)auto$`)

// checkAddress allows plain http only on this computer, because the AI key goes along with each request.
func checkAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("address must look like https://example.com/v1")
	}
	ip := net.ParseIP(u.Hostname())
	// The last name is this computer, as a program in Docker sees it.
	local := u.Hostname() == "localhost" || u.Hostname() == "host.docker.internal" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return errors.New("address must start with https. Only this computer may use http")
	}
	return nil
}

// ReadKey returns the key for the AI server. It is empty if no file is set, because some servers need none.
func ReadKey(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	key, err := os.ReadFile(path)
	if err == nil && len(bytes.TrimSpace(key)) == 0 {
		err = errors.New("the file is empty")
	}
	return string(key), err
}
