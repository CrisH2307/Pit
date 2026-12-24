package github

import (
	"testing"
	"time"

	"github.com/CrisH2307/Pit/engine/internal/github/githubtest"
)

func TestOldWritesDoNotCount(t *testing.T) {
	fake := githubtest.New(t)
	c, err := New(fake.URL, githubtest.AppID, githubtest.Key(), githubtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	for range writesPerHour {
		c.writes = append(c.writes, time.Now().Add(-61*time.Minute))
	}
	if err := c.CreateComment(t.Context(), fake.Open("issue", false), "text"); err != nil {
		t.Fatal(err)
	}
}
