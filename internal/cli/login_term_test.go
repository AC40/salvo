package cli

import (
	"bytes"
	"testing"
)

func TestTermReplyAnswersTheCursorQuestion(t *testing.T) {
	var keys bytes.Buffer
	r := &termReply{to: &keys, rows: 50, cols: 1000}
	// One whole question, and one that is cut in two.
	_, _ = r.Write([]byte("? Authenticate Git? (Y/n) \x1b[999;999f\x1b[6n and \x1b["))
	_, _ = r.Write([]byte("6n"))
	if got, want := keys.String(), "\x1b[50;1000R\x1b[50;1000R"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	keys.Reset()
	_, _ = r.Write([]byte("plain text \x1b[0m with a color"))
	if keys.Len() != 0 {
		t.Fatalf("answered a question that nobody asked: %q", keys.String())
	}
}

func TestLineKeysSendsReturn(t *testing.T) {
	var keys bytes.Buffer
	n, err := lineKeys{&keys}.Write([]byte("y\n"))
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := keys.String(); got != "y\r" {
		t.Fatalf("got %q", got)
	}
}

func TestGitHubChoice(t *testing.T) {
	c := githubChoice{
		usable: []ghAccount{{Login: "octocat", Active: true, OK: true}, {Login: "Octo-Work", OK: true}},
		broken: []string{"old"},
	}
	ev := c.askEvent("dev")
	if !ev.Multiple || len(ev.Options) != 3 {
		t.Fatalf("options: %+v", ev.Options)
	}
	if !ev.Options[0].Selected || ev.Options[0].Detail == "" || !ev.Options[2].Disabled || ev.Options[2].Selected {
		t.Fatalf("options: %+v", ev.Options)
	}
	for answer, want := range map[string]int{"": 0, "no": 0, "yes": 2, "octo-work": 1, "octocat, Octo-Work": 2, "old": 0, "stranger": 0} {
		if got := len(c.pick(answer)); got != want {
			t.Errorf("pick(%q) = %d logins, want %d", answer, got, want)
		}
	}
	one := githubChoice{usable: []ghAccount{{Login: "octocat", Active: true, OK: true}}}
	if ev := one.askEvent("dev"); ev.Detail != "octocat" || ev.Options[0].Detail != "" {
		t.Fatalf("one login: %+v", ev)
	}
}
