package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The check script runs for real here, with stand-ins for the tools.
func TestChecksRunAtTheSameTime(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Each tool waits for the two others to run. One after the other, that
	// never happens.
	meet := `touch "$HOME/$(basename "$0")"; i=0
until [ -e "$HOME/claude" ] && [ -e "$HOME/codex" ] && [ -e "$HOME/bun" ]; do i=$((i+1)); [ $i -lt 100 ] || { echo alone; exit 0; }; sleep 0.05; done
`
	for name, body := range map[string]string{
		"claude": `[ "$1" = --version ] && echo "2.4.11 (Claude Code)"; [ "$2" != status ] || exit 0`,
		"codex":  `[ "$1" = --version ] && echo "codex-cli 0.98.0"; [ "$2" != status ] || exit 1`,
		"bun":    `echo 1.3.4; cat >/dev/null`, // It must not eat the script.
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+meet+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bash, "-s")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	cmd.Stdin = strings.NewReader(CheckScript([]string{"claude", "codex", "bun", "rust", "opencode"}))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range ParseCheck(string(out)) {
		line := s.ID
		if s.Installed {
			line += " " + s.Version
		}
		if s.LoggedIn != nil && *s.LoggedIn {
			line += " in"
		}
		got = append(got, line)
	}
	if strings.Join(got, ", ") != "claude 2.4.11 in, codex 0.98.0, opencode, bun 1.3.4, rust" {
		t.Errorf("state: %v\n%s", got, out)
	}
}
