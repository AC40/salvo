package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
)

// alertRig is a server of the user's own with two services, and a clock.
type alertRig struct {
	e      *Engine
	now    time.Time
	online bool
	view   *MachineView
}

func newAlertRig(t *testing.T) *alertRig {
	e, _ := newTestEngine(t)
	r := &alertRig{e: e, now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.Local), online: true}
	e.Now = func() time.Time { return r.now }
	e.Online = func(context.Context, string) bool { return r.online }
	e.Networks = func() []*net.IPNet { return nil }
	r.view = &MachineView{Name: "pi", Existing: true, State: StateRunning, Status: &agentapi.Status{},
		Config: config.Machine{Alerts: true, Services: []string{"tailscaled", "proxy"}, Existing: &config.Existing{Address: "100.64.0.9"}},
		Services: []Service{
			{ID: "tailscaled", Title: "Tailscale", State: ServiceUp},
			{ID: "proxy", Title: "proxy", State: ServiceUp},
		}}
	return r
}

// looks runs n rounds, 20 seconds apart, and returns the kinds of the new alerts.
func (r *alertRig) looks(n int) string {
	before := len(RecentAlerts(keptAlerts))
	for i := 0; i < n; i++ {
		r.now = r.now.Add(20 * time.Second)
		r.e.CheckAlerts(context.Background(), []*MachineView{r.view})
	}
	var kinds []string
	for _, a := range RecentAlerts(keptAlerts)[before:] {
		kinds = append(kinds, a.Kind)
	}
	return strings.Join(kinds, ",")
}

func (r *alertRig) expect(t *testing.T, what string, n int, want string) {
	t.Helper()
	if got := r.looks(n); got != want {
		t.Errorf("%s: alerts %q, want %q", what, got, want)
	}
}

func TestServiceAlerts(t *testing.T) {
	r := newAlertRig(t)
	proxy := &r.view.Services[1]
	r.expect(t, "all up", 3, "")
	proxy.State = ServiceDown
	r.expect(t, "one bad look", 1, "")
	proxy.State = ServiceUp
	r.expect(t, "a short restart", 3, "")

	proxy.State, proxy.Detail = ServiceDown, "failed with the exit code 1"
	r.expect(t, "down", 10, "service_down")
	a := RecentAlerts(1)[0]
	if a.Title != "proxy on pi is down" || !strings.HasPrefix(a.Text, "Failed with the exit code 1.") || a.Command != "" {
		t.Errorf("alert: %+v", a)
	}
	// Up between two crashes is not back.
	proxy.State = ServiceUp
	r.expect(t, "up for a moment", 1, "")
	proxy.State = ServiceDown
	r.expect(t, "down again", 3, "")
	proxy.State = ServiceUp
	r.expect(t, "back", 6, "service_up")
	proxy.State = ServiceDown
	r.expect(t, "one bad look after that", 1, "")
	proxy.State = ServiceUp
	r.expect(t, "fine", 2, "")

	proxy.Restarts = 1
	r.expect(t, "a crash between two looks", 3, "service_crashed")
	proxy.Restarts = 2
	r.expect(t, "the next crash in the same hour", 3, "")

	proxy.State = ServiceUnknown
	r.expect(t, "no answer about the service", 10, "")
}

func TestServerAlerts(t *testing.T) {
	r := newAlertRig(t)
	off := func() {
		r.view.State, r.view.Status, r.view.Services = StateOff, nil, unknownServices(r.view.Config.Services)
	}
	on := func() { r.view.State, r.view.Status = StateRunning, &agentapi.Status{} }

	off()
	r.expect(t, "off since before the alerts", 10, "")
	on()
	r.expect(t, "on", 2, "")
	off()
	r.expect(t, "a short reboot", 3, "")
	r.expect(t, "away", 10, "server_down")
	if a := RecentAlerts(1)[0]; a.Title != "pi is down" || !strings.Contains(a.Text, "its Tailscale stopped") {
		t.Errorf("alert: %+v", a)
	}
	on()
	r.expect(t, "back", 2, "server_up")

	off()
	r.online = false
	r.expect(t, "this computer has no network", 20, "")
	r.online = true
	r.now = r.now.Add(8 * time.Hour)
	r.expect(t, "the first look after a sleep", 1, "")
	on()
	r.expect(t, "it was there all the time", 2, "")

	UpdateState("pi", func(l *LocalState) { l.LastDown = r.now.Add(time.Second) })
	off()
	r.expect(t, "salvo down is no news", 10, "")

	on()
	r.expect(t, "on again", 1, "")
	r.view.State, r.view.Status = StateUnreachable, nil
	r.expect(t, "no login for a minute", 4, "")
	r.expect(t, "no login for longer", 10, "server_unreachable")

	r.view.Config.Alerts = false
	r.expect(t, "alerts off", 3, "")
	if n := len(loadAlerts().Checks); n != 0 {
		t.Errorf("%d checks stay after the alerts are off", n)
	}
}

func TestMachineOfSalvoThatStopsIsNoNews(t *testing.T) {
	r := newAlertRig(t)
	r.view.Existing, r.view.Config.Existing = false, nil
	r.expect(t, "on", 2, "")
	r.view.State, r.view.Status = StateOff, nil
	r.expect(t, "off", 10, "")
}

func TestNotifyCommand(t *testing.T) {
	r := newAlertRig(t)
	r.e.Cfg.Settings.NotifyCommand = "tell-me"
	fail := true
	var sent []string
	r.e.Shell = func(_ context.Context, cmd string, env map[string]string, _ func(string)) error {
		if cmd != "tell-me" {
			t.Errorf("command %q", cmd)
		}
		if fail {
			return errors.New("no network")
		}
		sent = append(sent, env["SALVO_ALERT_TITLE"]+"|"+env["SALVO_MACHINE"]+"|"+env["SALVO_SERVICE"])
		return nil
	}
	ctx := context.Background()
	r.looks(1)
	r.view.Services[1].State = ServiceDown
	r.expect(t, "down", 4, "service_down")
	r.e.SendAlerts(ctx)
	if a := RecentAlerts(1)[0]; a.Command != "waiting" || a.Error != "no network" {
		t.Errorf("after a failure: %+v", a)
	}
	fail = false
	r.e.SendAlerts(ctx)
	if len(sent) != 0 {
		t.Error("the second try must wait: another process may still send it")
	}
	r.now = r.now.Add(time.Minute)
	r.e.SendAlerts(ctx)
	r.e.SendAlerts(ctx)
	if strings.Join(sent, ",") != "proxy on pi is down|pi|proxy" || RecentAlerts(1)[0].Command != "sent" {
		t.Errorf("sent %v, alert %+v", sent, RecentAlerts(1)[0])
	}
}
