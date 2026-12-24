package domain

import "strings"

// ParseCommand reads "/pit <name> <arguments>" from the first line of a comment. It is only a command if /pit is
// the first word. The rest of the comment is for people.
func ParseCommand(body string) (name, args string, ok bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	words := strings.Fields(line)
	if len(words) == 0 || words[0] != "/pit" {
		return "", "", false
	}
	if len(words) == 1 {
		return "", "", true
	}
	return strings.ToLower(words[1]), strings.Join(words[2:], " "), true
}
