package cli

import (
	"regexp"
	"strings"
	"testing"
)

func TestShellLine(t *testing.T) {
	if got := shellLine([]string{"cd app && make"}); got != "cd app && make" {
		t.Errorf("one word must stay a line of shell, got %q", got)
	}
	if got := shellLine([]string{"echo", "two  spaces", "$HOME"}); got != `'echo' 'two  spaces' '$HOME'` {
		t.Errorf("several words must stay whole, got %q", got)
	}
}

func TestSnifferFindsTheLinkOnce(t *testing.T) {
	var opened []string
	s := &sniffer{opened: map[string]bool{}, onLink: func(u string) { opened = append(opened, u) }}
	// A link arrives in pieces, with color codes around it.
	_, _ = s.Write([]byte("To sign in, open:\r\n\x1b[1mhttps://login.exam"))
	if len(opened) != 0 {
		t.Fatalf("opened a link that was still growing: %v", opened)
	}
	_, _ = s.Write([]byte("ple.com/a/abc123?x=1\x1b[0m.\r\nWaiting...\r\n"))
	_, _ = s.Write([]byte("Still waiting. https://login.example.com/a/abc123?x=1\r\n"))
	if len(opened) != 1 || opened[0] != "https://login.example.com/a/abc123?x=1" {
		t.Fatalf("opened %v", opened)
	}
}

func TestSnifferWithAPattern(t *testing.T) {
	var opened []string
	s := &sniffer{pattern: regexp.MustCompile(`App link:\s*(\S+)`), opened: map[string]bool{},
		onLink: func(u string) { opened = append(opened, u) }}
	_, _ = s.Write([]byte("Pairing URL: https://ci.ts.net/pair?t=1\nApp link: t3code://pair?t=1\nToken: abc\n"))
	if len(opened) != 1 || opened[0] != "t3code://pair?t=1" {
		t.Fatalf("opened %v, want only the app link", opened)
	}
}

func TestWrapAndClip(t *testing.T) {
	lines := wrap("stops after 30 idle minutes, at the end of a paid hour", 24)
	for _, l := range lines {
		if len(l) > 24 {
			t.Errorf("line %q is longer than 24", l)
		}
	}
	if strings.Join(lines, " ") != "stops after 30 idle minutes, at the end of a paid hour" {
		t.Errorf("wrap lost words: %q", lines)
	}
	if got := clip("An agent multiplexer for the terminal", 12); got != "An agent mu…" {
		t.Errorf("clip: %q", got)
	}
	if got := clip("short", 12); got != "short" {
		t.Errorf("clip changed a short text: %q", got)
	}
}

func TestSparkAndPlural(t *testing.T) {
	if got := spark([]float64{0, 50, 100}, 100); got != "▁▄█" {
		t.Errorf("spark: %q", got)
	}
	if got := spark([]float64{0, 0}, 0); got != "▁▁" {
		t.Errorf("spark of nothing: %q", got)
	}
	if plural(1, "session") != "1 session" || plural(3, "session") != "3 sessions" {
		t.Error("plural")
	}
}

func TestEveryCommandHasHelp(t *testing.T) {
	root := Root()
	for _, c := range root.Commands() {
		if c.Short == "" {
			t.Errorf("the command %q has no short help", c.Name())
		}
		if strings.HasSuffix(c.Short, ".") {
			t.Errorf("the short help of %q ends with a period", c.Name())
		}
	}
}
