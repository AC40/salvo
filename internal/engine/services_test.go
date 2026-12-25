package engine

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
)

func TestParseServices(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ids := []string{"tailscaled", "proxy", "loop", "nope", "user:rex", "docker:redis", "docker:web", "docker:gone"}
	out := `Uptime=1000.50
# tailscaled
Description=Tailscale node agent
LoadState=loaded
ActiveState=active
SubState=running
Backend=Stopped
# proxy
LoadState=loaded
ActiveState=failed
SubState=failed
Result=exit-code
ExecMainStatus=3
StateChangeTimestampMonotonic=940500000
# loop
LoadState=loaded
ActiveState=activating
SubState=auto-restart
NRestarts=9
# nope
LoadState=not-found
ActiveState=inactive
# user:rex
LoadState=loaded
ActiveState=active
SubState=running
# docker:redis
Status=running
Health=unhealthy
# docker:web
Status=exited
ExitCode=137
FinishedAt=2026-12-22T11:00:00.5Z
# docker:gone
Status=missing
`
	got := parseServices(ids, out, now)
	want := []struct{ state, detail string }{
		{ServiceDown, "the service runs, but Tailscale is turned off"}, {ServiceDown, "failed with the exit code 3"},
		{ServiceDown, "it crashes, and systemd starts it again and again"}, {ServiceMissing, "not on this server"},
		{ServiceUp, ""}, {ServiceDown, "it runs, but its health check fails"}, {ServiceDown, "stopped with the exit code 137"}, {ServiceMissing, "not on this server"},
	}
	for i, w := range want {
		if got[i].State != w.state || got[i].Detail != w.detail {
			t.Errorf("%s: %s %q, want %s %q", ids[i], got[i].State, got[i].Detail, w.state, w.detail)
		}
	}
	if s := got[1].Since; s == nil || now.Sub(*s).Round(time.Second) != time.Minute {
		t.Errorf("since: %v", s)
	}
	if got[4].Title != "rex" || got[0].Title != "Tailscale" {
		t.Errorf("titles: %q %q", got[0].Title, got[4].Title)
	}
	if s := parseServices(ids[:1], "", now); s[0].State != ServiceUnknown {
		t.Errorf("no answer must be unknown, not down: %+v", s)
	}
}

func TestScriptsAreValidShell(t *testing.T) {
	for name, body := range map[string]string{
		"services": servicesScript([]string{"tailscaled", "user:rex", "docker:redis", "x.timer"}), "list": listServicesScript, "light": lightScript,
	} {
		c := exec.Command("sh", "-n")
		c.Stdin = strings.NewReader(body)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
	if _, err := CleanServiceID("a; rm -rf /"); err == nil {
		t.Error("a service name must not hold shell")
	}
}

func TestWatchServices(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.WatchServices(ctx, "ci", []string{"tailscale"}); err == nil {
		t.Error("a machine that is off cannot say what it has")
	}
	if _, err := e.Up(ctx, "ci", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := e.WatchServices(ctx, "ci", []string{"tailscale", "uptime", "rex", "redis"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.Cfg.Machines["ci"].Services, ","); got != "tailscaled,uptimekuma,user:rex,docker:redis" {
		t.Errorf("services: %s", got)
	}
	if !res.Alerts || !res.AlertsTurnedOn || len(res.Services) != 4 || res.Services[3].State != ServiceUp {
		t.Errorf("answer: %+v", res)
	}
	if _, err := e.WatchServices(ctx, "ci", []string{"nope"}); err == nil {
		t.Error("a service that is not there must fail")
	}
	t.Setenv("SALVO_FAKE_SERVICES_DOWN", "uptimekuma")
	v, _ := e.View(ctx, "ci", true)
	if !v.Services[1].Broken() || v.State != StateRunning {
		t.Errorf("view: %+v", v.Services)
	}
	if _, err := e.Set(ctx, "ci", "alerts", "off"); err != nil {
		t.Fatal(err)
	}
	if err := e.UnwatchServices("ci", []string{"tailscale", "rex"}); err != nil {
		t.Fatal(err)
	}
	// The change is in the file, and adding more does not turn alerts on again.
	if res, err = e.WatchServices(ctx, "ci", []string{"cron"}); err != nil || res.Alerts {
		t.Errorf("%+v %v", res, err)
	}
	cfg, _ := config.Load()
	if got := strings.Join(cfg.Machines["ci"].Services, ","); got != "uptimekuma,docker:redis,cron" {
		t.Errorf("saved: %s", got)
	}
}

const lightAnswer = `hostname=pi
uptime=200000.0
load=0.50
cpus=4
cpu1=cpu 100 0 100 800 0 0 0 0
mem_total=4194304
mem_free=3145728
home_total=62914560
home_used=6291456
ts_state=Running
ts_name=pi.tail.ts.net.
ts_ip=100.64.0.9
cpu2=cpu 150 0 100 850 0 0 0 0
`

func TestParseLight(t *testing.T) {
	now := time.Now()
	st, err := parseLight(lightAnswer, now)
	if err != nil {
		t.Fatal(err)
	}
	if st.System.CPUPercent != 50 || st.System.MemUsedMB != 1024 || st.System.HomeTotalGB != 60 || st.Idle.Summary != "Up for 2 days." || st.Network.TailscaleName != "pi.tail.ts.net" {
		t.Errorf("%+v %+v %q", st.System, st.Network, st.Idle.Summary)
	}
	if _, err := parseLight("motd\n", now); err == nil {
		t.Error("an answer without an uptime is no status")
	}
	h := addSample([]agentapi.Sample{{T: now.Add(-2 * time.Hour).Unix()}, {T: now.Add(-time.Minute).Unix()}}, st, now)
	if len(h) != 2 || h[1].CPU != 50 || h[1].MemPct != 25 {
		t.Errorf("history: %+v", h)
	}
	if h = addSample(h, st, now.Add(20*time.Second)); len(h) != 2 {
		t.Errorf("one sample per minute: %+v", h)
	}
}

// lightBox answers as a server without the agent.
type lightBox struct {
	Box
	services string
}

func (b lightBox) Status(context.Context) (*agentapi.Status, error) {
	return parseLight(lightAnswer, time.Now())
}
func (b lightBox) UserOutput(context.Context, string, string) (string, error) { return b.services, nil }

func TestDeadTailscaleIsNotADeadServer(t *testing.T) {
	e, _ := newTestEngine(t)
	e.Cfg.Machines["pi"] = &config.Machine{User: "robin", Alerts: true, Services: []string{"tailscaled"},
		Existing: &config.Existing{SSHHost: "pi", Address: "100.64.0.9", LAN: "192.168.7.20", WatchOnly: true}}
	home := true
	e.Networks = func() []*net.IPNet {
		if !home {
			return nil
		}
		_, n, _ := net.ParseCIDR("192.168.7.0/24")
		return []*net.IPNet{n}
	}
	e.Reach = func(_ context.Context, host string, _ int) error {
		if host == "192.168.7.20" {
			return nil
		}
		return errors.New("timeout")
	}
	dialed := ""
	e.Dial = func(d DialSpec) Box {
		dialed = d.Server.PublicIP
		return lightBox{services: "Uptime=200000\n# tailscaled\nLoadState=loaded\nActiveState=inactive\n"}
	}
	v, err := e.View(context.Background(), "pi", true)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != StateRunning || !v.ViaLAN || dialed != "192.168.7.20" || v.Services[0].State != ServiceDown || !strings.Contains(v.Hint, "not answer over Tailscale") {
		t.Errorf("at home: %+v", v)
	}
	home = false
	if v, _ = e.View(context.Background(), "pi", true); v.State != StateOff {
		t.Errorf("elsewhere, 192.168.7.20 is another computer: %s", v.State)
	}
}
