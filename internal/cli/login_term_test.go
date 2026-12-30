package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/remote"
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

func TestSkipFilter(t *testing.T) {
	var keys bytes.Buffer
	skips := 0
	f := &skipFilter{to: lineKeys{&keys}, tool: "codex", onSkip: func() { skips++ }}
	// A late skip of the login before this one does nothing, and does not
	// reach the login as text.
	_, _ = f.Write([]byte("salvo:skip claude\nabc\nsalvo:sk"))
	if skips != 0 || keys.String() != "abc\r" {
		t.Fatalf("skips=%d keys=%q", skips, keys.String())
	}
	_, _ = f.Write([]byte("ip codex\n"))
	if skips != 1 || keys.String() != "abc\r" {
		t.Fatalf("skips=%d keys=%q", skips, keys.String())
	}
}

func TestLoginsToDo(t *testing.T) {
	yes, no := true, false
	state := func(tailscale *bool) []agentapi.Tool {
		return []agentapi.Tool{
			{ID: "tailscale", Installed: true, LoggedIn: tailscale},
			{ID: "github", Installed: true, LoggedIn: &yes},
			{ID: "codex", Installed: true, LoggedIn: &no},
			{ID: "t3", Installed: true, LoggedIn: &no},
		}
	}
	for _, c := range []struct {
		name      string
		tailscale *bool
		only      []string
		openOnly  bool
		want      []string
	}{
		{"all open ones", &no, nil, true, []string{"tailscale", "codex", "t3"}},
		{"one tool, not the open ones above it", &yes, []string{"t3"}, false, []string{"t3"}},
		{"one tool and the open login it needs", &no, []string{"t3"}, false, []string{"tailscale", "t3"}},
		{"one tool that needs nothing", &no, []string{"codex"}, false, []string{"codex"}},
		{"a login that is done, asked for by name", &yes, []string{"github"}, false, []string{"github"}},
	} {
		var got []string
		for _, tool := range loginsToDo(state(c.tailscale), c.only, c.openOnly) {
			got = append(got, tool.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A skip ends a login that waits, although ssh itself would go on.
func TestSkipEndsTheLogin(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho waiting\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	_, _ = w.WriteString("salvo:skip claude\nsalvo:skip codex\n")

	start := time.Now()
	var out bytes.Buffer
	err = ptySession(t.Context(), remote.Target{User: "dev", Host: "example.invalid"}, "codex", "true", &out, false)
	if !errors.Is(err, errSkipped) {
		t.Fatalf("got %v, want errSkipped", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the skip took %s", took)
	}
}
