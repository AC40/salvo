package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The setup gives NoMac to the agents only after a login, and leaves an entry
// of the user's own alone. The scripts run for real, with stand-ins.
func TestNoMacSetupAndCheck(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"nomac": `case "$1" in --version) echo 0.39.2 ;;
whoami) [ -s "$HOME/.nomac/credentials.json" ] || { echo "Not logged in." >&2; exit 1; }
  printf 'org:         Robin (work) (org_1)\nMac credit:  $20.00 (13h 20m of Mac time)\n' ;; esac`,
		"claude": `echo "claude $*" >>"$HOME/calls"; exit 1`,
		"codex":  `echo "codex $*" >>"$HOME/calls"; [ "$2" != get ] || [ -e "$HOME/codex-has-it" ]`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(script string) string {
		t.Helper()
		cmd := exec.Command(bash, "-s")
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), FailPrefix) {
			t.Errorf("a script failed: %s", out)
		}
		return string(out)
	}
	calls := func() string {
		b, _ := os.ReadFile(filepath.Join(home, "calls"))
		_ = os.Remove(filepath.Join(home, "calls"))
		return string(b)
	}
	ids := []string{"nomac"}

	run(SetupScript(ids))
	if c := calls(); c != "" {
		t.Errorf("the setup touched the agents before the login: %s", c)
	}
	if s := ParseCheck(run(CheckScript(ids)))[0]; !s.Installed || s.Version != "0.39.2" || *s.LoggedIn {
		t.Errorf("before the login: %+v", s)
	}

	if err := os.MkdirAll(filepath.Join(home, ".nomac"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".nomac", "credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(SetupScript(ids))
	if c := calls(); c != "claude mcp add -s user nomac -- nomac mcp\ncodex mcp get nomac\ncodex mcp add nomac -- nomac mcp\n" {
		t.Errorf("after the login: %s", c)
	}
	if s := ParseCheck(run(CheckScript(ids)))[0]; !*s.LoggedIn || s.Detail != "Robin (work)" {
		t.Errorf("after the login: %+v", s)
	}

	if err := os.WriteFile(filepath.Join(home, "codex-has-it"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run(SetupScript(ids))
	if c := calls(); strings.Contains(c, "codex mcp add") {
		t.Errorf("the setup replaced an entry that was there: %s", c)
	}
}

func TestNoMacLoginOpensOnlyNoMac(t *testing.T) {
	tool, _ := Get("nomac")
	for link, want := range map[string]bool{
		"    https://nomac.app/device?code=ABCD-1234": true,
		"https://nomac.app.example.com/device":        false,
		"https://example.com/nomac.app/x":             false,
		"http://nomac.app/device":                     false,
	} {
		if tool.OpenPattern.MatchString(link) != want {
			t.Errorf("%s: want %v", link, want)
		}
	}
}
