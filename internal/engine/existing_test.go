package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

func addExistingConfig(t *testing.T, e *Engine) {
	t.Helper()
	e.Cfg.Machines["desk"] = &config.Machine{
		User: "first.last", Location: "europe-west3-b", Tools: []string{"claude"},
		Existing: &config.Existing{SSHHost: "desk", Address: "203.0.113.7", Cloud: "gcp", Type: "n4d-standard-8", Zone: "europe-west3-b", Arch: "amd64", Found: []string{"tailscale"}},
	}
	if err := e.Cfg.Save(); err != nil {
		t.Fatal(err)
	}
	e.Reach = func(context.Context, string, int) error { return nil }
}

func TestSuggestName(t *testing.T) {
	for in, want := range map[string]string{
		"desk":                  "desk",
		"me@203.0.113.7":        "server-203",
		"dev.example.com":       "dev",
		"My_Box":                "my-box",
		"robin@hub.tail.ts.net": "hub",
	} {
		if got := SuggestName(in); got != want || config.ValidName(got) != nil {
			t.Errorf("SuggestName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExistingMachineIsNeverChangedInACloud(t *testing.T) {
	e, _ := newTestEngine(t)
	addExistingConfig(t, e)
	ctx := context.Background()

	m, acc, p, err := e.Machine("desk")
	if err != nil {
		t.Fatal(err)
	}
	if acc.Kind != provider.Existing || !IsExisting(m) {
		t.Fatalf("kind %q", acc.Kind)
	}
	srv, err := p.GetServer(ctx, "", "")
	if err != nil || srv.PublicIP != "203.0.113.7" || srv.SSHUser != "first.last" {
		t.Fatalf("server: %+v %v", srv, err)
	}
	if p.DeleteServer(ctx, "", "") == nil {
		t.Error("the stand-in provider must refuse a delete")
	}
	if err := e.Keep(ctx, "desk", "2h"); err == nil {
		t.Error("keep must refuse")
	}
	if _, err := e.Set(ctx, "desk", "size", "l"); err == nil {
		t.Error("set size must refuse")
	}
	if _, err := e.Set(ctx, "desk", "tools", "+codex"); err != nil {
		t.Fatal(err)
	}
	if got := ToolIDs(e.Cfg.Machines["desk"]); strings.Join(got, ",") != "claude,codex" {
		t.Errorf("tools of an existing server get no built-ins: %v", got)
	}
	mm, _, _, _ := e.Machine("desk")
	if got := managedToolIDs(mm); strings.Join(got, ",") != "claude,codex" {
		t.Errorf("managed: %v", got)
	}
	mm.Tools = append(mm.Tools, "tailscale")
	if got := managedToolIDs(mm); strings.Contains(strings.Join(got, ","), "tailscale") {
		t.Errorf("a tool that was there before is not Salvo's to set up: %v", got)
	}
}

func TestExistingSSHConfigBlock(t *testing.T) {
	e, _ := newTestEngine(t)
	addExistingConfig(t, e)
	e.Cfg.Machines["desk"].Existing.Port = 2222
	if err := WriteSSHConfig(e.Cfg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(config.SSHConfigPath())
	text := string(data)
	for _, want := range []string{"Host salvo-desk\n", "HostName 203.0.113.7", "Port 2222", "User first.last", "StrictHostKeyChecking yes"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Host desk ") || strings.Contains(text, "proxy desk") {
		t.Errorf("the user's own entry for the host must stay theirs:\n%s", text)
	}
}

func TestSSHCandidates(t *testing.T) {
	e, _ := newTestEngine(t)
	addExistingConfig(t, e)
	home, _ := os.UserHomeDir()
	_ = os.MkdirAll(filepath.Join(home, ".ssh", "conf.d"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(`Include conf.d/*
Host desk
    HostName 203.0.113.7
    User first.last
Host *.internal !skip
    User x
Host github.com work.github.com
    HostName github.com
    User git
`), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "conf.d", "lab"), []byte("Host lab nas\n  HostName 192.0.2.4\n"), 0o600)
	got := e.SSHCandidates()
	var hosts []string
	for _, c := range got {
		hosts = append(hosts, c.Host)
		if c.Host == "desk" && (c.Machine != "desk" || c.Address != "203.0.113.7" || c.User != "first.last") {
			t.Errorf("desk: %+v", c)
		}
		if c.Host == "nas" && c.Address != "192.0.2.4" {
			t.Errorf("nas: %+v", c)
		}
	}
	if strings.Join(hosts, ",") != "desk,lab,nas" {
		t.Errorf("hosts: %v", hosts)
	}
}
