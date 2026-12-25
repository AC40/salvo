package engine

// Tests for what must hold when a server, a network or another person in the
// cloud account is hostile.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
)

// A server that lies about its name must not get a command onto this computer.
func TestSuggestPowerTakesNoCommandFromAServer(t *testing.T) {
	nets := localNetworks()
	const sub = "00000000-0000-4000-8000-000000000001"
	for _, evil := range []string{"1;touch x", "$(touch x)", "`touch x`", "a b", "x'y", "--impersonate-service-account=evil", "-x", "a\nb", "a&b", "a|b", ""} {
		for _, p := range []Probe{
			{Cloud: "hetzner", Instance: evil},
			{Cloud: "gcp", Instance: evil, Zone: "europe-west4-a", Project: "proj-1"},
			{Cloud: "gcp", Instance: "vm", Zone: evil, Project: "proj-1"},
			{Cloud: "gcp", Instance: "vm", Zone: "europe-west4-a", Project: evil},
			{Cloud: "azure", Instance: evil, Group: "rg", Project: sub},
			{Cloud: "azure", Instance: "vm", Group: evil, Project: sub},
			{Cloud: "azure", Instance: "vm", Group: "rg", Project: evil},
			{MAC: evil, LAN: "192.168.178.31/24"},
			{MAC: "00:00:5e:00:53:01", LAN: evil},
		} {
			got := SuggestPower(&p, nets)
			if got.Up != "" || got.Down != "" {
				t.Errorf("%+v gave the commands %q and %q", p, got.Up, got.Down)
			}
			if evil != "" && strings.Contains(got.Missing, evil) {
				t.Errorf("the hint holds the text of the server: %q", got.Missing)
			}
		}
	}
	// A name with brackets is fine on Azure, and stays one word.
	got := SuggestPower(&Probe{Cloud: "azure", Instance: "vm", Group: "rg(1)", Project: sub}, nil)
	out, err := exec.Command("/bin/sh", "-c", "printf '%s\\n' "+strings.TrimPrefix(got.Up, "az vm start --ids ")).Output()
	if err != nil || strings.TrimSpace(string(out)) != "/subscriptions/"+sub+"/resourceGroups/rg(1)/providers/Microsoft.Compute/virtualMachines/vm" {
		t.Errorf("command %q gave %q, %v", got.Up, out, err)
	}
}

// `salvo add` never runs a start command that it made a moment ago: a server
// that closes its port at that moment would have it run.
func TestAddDoesNotRunTheProposedCommand(t *testing.T) {
	e, w, _ := newPowerEngine(t)
	if _, err := e.Set(context.Background(), "desk", "up", "start-it"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(context.Background(), "desk", UpOptions{noWake: true}); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("err: %v", err)
	}
	if len(w.shell) != 0 {
		t.Errorf("it ran %q", w.shell)
	}
}

func TestSetAddressTakesNoSSHDirective(t *testing.T) {
	e, _ := newTestEngine(t)
	addExistingConfig(t, e)
	for _, bad := range []string{"", "a\nProxyCommand touch x", "a b", "-oProxyCommand=x", "a;b", "$(x)"} {
		if _, err := e.Set(context.Background(), "desk", "address", bad); err == nil {
			t.Errorf("%q was taken as an address", bad)
		}
	}
	for _, good := range []string{"203.0.113.8", "2001:db8::1", "lab.example.com", "fe80::1%en0", "my_box"} {
		if _, err := e.Set(context.Background(), "desk", "address", good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
}

func runIn(t *testing.T, home, script string) error {
	t.Helper()
	c := exec.Command("sh", "-s")
	c.Env = append(os.Environ(), "HOME="+home)
	c.Stdin = strings.NewReader(script)
	return c.Run()
}

// The key goes in and out of authorized_keys, and every other line stays whole.
func TestAuthorizedKeysScripts(t *testing.T) {
	const body, line = "ssh-ed25519 AAAAsalvo", "ssh-ed25519 AAAAsalvo salvo"
	for name, old := range map[string]string{
		"no line end":  "ssh-ed25519 AAAAother",
		"with one":     "# mine\nssh-ed25519 AAAAother robin@laptop\n",
		"empty":        "",
		"in a comment": "# ssh-ed25519 AAAAsalvo was here\n",
	} {
		home := t.TempDir()
		file := filepath.Join(home, ".ssh", "authorized_keys")
		_ = os.MkdirAll(filepath.Dir(file), 0o700)
		if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := runIn(t, home, addKeyScript(body, line)); err != nil {
				t.Fatalf("%s: add: %v", name, err)
			}
		}
		want := old
		if want != "" && !strings.HasSuffix(want, "\n") {
			want += "\n"
		}
		if got, _ := os.ReadFile(file); string(got) != want+line+"\n" {
			t.Errorf("%s: after the add: %q", name, got)
		}
		if err := runIn(t, home, dropKeyLines(body)); err != nil {
			t.Fatalf("%s: drop: %v", name, err)
		}
		if got, _ := os.ReadFile(file); strings.Contains(string(got), line) || !strings.Contains(string(got), strings.TrimSpace(strings.ReplaceAll(old, "# "+body+" was here", ""))) {
			t.Errorf("%s: after the drop: %q", name, got)
		}
		if left, _ := filepath.Glob(file + ".*"); len(left) != 0 {
			t.Errorf("%s: left behind: %v", name, left)
		}
	}
	if err := runIn(t, t.TempDir(), dropKeyLines(body)); err != nil {
		t.Errorf("without a file: %v", err)
	}
}

// proofBox is a server that answers the first contact in its own way.
type proofBox struct {
	Box
	proof func(b Box) (string, string, error)
	armed *int
}

func (b proofBox) HostProof(context.Context) (string, string, error) { return b.proof(b.Box) }
func (b proofBox) Arm(ctx context.Context, a agentapi.Arm) error {
	*b.armed++
	return b.Box.Arm(ctx, a)
}

// Somebody on the network path who answers in place of a new server gets
// neither the API token nor a place in known_hosts.
func TestFirstContactNeedsAProof(t *testing.T) {
	ctx := context.Background()
	e, _ := newTestEngine(t)
	e.AgentBinary, e.AgentVersion = func(string) ([]byte, error) { return []byte("x"), nil }, "test"
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	armed := 0
	answer := func(b Box) (string, string, error) { return "wrong", "ssh-ed25519 AAAAevil", nil }
	e.Dial = func(d DialSpec) Box {
		return proofBox{Box: &fakeBox{e: e, spec: d}, proof: func(b Box) (string, string, error) { return answer(b) }, armed: &armed}
	}
	if err := pinHostKey("dev", "ssh-ed25519 AAAAevil"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err == nil || !strings.Contains(err.Error(), "could not prove") {
		t.Fatalf("up with a wrong proof: %v", err)
	}
	if armed != 0 {
		t.Error("the token went to a server that proved nothing")
	}
	if k := pinnedHostKey("dev"); k != "" {
		t.Errorf("the false key stays pinned: %s", k)
	}
	if inv, _ := fake.New(fake.StatePath()).Inventory(ctx); len(inv.Servers) != 0 {
		t.Errorf("servers left: %+v", inv.Servers)
	}

	// The real server proves itself, also when its first answer gets lost,
	// and the number is gone after that.
	oldPause := proofPause
	proofPause = time.Millisecond
	t.Cleanup(func() { proofPause = oldPause })
	lost := 0
	answer = func(b Box) (string, string, error) {
		if lost++; lost < 3 {
			return "", "", errors.New("connection reset")
		}
		return b.HostProof(ctx)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if armed != 1 || LoadState("dev").HostProof != "" {
		t.Errorf("armed %d times, proof %q", armed, LoadState("dev").HostProof)
	}
}

func (b proofBox) SetDeadline(ctx context.Context, a agentapi.Arm, d time.Duration) error {
	*b.armed++
	return b.Box.SetDeadline(ctx, a, d)
}

// A start that goes on, but has lost the number to check the server with, must
// not trust whoever answers.
func TestNoProofNoToken(t *testing.T) {
	ctx := context.Background()
	e, _ := newTestEngine(t)
	e.AgentBinary, e.AgentVersion = func(string) ([]byte, error) { return []byte("x"), nil }, "test"
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	armed := 0
	e.Dial = func(d DialSpec) Box {
		return proofBox{Box: &fakeBox{e: e, spec: d}, armed: &armed, proof: func(b Box) (string, string, error) { return b.HostProof(ctx) }}
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil || armed != 1 {
		t.Fatalf("up: %v, armed %d", err, armed)
	}
	srv, _ := fake.New(fake.StatePath()).GetServer(ctx, provider.ServerName("dev"), "")
	UpdateState("dev", func(st *LocalState) { st.Bootstrap, st.HostProof = srv.ID, "" })
	if _, err := e.Up(ctx, "dev", UpOptions{}); err == nil || !strings.Contains(err.Error(), "nothing secret") {
		t.Errorf("up without a number: %v", err)
	}
	if armed != 1 {
		t.Error("the token went to a server that proved nothing")
	}
}

// The build server gets the token too, for its deadline.
func TestBuildServerNeedsAProof(t *testing.T) {
	ctx := context.Background()
	e, _ := newTestEngine(t)
	e.AgentBinary, e.AgentVersion = func(string) ([]byte, error) { return []byte("x"), nil }, "test"
	got, wrong := 0, true
	e.Dial = func(d DialSpec) Box {
		if !d.Builder || !d.Pin {
			t.Errorf("the host key of the build server is not pinned: %+v", d)
		}
		return proofBox{Box: &fakeBox{e: e, spec: d}, armed: &got, proof: func(b Box) (string, string, error) {
			if wrong {
				return "wrong", "ssh-ed25519 AAAAevil", nil
			}
			return b.HostProof(ctx)
		}}
	}
	if _, err := e.Bake(ctx, "fake", "", ""); err == nil || !strings.Contains(err.Error(), "could not prove") {
		t.Fatalf("a build with a wrong proof: %v", err)
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(ctx)
	if got != 0 || len(inv.Servers) != 0 || len(inv.Images) != 0 {
		t.Errorf("the token went out %d times, left: %+v", got, inv)
	}
	wrong = false
	if _, err := e.Bake(ctx, "fake", "", ""); err != nil || got != 1 {
		t.Errorf("a build with a proof: %v, %d deadlines", err, got)
	}
}

func TestHostProofFitsOneKeyAndOneMachine(t *testing.T) {
	a := agentapi.HostProof("n1", "ssh-ed25519 AAAA")
	if a == agentapi.HostProof("n1", "ssh-ed25519 BBBB") || a == agentapi.HostProof("n2", "ssh-ed25519 AAAA") || len(a) != 64 {
		t.Error("the proof must depend on both")
	}
	newTestEngine(t)
	first := newHostProof("dev", false)
	if len(first) != 64 {
		t.Fatalf("proof %q", first)
	}
	// A key that was pinned before the check was never proven.
	if err := pinHostKey("dev", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if again := newHostProof("dev", false); len(again) != 64 || again == first || pinnedHostKey("dev") != "" {
		t.Errorf("second proof %q, pinned %q", again, pinnedHostKey("dev"))
	}
	UpdateState("dev", func(st *LocalState) { st.HostProof = "" })
	if err := pinHostKey("dev", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if again := newHostProof("dev", false); again != "" {
		t.Error("a machine with a proven key needs no proof")
	}
}

// A machine of the same name that somebody else made in the same cloud
// account is not ours to use, to stop or to delete.
func TestAMachineOfSomebodyElseIsSafe(t *testing.T) {
	ctx := context.Background()
	e, _ := newTestEngine(t)
	cloud := fake.New(fake.StatePath())
	vol, _, err := cloud.EnsureVolume(ctx, provider.VolumeSpec{Name: provider.VolumeName("dev"), Location: "demo1", SizeGB: 40, Machine: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("up took the volume of somebody else: %v", err)
	}
	if res, err := e.Down(ctx, "dev", DownOptions{Force: true}); err != nil || !res.WasOff {
		t.Errorf("down: %+v %v", res, err)
	}
	if err := e.Remove(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloud.GetVolume(ctx, vol.Name, "demo1"); err != nil {
		t.Fatalf("salvo rm deleted the volume of somebody else: %v", err)
	}
	// Without that volume the name is free. A first start changes nothing else
	// in the config, which another Salvo may have changed meanwhile.
	if err := e.NewMachine("mine", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	other, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	other.Machines["added"] = &config.Machine{Provider: "fake", Size: "s"}
	if err := other.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "mine", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	now, err := config.Load()
	if err != nil || now.Machines["added"] == nil || now.Machines["mine"].New {
		t.Errorf("the config after the first start: %+v %v", now.Machines, err)
	}
	// With `salvo adopt` the user says that the machine is theirs.
	if err := e.Adopt(ctx, "fake", "dev", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
		t.Errorf("up after adopt: %v", err)
	}
}

func TestReservedAndOddNames(t *testing.T) {
	e, _ := newTestEngine(t)
	for _, n := range []string{"builder-amd64", "image-x", "dev-home"} {
		if err := e.NewMachine(n, config.Machine{Provider: "fake"}); err == nil {
			t.Errorf("%s was taken, and Salvo uses that name itself", n)
		}
	}
	if err := e.Adopt(context.Background(), "fake", "../x\nHost *", ""); err == nil || !strings.Contains(err.Error(), "not a valid name") {
		t.Errorf("adopt of an odd name: %v", err)
	}
}

// A new API token must reach a server that runs, or it cannot delete itself.
func TestANewTokenArmsARunningServerAgain(t *testing.T) {
	ctx := context.Background()
	e, events := newTestEngine(t)
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	UpdateState("dev", func(st *LocalState) { st.ArmKey = "of an older token" })
	*events = nil
	res, err := e.Up(ctx, "dev", UpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !has(steps(*events, StepDone), "arm") {
		t.Error("the server keeps the old token")
	}
	if res.View.Status.Billing.Hourly != 0.025 {
		t.Errorf("the price got lost: %v", res.View.Status.Billing.Hourly)
	}
}

// noRight is a cloud whose servers may not delete themselves.
type noRight struct{ provider.Provider }

func (noRight) SelfDestructReady(context.Context, string) (bool, string, error) {
	return false, "Its identity has no role.", nil
}

func TestTheFirstStartSaysWhenAServerCannotDeleteItself(t *testing.T) {
	e, events := newTestEngine(t)
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	_, p, err := e.Account("fake")
	if err != nil {
		t.Fatal(err)
	}
	e.providers["fake"] = noRight{p}
	if _, err := e.Up(context.Background(), "dev", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range *events {
		if ev.Kind == Warn && strings.Contains(ev.Detail, "cannot delete itself") {
			return
		}
	}
	t.Error("nobody told the user")
}

// The user's SSH config can be a link into a folder of dotfiles.
func TestIncludeKeepsLinkAndMode(t *testing.T) {
	newTestEngine(t)
	home := os.Getenv("HOME")
	real := filepath.Join(home, "dotfiles", "ssh_config")
	link := filepath.Join(home, ".ssh", "config")
	_ = os.MkdirAll(filepath.Dir(real), 0o700)
	_ = os.MkdirAll(filepath.Dir(link), 0o700)
	_ = os.WriteFile(real, []byte("Host old\n"), 0o644)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := IncludeSSH(); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Lstat(link)
	got, _ := os.ReadFile(real)
	mode, _ := os.Stat(real)
	if info.Mode()&os.ModeSymlink == 0 || !strings.Contains(string(got), "Include") || mode.Mode().Perm() != 0o644 {
		t.Errorf("link %v, mode %v, content %q", info.Mode(), mode.Mode(), got)
	}
	if err := ExcludeSSH(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(real); string(got) != "Host old\n" {
		t.Errorf("after the removal: %q", got)
	}
}

func TestExistingServersNeedThePinnedKey(t *testing.T) {
	e, _ := newTestEngine(t)
	addExistingConfig(t, e)
	b := e.dialDefault(DialSpec{Kind: provider.Existing, Machine: "desk", Server: existingServer("desk", e.Cfg.Machines["desk"])})
	if args := strings.Join(b.Target().Args(false), " "); !strings.Contains(args, "StrictHostKeyChecking=yes") {
		t.Errorf("args: %s", args)
	}
}
