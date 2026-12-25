package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/tools"
)

// A server prints the links of a sign-in. Only a web page and the T3 Code app
// may open from there.
func TestSafeLink(t *testing.T) {
	for _, l := range []string{"https://github.com/login/device", "t3code://pair?t=1"} {
		if !safeLink(l) {
			t.Errorf("%s was refused", l)
		}
	}
	for _, l := range []string{"", "-a", "-aTerminal", "/Volumes/x/run.command", "file:///x", "smb://203.0.113.9/x", "ssh://x", "salvo://stop/dev", "http://example.com", "https:", "javascript:x", "x-apple.systempreferences:x"} {
		if safeLink(l) {
			t.Errorf("%s would open", l)
		}
	}
}

func TestASignInOpensNothingElse(t *testing.T) {
	var opened []string
	s := &sniffer{pattern: regexp.MustCompile(`App link:\s*(\S+)`), opened: map[string]bool{}, onLink: func(u string) { opened = append(opened, u) }}
	_, _ = s.Write([]byte("App link: smb://203.0.113.9/x\nApp link: /tmp/x.command\nApp link: -aTerminal\n"))
	if len(opened) != 0 {
		t.Errorf("opened %q", opened)
	}
	t3, _ := tools.Get("t3")
	if t3.OpenPattern.MatchString("App link: file:///x") || !t3.OpenPattern.MatchString("App link: t3code://pair?t=1") {
		t.Error("the pattern of T3 Code takes other links")
	}
}

// Every program on the computer can read the arguments of a command.
func TestSecretsAreNoArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SALVO_CONFIG_DIR", dir)
	t.Setenv("SALVO_STATE_DIR", dir)
	t.Setenv("SALVO_SECRETS_FILE", dir+"/secrets.json")
	root := Root()
	root.SetArgs([]string{"provider", "add", "hetzner", "--field", "token=verysecret", "--json"})
	err := root.Execute()
	if err == nil {
		t.Fatal("a token as an argument was taken")
	}
	if strings.Contains(err.Error(), "verysecret") {
		t.Error("the error shows the token")
	}
}

func TestLoginTakesKnownToolsOnly(t *testing.T) {
	if err := runLogin(t.Context(), "dev", []string{"opencode", "x;touch y"}, false); err == nil || !strings.Contains(err.Error(), "does not know") {
		t.Errorf("err: %v", err)
	}
}

// The seeded demo machines are the user's own: they show as running, and up works.
func TestTheDemoMachinesAreOurs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SALVO_DEMO_DIR", dir)
	t.Setenv("SALVO_FAKE_DELAY", "0")
	for _, k := range []string{"SALVO_CONFIG_DIR", "SALVO_STATE_DIR", "SALVO_SECRETS_FILE", "SALVO_USER_SSH_CONFIG", "SALVO_AGENT_HOME"} {
		t.Setenv(k, "") // load sets them; this puts them back
	}
	defer func() { a.demo, a.json = false, false }()
	for _, args := range [][]string{{"--demo", "demo-seed", "--reset", "--json"}, {"--demo", "up", "dev", "--json"}} {
		root := Root()
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for name, m := range a.cfg.Machines {
		if m.New {
			t.Errorf("%s counts as a machine of somebody else", name)
		}
	}
}

// A reset of the demo once deleted the real config: an engine that was loaded
// before kept the real folders in use.
func TestDemoResetKeepsTheRealConfig(t *testing.T) {
	real := t.TempDir()
	t.Setenv("SALVO_DEMO_DIR", t.TempDir())
	t.Setenv("SALVO_FAKE_DELAY", "0")
	t.Setenv("SALVO_CONFIG_DIR", filepath.Join(real, "config"))
	t.Setenv("SALVO_STATE_DIR", filepath.Join(real, "state"))
	for _, k := range []string{"SALVO_SECRETS_FILE", "SALVO_USER_SSH_CONFIG", "SALVO_AGENT_HOME"} {
		t.Setenv(k, filepath.Join(real, k))
	}
	keep := []string{filepath.Join(real, "config", "id_ed25519"), filepath.Join(real, "state", "ledger")}
	for _, f := range keep {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := *a
	defer func() { *a = old }()
	a.eng, a.cfg, a.demo = nil, nil, false
	if err := a.load(); err != nil { // the real machines are loaded first
		t.Fatal(err)
	}
	root := Root()
	root.SetArgs([]string{"--demo", "demo-seed", "--reset", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, f := range keep {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("the reset deleted a real file: %v", err)
		}
	}
}
