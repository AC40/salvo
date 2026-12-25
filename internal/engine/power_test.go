package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/config"
)

// powerWorld is a server of the user's own whose SSH port answers or not.
type powerWorld struct {
	mu    sync.Mutex
	on    bool
	shell []string
	runs  []string
}

func (w *powerWorld) isOn() bool  { w.mu.Lock(); defer w.mu.Unlock(); return w.on }
func (w *powerWorld) set(on bool) { w.mu.Lock(); w.on = on; w.mu.Unlock() }

type powerBox struct {
	Box
	w *powerWorld
}

func (b powerBox) Run(ctx context.Context, s Script) error {
	b.w.mu.Lock()
	b.w.runs = append(b.w.runs, s.Body)
	b.w.mu.Unlock()
	if s.Body == poweroffScript {
		b.w.set(false)
		return nil
	}
	return b.Box.Run(ctx, s)
}

func newPowerEngine(t *testing.T) (*Engine, *powerWorld, *[]Event) {
	t.Helper()
	e, events := newTestEngine(t)
	addExistingConfig(t, e)
	w := &powerWorld{}
	e.Reach = func(ctx context.Context, host string, port int) error {
		if host != "203.0.113.7" || port != 22 {
			t.Errorf("reach %s:%d", host, port)
		}
		if w.isOn() {
			return nil
		}
		return errors.New("connection refused")
	}
	e.Shell = func(ctx context.Context, command string, env map[string]string, onLine func(string)) error {
		w.mu.Lock()
		w.shell = append(w.shell, command)
		w.mu.Unlock()
		if env["SALVO_MACHINE"] != "desk" {
			t.Errorf("env: %v", env)
		}
		switch {
		case strings.HasPrefix(command, "start"):
			go func() { time.Sleep(20 * time.Millisecond); w.set(true) }()
		case strings.HasPrefix(command, "stop"):
			w.set(false)
		case strings.HasPrefix(command, "fail"):
			return errors.New("exit status 1: no such instance")
		}
		return nil
	}
	e.Dial = func(d DialSpec) Box { return powerBox{Box: &fakeBox{e: e, spec: d}, w: w} }
	oldPoll := powerPoll
	powerPoll = 5 * time.Millisecond
	t.Cleanup(func() { powerPoll = oldPoll })
	return e, w, events
}

func TestExistingOffWhenThePortIsSilent(t *testing.T) {
	e, _, _ := newPowerEngine(t)
	ctx := context.Background()

	v, err := e.View(ctx, "desk", true)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != StateOff || v.Summary != "Off." || !strings.Contains(v.Hint, "salvo set desk up=") {
		t.Fatalf("view: %s %q %q", v.State, v.Summary, v.Hint)
	}
	res, err := e.Down(ctx, "desk", DownOptions{})
	if err != nil || !res.WasOff {
		t.Fatalf("down of an off server: %+v %v", res, err)
	}
	_, err = e.Up(ctx, "desk", UpOptions{})
	var ue *config.UserError
	if !errors.As(err, &ue) || ue.Code != config.CodeOff || !strings.Contains(ue.Message, "no command to start it") {
		t.Fatalf("up without a start command: %v", err)
	}
}

func TestExistingStartsAndStopsWithItsCommands(t *testing.T) {
	e, w, events := newPowerEngine(t)
	ctx := context.Background()
	if _, err := e.Set(ctx, "desk", "up", "start-it"); err != nil {
		t.Fatal(err)
	}

	res, err := e.Up(ctx, "desk", UpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.AlreadyUp || !w.isOn() || strings.Join(w.shell, ",") != "start-it" {
		t.Fatalf("up: already %v, on %v, shell %v", res.AlreadyUp, w.isOn(), w.shell)
	}
	done := steps(*events, StepDone)
	for _, want := range []string{"wake", "boot", "ssh"} {
		if !has(done, want) {
			t.Errorf("step %s missing: %v", want, done)
		}
	}
	if res.View.State != StateRunning {
		t.Errorf("state after up: %s", res.View.State)
	}

	// A second up finds it on and runs no command.
	if _, err := e.Up(ctx, "desk", UpOptions{}); err != nil || len(w.shell) != 1 {
		t.Fatalf("second up: %v %v", err, w.shell)
	}

	// Without a stop command: poweroff on the server.
	down, err := e.Down(ctx, "desk", DownOptions{Force: true})
	if err != nil || down.WasOff || w.isOn() {
		t.Fatalf("down: %+v %v on=%v", down, err, w.isOn())
	}
	if last := w.runs[len(w.runs)-1]; last != poweroffScript {
		t.Errorf("last script: %q", last)
	}
	if v, _ := e.View(ctx, "desk", true); v.State != StateOff || !strings.HasPrefix(v.Summary, "Off. Last seen") || v.Hint != "" {
		t.Errorf("view after down: %s %q %q", v.State, v.Summary, v.Hint)
	}

	// With a stop command, that runs on this computer instead.
	w.set(true)
	if _, err := e.Set(ctx, "desk", "down", "stop-it"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Down(ctx, "desk", DownOptions{Force: true}); err != nil || w.shell[len(w.shell)-1] != "stop-it" {
		t.Fatalf("down with a command: %v %v", err, w.shell)
	}

	// A start command that fails says so.
	if _, err := e.Set(ctx, "desk", "up", "fail-it"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "desk", UpOptions{}); err == nil || !strings.Contains(err.Error(), "no such instance") {
		t.Fatalf("failing start: %v", err)
	}
}

func TestSetMAC(t *testing.T) {
	e, _, _ := newPowerEngine(t)
	if _, err := e.Set(context.Background(), "desk", "mac", "00-00-5E-00-53-01"); err != nil {
		t.Fatal(err)
	}
	if got := e.Cfg.Machines["desk"].Existing.MAC; got != "00:00:5e:00:53:01" {
		t.Errorf("mac: %q", got)
	}
	if _, err := e.Set(context.Background(), "desk", "mac", "nope"); err == nil {
		t.Error("a bad hardware address must be refused")
	}
}

func TestSuggestPower(t *testing.T) {
	_, home, _ := net.ParseCIDR("192.168.178.20/24")
	nets := []*net.IPNet{home}
	cases := []struct {
		name     string
		p        Probe
		up, down string
		missing  string
	}{
		{"gcp", Probe{Cloud: "gcp", Instance: "desk", Zone: "europe-west3-b", Project: "proj-1"},
			"gcloud compute instances start desk --zone europe-west3-b --project proj-1 --quiet", "", ""},
		{"azure", Probe{Cloud: "azure", Instance: "vm1", Group: "rg", Project: "00000000-0000-4000-8000-000000000001"},
			"az vm start --ids /subscriptions/00000000-0000-4000-8000-000000000001/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1",
			"az vm deallocate --ids /subscriptions/00000000-0000-4000-8000-000000000001/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1", ""},
		{"hetzner", Probe{Cloud: "hetzner", Instance: "4711"}, "hcloud server poweron 4711", "", ""},
		{"lan here", Probe{MAC: "00:00:5e:00:53:01", LAN: "192.168.178.31/24", WOL: "g"}, "salvo wol 00:00:5e:00:53:01", "", ""},
		{"lan elsewhere", Probe{MAC: "00:00:5e:00:53:01", LAN: "10.0.0.5/24"}, "", "", "--via"},
		{"wol off", Probe{MAC: "00:00:5e:00:53:01", LAN: "192.168.178.31/24", WOL: "d"}, "", "", "ethtool"},
		{"aws", Probe{Cloud: "aws", MAC: "0a:00:00:00:00:01", LAN: "172.31.0.4/20"}, "", "", "found no way"},
	}
	for _, c := range cases {
		got := SuggestPower(&c.p, nets)
		if got.Up != c.up || got.Down != c.down || !strings.Contains(got.Missing, c.missing) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func TestMagicPacket(t *testing.T) {
	hw, err := ParseMAC("00:00:5e:00:53:01")
	if err != nil {
		t.Fatal(err)
	}
	p := MagicPacket(hw)
	if len(p) != 102 || p[0] != 0xff || p[5] != 0xff || p[8] != 0x5e || p[101] != 0x01 {
		t.Errorf("packet: % x", p)
	}
	if !strings.Contains(WakeOnLANScript(hw), "wakeonlan 00:00:5e:00:53:01") {
		t.Error("script")
	}
}
