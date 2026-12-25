package tools

import (
	"os/exec"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	valid, unknown := Normalize([]string{" Codex", "herdr", "nope", "claude", ""})
	got := strings.Join(valid, ",")
	// Catalog order, with the built-in tools added.
	if got != "tailscale,github,claude,codex,herdr,docker,node,python" {
		t.Errorf("valid: %s", got)
	}
	if len(unknown) != 1 || unknown[0] != "nope" {
		t.Errorf("unknown: %v", unknown)
	}
	if Hash([]string{"claude", "codex"}) != Hash([]string{"codex", "claude", "docker"}) {
		t.Error("the hash must not depend on order or on built-in tools")
	}
	if Hash([]string{"claude"}) == Hash([]string{"claude", "herdr"}) {
		t.Error("the hash must change with the list")
	}
}

func TestParseCheck(t *testing.T) {
	out := "# tailscale\ninstalled=1\nversion=1.94.2\nlogged_in=1\ndetail=ci.tail1.ts.net\n" +
		"# claude\ninstalled=1\nversion=2.1.0\nlogged_in=0\n" +
		"# docker\ninstalled=1\nversion=29.1.3\n" +
		"# codex\n"
	state := ParseCheck(out)
	if len(state) != 4 {
		t.Fatalf("%d tools", len(state))
	}
	by := map[string]int{}
	for i, s := range state {
		by[s.ID] = i
	}
	ts := state[by["tailscale"]]
	if !ts.Installed || ts.LoggedIn == nil || !*ts.LoggedIn || ts.Detail != "ci.tail1.ts.net" {
		t.Errorf("tailscale: %+v", ts)
	}
	if d := state[by["docker"]]; d.LoggedIn != nil {
		t.Errorf("a tool without a login must have no login state: %+v", d)
	}
	// A tool that is not installed has a login state of false, not nil.
	if c := state[by["codex"]]; c.Installed || c.LoggedIn == nil || *c.LoggedIn {
		t.Errorf("codex: %+v", c)
	}
	if need := NeedLogin(state); len(need) != 1 || need[0] != "claude" {
		t.Errorf("need login: %v (a tool that is not installed cannot be logged in)", need)
	}
}

func TestScriptsAreWholeAndSafe(t *testing.T) {
	ids := Defaults()
	for name, script := range map[string]string{"install": InstallScript(ids), "check": CheckScript(ids), "setup": SetupScript(ids), "system": SystemScript()} {
		if strings.Count(script, "(") < strings.Count(script, ")")-strings.Count(script, "esac")*4 {
			t.Errorf("%s script: more closing than opening brackets", name)
		}
		if strings.Contains(script, "\r") {
			t.Errorf("%s script holds a carriage return", name)
		}
	}
	for _, tool := range All() {
		if tool.Login != "" && tool.LoginTitle == "" {
			t.Errorf("%s has a login but no title for it", tool.ID)
		}
		if tool.Summary == "" || tool.Title == "" || tool.Group == "" {
			t.Errorf("%s lacks a title, a summary or a group", tool.ID)
		}
		for _, need := range tool.Needs {
			if _, ok := Get(need); !ok {
				t.Errorf("%s needs the unknown tool %s", tool.ID, need)
			}
		}
	}
}

func TestCleanAddsNoBuiltIns(t *testing.T) {
	got, unknown := Clean([]string{"codex", "claude", "nope"})
	if strings.Join(got, ",") != "claude,codex" || len(unknown) != 1 {
		t.Errorf("Clean: %v %v", got, unknown)
	}
	if HashOf([]string{"claude"}) == HashOf([]string{"claude", "docker"}) {
		t.Error("HashOf must see a built-in tool that was added")
	}
	if Hash([]string{"claude"}) != HashOf(func() []string { n, _ := Normalize([]string{"claude"}); return n }()) {
		t.Error("Hash and HashOf of the normalized list must agree, or Salvo machines reinstall their tools")
	}
}

func TestHostScriptIsValidShell(t *testing.T) {
	var ids []string
	for _, t := range All() {
		ids = append(ids, t.ID)
	}
	for name, script := range map[string]string{"host": HostScript(ids), "install": InstallScript(ids), "check": CheckScript(ids)} {
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script: %v: %s", name, err, out)
		}
	}
	if !strings.Contains(HostScript([]string{"docker"}), "usermod -aG docker") {
		t.Error("docker on an existing server must add the user to the docker group")
	}
}

// Installers run on the machine. A redirect must not lead them to plain http.
func TestDownloadsUseHTTPSOnly(t *testing.T) {
	var ids []string
	for _, tool := range All() {
		ids = append(ids, tool.ID)
	}
	all := InstallScript(ids) + SystemScript() + HostScript(ids)
	if strings.Count(all, "curl ") < 8 {
		t.Fatal("this test looks at the wrong text")
	}
	for i, part := range strings.Split(all, "curl ") {
		if i > 0 && !strings.HasPrefix(part, "--proto '=https' --tlsv1.2 -fsSL ") {
			t.Errorf("a download without the https rule: curl %.80s", part)
		}
	}
}
