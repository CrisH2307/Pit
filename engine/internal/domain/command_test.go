package domain

import "testing"

func TestParseCommand(t *testing.T) {
	for body, want := range map[string]struct {
		name, args string
		ok         bool
	}{
		"/pit approve k7mq":                {"approve", "k7mq", true},
		"  \n/pit  Retire  #12.2  too old": {"retire", "#12.2 too old", true},
		"/pit hold\r\nbecause of tests":    {"hold", "", true},
		"/pit":                             {"", "", true},
		"":                                 {},
		"/pitstop now":                     {},
		"please /pit approve k7mq":         {},
		"> /pit approve k7mq":              {},
		"`/pit approve k7mq`":              {},
	} {
		if name, args, ok := ParseCommand(body); name != want.name || args != want.args || ok != want.ok {
			t.Errorf("ParseCommand(%q) = %q, %q, %v", body, name, args, ok)
		}
	}
}
