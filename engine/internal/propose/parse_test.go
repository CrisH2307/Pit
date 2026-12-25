package propose

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/CrisH2307/Pit/engine/internal/store"
)

var texts = input{[]source{{"README", "# Shop\n\n- Invoices stay for\n  7 years."}, {"#5", "Only the owner sees an invoice."}}}

func one(rule, source, quote string) string {
	b, _ := json.Marshal(map[string]string{"rule": rule, "source": source, "quote": quote})
	return string(b)
}

func list(rules ...string) string { return `{"rules": [` + strings.Join(rules, ",") + `]}` }

func TestParse(t *testing.T) {
	const readme, issue = "Invoices stay for 7 years.", "Only the owner sees an invoice."
	good := one("Invoices are kept\n for 7 years.", "README", "Invoices stay for\n7 years.")
	rules, err := parse(list(good, one("Private invoices.", "#5", issue)), texts)
	want := []store.Rule{{Text: "Invoices are kept for 7 years.", Source: "README", Quote: readme}, {Text: "Private invoices.", Source: "#5", Quote: issue}}
	if err != nil || !slices.Equal(rules, want) {
		t.Fatalf("got %+v, %v", rules, err)
	}
	for name, bad := range map[string]string{
		"invented quote":     one("r", "README", "Invoices stay for 8 years."),
		"other case":         one("r", "README", "INVOICES STAY FOR 7 YEARS."),
		"quote of another":   one("r", "README", issue),
		"unknown source":     one("r", "#6", issue),
		"no quote":           one("r", "README", ""),
		"short quote":        one("r", "README", "Invoices"),
		"empty rule":         one(" ", "README", readme),
		"long rule":          one(strings.Repeat("ä", 301), "README", readme),
		"the same rule":      good,
		"over two sentences": one("r", "README", "Invoices 7 years."),
	} {
		if rules, err := parse(list(good, bad), texts); err != nil || len(rules) != 1 {
			t.Errorf("%s: got %+v, %v", name, rules, err)
		}
		if rules, err := parse(list(bad), texts); bad != good && err == nil {
			t.Errorf("%s: an answer with only this gives %+v", name, rules)
		}
	}
	for name, text := range map[string]string{
		"no JSON": "Here are the rules", "no list": `{}`, "null": `{"rules": null}`, "unknown name": `{"rules": [], "sure": 1}`,
		"wrong type": `{"rules": ["a"]}`, "two objects": list() + list(),
	} {
		if _, err := parse(text, texts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if rules, err := parse(list(), texts); err != nil || len(rules) != 0 {
		t.Errorf("an empty list gives %+v, %v", rules, err)
	}
	var many []string
	for i := range 25 {
		many = append(many, one(fmt.Sprint("rule ", i), "README", readme))
	}
	if rules, err := parse(list(many...), texts); err != nil || len(rules) != 20 {
		t.Errorf("got %d rules, %v", len(rules), err)
	}
}

func TestShort(t *testing.T) {
	for _, tc := range []struct {
		text  string
		limit int
		want  string
	}{{"äöü", 2, "äö"}, {"äöü", 3, "äöü"}, {"äöü", 4, "äöü"}, {"a", 0, ""}} {
		if got := short(tc.text, tc.limit); got != tc.want {
			t.Errorf("short(%q, %d) = %q", tc.text, tc.limit, got)
		}
	}
}
