package image

import (
	"bytes"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestHash(t *testing.T) {
	a := Hash([]string{"ffmpeg", "postgresql-client"})
	b := Hash([]string{"postgresql-client", "ffmpeg"})
	if a != b {
		t.Errorf("the order of the packages changed the hash: %s and %s", a, b)
	}
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(a) {
		t.Errorf("hash %q is not 12 lower case hex digits", a)
	}
	if Hash(nil) != Hash([]string{}) || Hash(nil) != Hash([]string{"", "  "}) {
		t.Error("an empty list must hash like no list")
	}
	if Hash(nil) == a {
		t.Error("extra packages must change the hash")
	}
	if Hash([]string{"ffmpeg ffmpeg", "postgresql-client"}) != a {
		t.Error("doubles and names in one string must not change the hash")
	}
	// Two names must not hash like one joined name.
	if Hash([]string{"ab", "c"}) == Hash([]string{"a", "bc"}) {
		t.Error("the hash does not keep the names apart")
	}
}

func TestScript(t *testing.T) {
	s := Script()
	if !bytes.HasPrefix(s, []byte("#!/usr/bin/env bash\n")) {
		t.Error("the recipe must start with a bash line")
	}
	// A caller that changes the bytes must not change the recipe.
	s[0] = 'X'
	if Script()[0] != '#' {
		t.Error("Script returned the recipe itself, not a copy")
	}
	text := string(Script())
	for _, want := range []string{
		"set -euo pipefail",
		ExtraScriptPath,
		"salvo-agent install",
		"SALVO_EXTRA_PACKAGES",
		"cloud-init clean --logs",
		"truncate -s 0 /etc/machine-id",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the recipe does not contain %q", want)
		}
	}
	// The order that the engine relies on: tools first, then the extra
	// script, then the agent, then the clean-up.
	order := []string{`step "Installing Docker, Node.js`, `bash "$EXTRA_SCRIPT"`, "/usr/local/bin/salvo-agent install", `step "Cleaning up for the image"`}
	last := -1
	for _, part := range order {
		i := strings.Index(text, part)
		if i < 0 {
			t.Fatalf("the recipe does not contain %q", part)
		}
		if i < last {
			t.Errorf("%q comes too early in the recipe", part)
		}
		last = i
	}
	if regexp.MustCompile(`(?i)\b(rex|nvim|superfile)\b`).MatchString(text) {
		t.Error("the recipe must not install the user's tools")
	}
}

// A run on a machine in use must end before the part that empties the folders
// of Tailscale and Docker: there they are the user's volume.
func TestLiveRunNeverEmptiesTheVolume(t *testing.T) {
	text := string(Script())
	end := strings.Index(text, "  step \"The system packages are ready\"\n  exit 0\nfi\n")
	if end < 0 {
		t.Fatal("the live run has no end")
	}
	for _, danger := range []string{"rm -rf /var/lib/tailscale", "truncate -s 0 /etc/machine-id", "cloud-init clean", "/etc/netplan/*.yaml", "salvo-agent install\n"} {
		at := strings.Index(text, danger)
		if at < 0 {
			t.Errorf("the recipe does not contain %q any more. Look again at what a live run must not do", danger)
		} else if at < end {
			t.Errorf("a live run would reach %q", danger)
		}
	}
	// The user connects while the script starts. The port must not close then.
	swap := strings.Index(text, `kill "$(cat /run/salvo-early-sshd.pid)"`)
	if swap < strings.Index(text, `bash "$EXTRA_SCRIPT"`) || swap > end || strings.LastIndex(text[:swap], "systemctl enable ssh.service") < 0 {
		t.Error("the hand-over of SSH must come after the installs, with nothing slow in it")
	}
	live := LiveScript("echo extra")
	if !strings.Contains(live, "export SALVO_LIVE=1\n") || !strings.Contains(live, "echo extra") {
		t.Error("the live script lacks its switch or the extra script")
	}
}

// The installer's clean-up script deletes the switch that turns cloud-init
// off, and the image then boots several seconds slower.
func TestCloudInitStaysOff(t *testing.T) {
	text := string(Script())
	clean, off := strings.LastIndex(text, "cloud-init clean"), strings.LastIndex(text, "touch /etc/cloud/cloud-init.disabled")
	if clean < 0 || off < clean {
		t.Error("the switch must come after `cloud-init clean`")
	}
	if strings.Contains(text, "grub-initrd-fallback") {
		t.Error("the boot without a RAM disk needs the fallback service of the boot loader")
	}
}

func TestScriptSyntax(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	for name, text := range map[string]string{"recipe": string(Script()), "live": LiveScript("true"), "freeze": FreezeScript} {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(text)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("bash does not accept the %s script: %v\n%s", name, err, out)
		}
	}
}

// The image starts every machine. The keys that opened the build server must
// not be in it.
func TestTheImageKeepsNoKeys(t *testing.T) {
	script := string(Script())
	i := strings.Index(script, "ExecStop=")
	if i < 0 {
		t.Fatal("the unit that seals the image is gone")
	}
	line, _, _ := strings.Cut(script[i:], "\n")
	for _, f := range []string{"/root/.ssh/authorized_keys", "/home/*/.ssh/authorized_keys", "/etc/ssh/ssh_host_*_key "} {
		if !strings.Contains(line, f) {
			t.Errorf("%s stays in the image", f)
		}
	}
	// A snapshot of a server that runs has no shutdown, so the engine stops the unit.
	if !strings.Contains(FreezeScript, "systemctl stop salvo-seal.service") || !strings.Contains(FreezeScript, "must not get into the image") {
		t.Error("the capture of a running server does not take the keys off")
	}
	if strings.Index(FreezeScript, "salvo-seal") > strings.Index(FreezeScript, "sysrq") {
		t.Error("the keys must go before the disk is read-only")
	}
	if !strings.Contains(script, "curl -fsSL --proto '=https' --tlsv1.2") {
		t.Error("a download may follow a redirect to http")
	}
}
