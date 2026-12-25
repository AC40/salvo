package engine

// Alerts: Salvo tells the user that a server or a watched service went down,
// and that it is back.
//
// `salvo watch` looks at every machine again and again, and gives each round
// to CheckAlerts. That compares it with alerts.json in the state folder. The
// file, and not the memory of one process, is what counts: the app starts a
// new `salvo watch` each time its panel opens, and a terminal may run one too.
//
// An alert must be true. So:
//
//   - One bad look is not enough: a restart or an update takes a few seconds.
//     A server must be away for a minute, a service for half a minute.
//   - A computer that slept starts over, and one without a network says
//     nothing about servers.
//   - What the user did through Salvo (`salvo down`) is no news. A cloud
//     machine of Salvo's that is off is the normal case.
//   - Services of a server that is away are not reported one by one.
//
// An alert goes two ways: into the frames of `salvo watch`, for the app's
// notification, and to the user's own command (config.Settings.NotifyCommand).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
)

// Alert kinds.
const (
	AlertServerDown = "server_down"
	AlertServerUp   = "server_up"
	// AlertServerLocked: the server is on, but Salvo cannot log in, so it
	// cannot see the services.
	AlertServerLocked   = "server_unreachable"
	AlertServiceDown    = "service_down"
	AlertServiceUp      = "service_up"
	AlertServiceCrashed = "service_crashed"
	AlertTest           = "test"
)

// Alert is one message for the user.
type Alert struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Machine string    `json:"machine,omitempty"`
	Service string    `json:"service,omitempty"`
	Title   string    `json:"title"`
	Text    string    `json:"text"`

	// Command is what happened with the user's own command: "" (there is
	// none), "waiting", "sent" or "failed", and Error says why it failed.
	Command string `json:"command,omitempty"`
	Error   string `json:"error,omitempty"`
	// Tries and Tried are for the next try.
	Tries int       `json:"tries,omitempty"`
	Tried time.Time `json:"tried,omitempty"`
}

// check is what Salvo remembers about one server or one service.
type check struct {
	// Seen is the last look, SeenUp the last good one.
	Seen   time.Time `json:"seen"`
	SeenUp time.Time `json:"seen_up,omitempty"`
	// Since is the first bad look in a row, and Looks counts them.
	Since time.Time `json:"since,omitempty"`
	Looks int       `json:"looks,omitempty"`
	// Down is true after the user was told, until they were told that it is back.
	Down bool `json:"down,omitempty"`
	// Back is the first good look in a row after that.
	Back     time.Time `json:"back,omitempty"`
	Restarts int       `json:"restarts,omitempty"`
	Crashed  time.Time `json:"crashed,omitempty"`
	// OnLAN is true when this computer was on the server's local network at
	// the last good look.
	OnLAN bool `json:"on_lan,omitempty"`
}

type alertBook struct {
	LastID int64             `json:"last_id"`
	Checks map[string]*check `json:"checks"`
	// Alerts are the last ones, oldest first.
	Alerts []Alert `json:"alerts"`
}

const (
	serverGrace  = 60 * time.Second
	lockedGrace  = 3 * time.Minute
	serviceGrace = 30 * time.Second
	// serviceBack is how long a service must run before it counts as back.
	// One that crashes again and again is not back between two crashes.
	serviceBack = 45 * time.Second
	// lookGap is a pause between two looks that means this computer slept.
	lookGap     = 3 * time.Minute
	crashPause  = time.Hour
	keptAlerts  = 50
	alertTries  = 5
	alertExpiry = 12 * time.Hour
	commandTime = 30 * time.Second
)

func alertsFile() string { return filepath.Join(config.StateDir(), "alerts.json") }

func loadAlerts() *alertBook {
	b := &alertBook{}
	if data, err := os.ReadFile(alertsFile()); err == nil {
		if json.Unmarshal(data, b) != nil {
			b = &alertBook{}
		}
	}
	if b.Checks == nil {
		b.Checks = map[string]*check{}
	}
	return b
}

func updateAlerts(fn func(b *alertBook)) *alertBook {
	var b *alertBook
	_ = flock.With(alertsFile(), func() error {
		b = loadAlerts()
		fn(b)
		if n := len(b.Alerts); n > keptAlerts {
			b.Alerts = b.Alerts[n-keptAlerts:]
		}
		data, err := json.MarshalIndent(b, "", "  ")
		if err != nil {
			return err
		}
		return flock.WriteFile(alertsFile(), data, 0o600)
	})
	return b
}

// add writes an alert into the book. IDs only grow, also when the file was
// lost, so that the app never takes a new alert for an old one.
func (b *alertBook) add(a Alert, now time.Time, command bool) {
	b.LastID = max(b.LastID+1, now.UnixMilli())
	a.ID, a.Time = b.LastID, now
	if command {
		a.Command = "waiting"
	}
	b.Alerts = append(b.Alerts, a)
}

func (b *alertBook) check(key string) *check {
	c := b.Checks[key]
	if c == nil {
		c = &check{}
		b.Checks[key] = c
	}
	return c
}

// RecentAlerts returns the last alerts, oldest first.
func RecentAlerts(n int) []Alert {
	list := loadAlerts().Alerts
	if len(list) > n {
		list = list[len(list)-n:]
	}
	if list == nil {
		list = []Alert{}
	}
	return list
}

type turn int

const (
	turnNone turn = iota
	turnDown
	turnUp
)

// look takes one look into account and says whether the user must hear of it.
func (c *check) look(bad bool, now time.Time, grace, back time.Duration) turn {
	if now.Sub(c.Seen) > lookGap {
		c.Back = time.Time{}
		if !c.Down {
			c.Since, c.Looks = time.Time{}, 0
		}
	}
	c.Seen = now
	if bad {
		c.Back = time.Time{}
		if c.Since.IsZero() {
			c.Since = now
		}
		c.Looks++
		if !c.Down && c.Looks >= 2 && now.Sub(c.Since) >= grace {
			c.Down = true
			return turnDown
		}
		return turnNone
	}
	c.SeenUp = now
	if !c.Down {
		c.Since, c.Looks = time.Time{}, 0
		return turnNone
	}
	if c.Back.IsZero() {
		c.Back = now
	}
	if now.Sub(c.Back) < back {
		return turnNone
	}
	c.Down, c.Since, c.Looks = false, time.Time{}, 0
	return turnUp
}

// rest forgets the bad looks: nothing can be said right now, or the state is
// what the user wants.
func (c *check) rest(now time.Time) {
	c.Seen, c.Since, c.Looks, c.Back = now, time.Time{}, 0, time.Time{}
}

// CheckAlerts takes one round of deep looks into account.
func (e *Engine) CheckAlerts(ctx context.Context, views []*MachineView) {
	now := e.Now()
	command := strings.TrimSpace(e.Cfg.Settings.NotifyCommand) != ""

	// Whether this computer has a network costs a second or more to find
	// out, so ask before the lock, and only when a server is away.
	online := map[string]bool{}
	reached := false
	for _, v := range views {
		reached = reached || (v.State == StateRunning && v.Status != nil && !v.ViaLAN && !(v.Existing && isTailnet(v.Config.Existing.Address)))
	}
	for _, v := range views {
		if v.Config.Alerts && v.Existing && v.State == StateOff {
			addr := v.Config.Existing.Address
			online[v.Name] = (reached && !isTailnet(addr)) || e.Online(ctx, addr)
		}
	}
	nets := e.Networks()

	if ctx.Err() != nil {
		// The looks were cut off. They say nothing.
		return
	}
	watched := false
	for _, v := range views {
		watched = watched || v.Config.Alerts
	}
	if !watched && len(loadAlerts().Checks) == 0 {
		return
	}
	updateAlerts(func(b *alertBook) {
		keep := map[string]bool{}
		for _, v := range views {
			if !v.Config.Alerts {
				continue
			}
			keep[v.Name] = true
			for _, id := range v.Config.Services {
				keep[v.Name+"/"+id] = true
			}
			e.checkMachine(b, v, now, command, online[v.Name], nets)
		}
		for key := range b.Checks {
			if !keep[key] {
				delete(b.Checks, key)
			}
		}
		for _, v := range views {
			v.Alarm = b.Checks[v.Name] != nil && b.Checks[v.Name].Down
		}
	})
}

// MarkAlarms sets Alarm as the last round of CheckAlerts left it.
func MarkAlarms(views []*MachineView) {
	b := loadAlerts()
	for _, v := range views {
		v.Alarm = v.Config.Alerts && b.Checks[v.Name] != nil && b.Checks[v.Name].Down
	}
}

func (e *Engine) checkMachine(b *alertBook, v *MachineView, now time.Time, command, online bool, nets []*net.IPNet) {
	c := b.check(v.Name)
	clock := func(t time.Time) string { return t.Local().Format("15:04") }
	switch {
	case v.Op != nil || v.State == StateStarting || v.State == StateStopping || v.State == StateError:
		c.rest(now)
		return

	case v.State == StateOff:
		if !v.Existing {
			// A cloud machine of Salvo's that is off is how it should be.
			c.rest(now)
			c.Down = false
			return
		}
		if st := LoadState(v.Name); st.LastDown.After(c.SeenUp) {
			// The user turned it off.
			c.rest(now)
			c.Down = false
			return
		}
		lan := v.Config.Existing.Address
		moved := c.OnLAN && !onNetworkOf(lan, nets)
		if c.SeenUp.IsZero() || (!c.Down && (!online || moved)) {
			// It was not on since the alerts are on, or it is this computer
			// that is away.
			c.rest(now)
			return
		}
		if c.look(true, now, serverGrace, 0) == turnDown {
			text := "It has not answered since " + clock(c.Since) + "."
			if isTailnet(lan) {
				text += " It is off, it has no network, or its Tailscale stopped."
			} else {
				text += " It is off, or it has no network."
			}
			if n := len(v.Config.Services); n > 0 {
				text += " Salvo cannot see its services until it is back."
			}
			b.add(Alert{Kind: AlertServerDown, Machine: v.Name, Title: v.Name + " is down", Text: text}, now, command)
		}
		return

	case v.State == StateUnreachable:
		if c.look(true, now, lockedGrace, 0) == turnDown {
			b.add(Alert{Kind: AlertServerLocked, Machine: v.Name, Title: v.Name + " does not let Salvo in",
				Text: "It is on, but Salvo has not been able to log in since " + clock(c.Since) + ", so it cannot see how the server is."}, now, command)
		}
		return
	}

	if v.Status == nil {
		// Running, but nobody asked it.
		return
	}
	since := c.Since
	if v.Existing {
		c.OnLAN = onNetworkOf(v.Config.Existing.Address, nets)
	}
	if c.look(false, now, 0, 0) == turnUp {
		b.add(Alert{Kind: AlertServerUp, Machine: v.Name, Title: v.Name + " is back",
			Text: "It was away for " + longSpan(now.Sub(since)) + "."}, now, command)
	}

	for _, s := range v.Services {
		e.checkService(b, v.Name, s, now, command)
	}
}

func (e *Engine) checkService(b *alertBook, machine string, s Service, now time.Time, command bool) {
	c := b.check(machine + "/" + s.ID)
	if s.State == ServiceUnknown {
		c.rest(now)
		return
	}
	first := c.SeenUp.IsZero()
	since := c.Since
	name := s.Title + " on " + machine
	// A start that never ends is as bad as a stop.
	switch c.look(s.State != ServiceUp, now, serviceGrace, serviceBack) {
	case turnDown:
		detail := s.Detail
		if s.State == ServiceStarting {
			detail = "it does not finish its start"
		}
		text := "Stopped"
		if detail != "" {
			text = strings.ToUpper(detail[:1]) + detail[1:]
		}
		if s.Since != nil {
			text += ", since " + s.Since.Local().Format("15:04")
			if now.Sub(*s.Since) > 20*time.Hour {
				text += s.Since.Local().Format(" on 2 Jan")
			}
		}
		text += "."
		b.add(Alert{Kind: AlertServiceDown, Machine: machine, Service: s.ID, Title: name + " is down", Text: text}, now, command)
	case turnUp:
		b.add(Alert{Kind: AlertServiceUp, Machine: machine, Service: s.ID, Title: name + " is back",
			Text: "It was down for " + longSpan(c.Back.Sub(since)) + "."}, now, command)
	default:
		// A crash between two looks: systemd started it again already.
		if !first && !c.Down && s.State == ServiceUp && s.Restarts > c.Restarts && now.Sub(c.Crashed) > crashPause {
			c.Crashed = now
			b.add(Alert{Kind: AlertServiceCrashed, Machine: machine, Service: s.ID, Title: name + " crashed",
				Text: "It was started again on its own and runs now."}, now, command)
		}
	}
	c.Restarts = s.Restarts
}

// TestAlert sends a message on every way, so that the user can check them.
func (e *Engine) TestAlert() Alert {
	command := strings.TrimSpace(e.Cfg.Settings.NotifyCommand) != ""
	b := updateAlerts(func(b *alertBook) {
		b.add(Alert{Kind: AlertTest, Title: "Salvo can reach you", Text: "This is a test. An alert about a server or a service looks like this."}, e.Now(), command)
	})
	return b.Alerts[len(b.Alerts)-1]
}

// SendAlerts runs the user's command for every alert that waits for it. An
// alert that did not go out is tried again at a later call. Each alert is
// claimed in the file first, so that two processes do not send it twice.
func (e *Engine) SendAlerts(ctx context.Context) {
	command := strings.TrimSpace(e.Cfg.Settings.NotifyCommand)
	waits := func(a Alert) bool { return a.Command == "waiting" }
	any := false
	for _, a := range loadAlerts().Alerts {
		any = any || waits(a)
	}
	if !any {
		return
	}
	now := e.Now()
	var mine []Alert
	updateAlerts(func(b *alertBook) {
		for i := range b.Alerts {
			a := &b.Alerts[i]
			if !waits(*a) || (a.Tries > 0 && now.Sub(a.Tried) < commandTime+15*time.Second) {
				continue
			}
			if command == "" || a.Tries >= alertTries || now.Sub(a.Time) > alertExpiry {
				a.Command = "failed"
				continue
			}
			a.Tries, a.Tried = a.Tries+1, now
			mine = append(mine, *a)
		}
	})
	var wg sync.WaitGroup
	for _, a := range mine {
		wg.Add(1)
		go func(a Alert) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, commandTime)
			defer cancel()
			err := e.Shell(cctx, command, map[string]string{
				"SALVO_ALERT_TITLE": a.Title, "SALVO_ALERT_TEXT": a.Text, "SALVO_ALERT_KIND": a.Kind,
				"SALVO_MACHINE": a.Machine, "SALVO_SERVICE": a.Service,
			}, nil)
			updateAlerts(func(b *alertBook) {
				for i := range b.Alerts {
					if b.Alerts[i].ID != a.ID {
						continue
					}
					if err == nil {
						b.Alerts[i].Command, b.Alerts[i].Error = "sent", ""
					} else {
						b.Alerts[i].Error = err.Error()
						if a.Kind == AlertTest {
							// The user waits for the answer. No second try.
							b.Alerts[i].Command = "failed"
						}
					}
				}
			})
		}(a)
	}
	wg.Wait()
}

// canReach reports whether this computer has the network that leads to the
// address: a working Tailscale for an address in the tailnet, and the
// internet for any other one.
func canReach(ctx context.Context, address string) bool {
	if isTailnet(address) {
		if on, known := tailscaleOnline(ctx); known && !on {
			return false
		}
	}
	if ip := net.ParseIP(address); ip != nil && ip.IsPrivate() && onNetworkOf(address, localNetworks()) {
		return true
	}
	// Two well-known servers. Only a connection, no data.
	for _, host := range []string{"1.1.1.1:443", "8.8.8.8:443"} {
		d := net.Dialer{Timeout: 3 * time.Second}
		if conn, err := d.DialContext(ctx, "tcp", host); err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// tailscaleOnline asks the Tailscale of this computer whether it is
// connected. known is false when there is no command to ask.
func tailscaleOnline(ctx context.Context) (on, known bool) {
	for _, bin := range []string{"tailscale", "/usr/local/bin/tailscale", "/opt/homebrew/bin/tailscale", "/Applications/Tailscale.app/Contents/MacOS/Tailscale"} {
		path, err := exec.LookPath(bin)
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		cmd := exec.CommandContext(cctx, path, "status", "--json", "--peers=false")
		// The program in the app bundle is the app itself, unless it is
		// told to be the command.
		cmd.Env = append(os.Environ(), "TAILSCALE_BE_CLI=1")
		out, err := cmd.Output()
		cancel()
		var st struct {
			BackendState string
			Self         struct{ Online bool }
		}
		if err != nil || json.Unmarshal(out, &st) != nil {
			continue
		}
		return st.BackendState == "Running" && st.Self.Online, true
	}
	return false, false
}

func parseSwitch(key, value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "true", "yes", "1":
		return true, nil
	case "off", "false", "no", "0":
		return false, nil
	}
	return false, config.Errf("", "%s must be on or off, not %q.", key, value)
}

func alertsNote(name string, on bool) string {
	if on {
		return fmt.Sprintf("Salvo tells you when %s or one of its watched services goes down, while the app or `salvo watch` runs.", name)
	}
	return "Salvo sends no more alerts about " + name + "."
}
