package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (*Policy, error) {
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestTheExampleIsCorrect(t *testing.T) {
	if _, err := Load("../../../policy/example.json"); err == nil || !strings.Contains(err.Error(), "your own GitHub name") {
		t.Fatalf("the unchanged example gives %v", err)
	}
	text, err := os.ReadFile("../../../policy/example.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := load(t, strings.Replace(string(text), "your-github-name", "somebody", 1))
	if err != nil || p.AI == nil || *p.AI.MonthlyBudget != 5 {
		t.Fatalf("Load() = %+v, %v", p, err)
	}
}

func TestApproversIgnoreUpperAndLowerCase(t *testing.T) {
	p, err := load(t, `{"approvers": ["Some-One"]}`)
	if err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]bool{"some-one": true, "SOME-ONE": true, "someone": false, "some-one2": false, "": false} {
		if p.IsApprover(login) != want {
			t.Errorf("IsApprover(%q) = %v", login, !want)
		}
	}
	if p.AI != nil {
		t.Error("there is an AI without an ai section")
	}
}

const model = `{"name": "m", "answers": ["m"], "input_price": 0, "output_price": 0, "max_output_tokens": 9}`

func withAI(ai string) string { return `{"approvers": ["a"], "ai": ` + ai + `}` }

func TestLocalAddressAndDefaultBudget(t *testing.T) {
	for _, address := range []string{"http://localhost:3000/v1", "http://127.0.0.1:3000/v1", "http://[::1]:3000", "http://host.docker.internal:3000/v1", "https://example.com"} {
		p, err := load(t, withAI(`{"address": "`+address+`", "models": [`+model+`]}`))
		if err != nil || *p.AI.MonthlyBudget != 5 {
			t.Errorf("%s: %+v, %v", address, p, err)
		}
	}
}

func TestRefusesWhatIsUnclear(t *testing.T) {
	ai := func(address, model string) string {
		return withAI(`{"address": "` + address + `", "models": [` + model + `]}`)
	}
	const ok = "https://example.com/v1"
	for name, tc := range map[string]struct{ text, want string }{
		"empty":              {``, "EOF"},
		"no approver":        {`{}`, "approvers"},
		"at sign":            {`{"approvers": ["@a"]}`, "without @"},
		"empty name":         {`{"approvers": [""]}`, "approvers"},
		"typing mistake":     {`{"approvers": ["a"], "aprovers": ["b"]}`, "aprovers"},
		"two texts":          {`{"approvers": ["a"]} {"approvers": ["b"]}`, "after top-level value"},
		"approvers twice":    {`{"approvers": ["a"], "approvers": ["b"]}`, "duplicate"},
		"ai twice":           {`{"approvers": ["a"], "ai": null, "ai": null}`, "duplicate"},
		"wrong case":         {`{"Approvers": ["a"]}`, "Approvers"},
		"no host":            {ai("https://:443", model), "address"},
		"automatic, case":    {ai(ok, strings.Replace(model, `"m"`, `"AUTO"`, 1)), "Automatic"},
		"empty model name":   {ai(ok, strings.Replace(model, `"m"`, `" "`, 1)), "name one model"},
		"plain http":         {ai("http://example.com/v1", model), "https"},
		"looks local":        {ai("http://localhost.example.com/v1", model), "https"},
		"looks like Docker":  {ai("http://host.docker.internal.example.com/v1", model), "https"},
		"no address":         {ai("", model), "address"},
		"key in address":     {ai("https://user:word@example.com/v1", model), "address"},
		"no model":           {ai(ok, ""), "exactly one"},
		"two models":         {ai(ok, model+","+model), "exactly one"},
		"automatic":          {ai(ok, strings.Replace(model, `"m"`, `"auto"`, 1)), "Automatic"},
		"automatic, prefix":  {ai(ok, strings.Replace(model, `"m"`, `"x/auto"`, 1)), "Automatic"},
		"no accepted answer": {ai(ok, strings.Replace(model, `["m"]`, `[]`, 1)), "answers"},
		"no price":           {ai(ok, strings.Replace(model, `"input_price": 0, `, ``, 1)), "input_price"},
		"price below zero":   {ai(ok, strings.Replace(model, `"output_price": 0`, `"output_price": -1`, 1)), "below zero"},
		"no output limit":    {ai(ok, strings.Replace(model, `9`, `0`, 1)), "max_output_tokens"},
		"budget below zero":  {withAI(`{"address": "` + ok + `", "models": [` + model + `], "monthly_budget": -1}`), "below zero"},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := load(t, tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() = %+v, %v, want an error with %q", p, err, tc.want)
			}
		})
	}
}
