package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/tools"
)

// fakeBox is the pretend agent of a server in the fake cloud. It answers like
// a machine that does a believable amount of work, so that the terminal and
// the app can be shown and tested without a cloud.
type fakeBox struct {
	e    *Engine
	spec DialSpec
}

func (b *fakeBox) cloud() *fake.Cloud { return fake.New(fake.StatePath()) }

func (b *fakeBox) wait(ctx context.Context, times int) error {
	d := fake.Delay() * time.Duration(times)
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// gone fails like a login on a server that does not exist any more.
func (b *fakeBox) gone() error {
	if b.spec.Kind != provider.Fake || b.spec.Builder {
		return nil
	}
	err := errors.New("ssh: connect to host " + b.spec.Server.PublicIP + " port 22: Operation timed out")
	_ = b.cloud().Update(func(w *fake.World) error {
		for _, s := range w.Servers {
			if s.ID == b.spec.Server.ID {
				err = nil
			}
		}
		return nil
	})
	return err
}

func (b *fakeBox) Target() remote.Target {
	return remote.Target{Host: b.spec.Server.PublicIP, User: "root"}
}
func (b *fakeBox) Close() {}

func (b *fakeBox) WaitReady(ctx context.Context, timeout time.Duration) error { return b.wait(ctx, 4) }

func (b *fakeBox) AgentVersion(ctx context.Context) string {
	_ = fake.Trip(ctx)
	return b.e.AgentVersion
}

func (b *fakeBox) InstallAgent(ctx context.Context, bin []byte) error { return b.wait(ctx, 1) }

func (b *fakeBox) BringAgent(ctx context.Context, bin []byte, timeout time.Duration) error {
	return b.wait(ctx, 3)
}

func (b *fakeBox) Bootstrap(ctx context.Context) (string, error) { return "", b.wait(ctx, 1) }

func (b *fakeBox) SetDeadline(ctx context.Context, arm agentapi.Arm, after time.Duration) error {
	return ctx.Err()
}

// StartSetup pretends an install that takes some seconds.
func (b *fakeBox) StartSetup(ctx context.Context, req agentapi.SetupRequest) error {
	return b.cloud().Update(func(w *fake.World) error {
		st := w.Boxes[b.spec.Machine]
		if st == nil {
			st = &fake.BoxState{}
			w.Boxes[b.spec.Machine] = st
		}
		st.SetupStart = time.Now()
		st.SetupEnd = st.SetupStart.Add(fake.Delay() * 14)
		st.SetupHash, st.ToolsHash, st.Bare = req.Hash, req.Hash, false
		return nil
	})
}

// setup is the state of the pretend install.
func (b *fakeBox) setup(st fake.BoxState, now time.Time) *agentapi.Setup {
	if st.SetupStart.IsZero() {
		return nil
	}
	s := &agentapi.Setup{Phase: agentapi.SetupDone, Started: st.SetupStart, Hash: st.SetupHash}
	if left := st.SetupEnd.Sub(now); left > 0 {
		titles := []string{"Docker, Node.js, Tailscale and the base packages", "Claude Code", "Codex", "T3 Code"}
		total := st.SetupEnd.Sub(st.SetupStart)
		s.Phase = agentapi.SetupRunning
		s.Title = titles[min(int(float64(total-left)/float64(total)*float64(len(titles))), len(titles)-1)]
	} else {
		end := st.SetupEnd
		s.Finished = &end
	}
	return s
}

func (b *fakeBox) Arm(ctx context.Context, arm agentapi.Arm) error {
	if err := fake.Trip(ctx); err != nil {
		return err
	}
	return b.cloud().Update(func(w *fake.World) error {
		st := w.Boxes[b.spec.Machine]
		if st == nil {
			st = &fake.BoxState{}
			w.Boxes[b.spec.Machine] = st
		}
		st.Armed, st.Hourly, st.Currency, st.Type = true, arm.Hourly, arm.Currency, arm.Type
		return nil
	})
}

func (b *fakeBox) HostProof(ctx context.Context) (string, string, error) {
	const key = "ssh-ed25519 AAAAdemo"
	// Like the real agent: the number comes from the user data of the server.
	var doc agentapi.Machine
	err := b.cloud().Update(func(w *fake.World) error {
		_ = json.Unmarshal([]byte(w.UserData[b.spec.Server.Name]), &doc)
		return ctx.Err()
	})
	return agentapi.HostProof(doc.HostProof, key), key, err
}

func (b *fakeBox) Stop(ctx context.Context, reason string) error { return b.wait(ctx, 3) }

func (b *fakeBox) Keep(ctx context.Context, duration string) error {
	if err := fake.Trip(ctx); err != nil {
		return err
	}
	if err := b.gone(); err != nil {
		return err
	}
	return b.cloud().Update(func(w *fake.World) error {
		st := w.Boxes[b.spec.Machine]
		if st == nil {
			return nil
		}
		if duration == "off" {
			st.KeepUntil = time.Time{}
			return nil
		}
		d, err := time.ParseDuration(duration)
		if err != nil {
			return err
		}
		st.KeepUntil = time.Now().Add(d)
		return nil
	})
}

func (b *fakeBox) Sessions(ctx context.Context) ([]agentapi.SessionRecord, error) {
	return nil, fake.Trip(ctx)
}

func (b *fakeBox) Run(ctx context.Context, s Script) error {
	lines := []string{"==> Getting ready", "==> Installing", "==> Checking", "==> Done"}
	for _, l := range lines {
		if err := b.wait(ctx, 2); err != nil {
			return err
		}
		if s.OnLine != nil {
			s.OnLine(l)
		}
	}
	return nil
}

// Output answers the tool check with a believable state. The variable
// SALVO_FAKE_LOGINS_OPEN lists tools that pretend to wait for a login.
func (b *fakeBox) Output(ctx context.Context, s Script) (string, error) {
	if err := b.wait(ctx, 1); err != nil {
		return "", err
	}
	open := map[string]bool{}
	for _, id := range strings.Split(os.Getenv("SALVO_FAKE_LOGINS_OPEN"), ",") {
		open[strings.TrimSpace(id)] = true
	}
	// A pretend login that was done stays done.
	_ = b.cloud().Update(func(w *fake.World) error {
		if st := w.Boxes[b.spec.Machine]; st != nil {
			for _, id := range st.LoggedIn {
				delete(open, id)
			}
		}
		return nil
	})
	versions := map[string]string{"tailscale": "1.94.2", "github": "2.83.1", "claude": "2.4.11", "codex": "0.98.0", "opencode": "1.3.2",
		"t3": "0.9.4", "rex": "0.31.0", "herdr": "0.9.1", "nomac": "0.39.2", "docker": "28.5.1", "node": "v24.11.0", "python": "3.12.3", "bun": "1.3.4", "go": "1.27.5", "rust": "1.94.0"}
	details := map[string]string{"tailscale": b.spec.Machine + ".tail-demo.ts.net", "github": "octocat", "t3": "running",
		"rex": "http://" + b.spec.Machine + ".tail-demo.ts.net:7297"}
	var sb strings.Builder
	for _, line := range strings.Split(s.Body, "\n") {
		id, ok := strings.CutPrefix(line, "echo '# ")
		if !ok {
			continue
		}
		id = strings.TrimSuffix(id, "'")
		sb.WriteString("# " + id + "\ninstalled=1\nversion=" + versions[id] + "\n")
		if d := details[id]; d != "" && !open[id] {
			sb.WriteString("detail=" + d + "\n")
		}
		if t, ok := tools.Get(id); ok && t.Login != "" {
			if open[id] {
				sb.WriteString("logged_in=0\n")
			} else {
				sb.WriteString("logged_in=1\n")
			}
		}
	}
	return sb.String(), nil
}

// UserOutput answers the two scripts of services.go. The variable
// SALVO_FAKE_SERVICES_DOWN lists services that pretend to have failed.
func (b *fakeBox) UserOutput(ctx context.Context, user, body string) (string, error) {
	if err := b.wait(ctx, 1); err != nil {
		return "", err
	}
	down := map[string]bool{}
	for _, id := range strings.Split(os.Getenv("SALVO_FAKE_SERVICES_DOWN"), ",") {
		down[strings.TrimSpace(id)] = true
	}
	units := []struct{ id, about, path string }{
		{"tailscaled", "Tailscale node agent", "/usr/lib/systemd/system/tailscaled.service"},
		{"uptimekuma", "Uptime Kuma", "/etc/systemd/system/uptimekuma.service"},
		{"postgresql", "PostgreSQL database server", "/usr/lib/systemd/system/postgresql.service"},
		{"cron", "Regular background program processing daemon", "/usr/lib/systemd/system/cron.service"},
		{"user:rex", "Rex", "/home/dev/.config/systemd/user/rex.service"},
	}
	block := func(id, about, path string) string {
		name := strings.TrimPrefix(id, userPrefix)
		state := "ActiveState=active\nSubState=running\nResult=success\nExecMainStatus=0\nStateChangeTimestampMonotonic=30000000\n"
		if down[id] {
			state = "ActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=1\nStateChangeTimestampMonotonic=99700000000\n"
		}
		return "Id=" + name + ".service\nDescription=" + about + "\nLoadState=loaded\nType=simple\nUnitFileState=enabled\nFragmentPath=" + path + "\n" + state
	}
	container := map[bool]string{false: "running", true: "exited"}[down["docker:redis"]]
	var sb strings.Builder
	sb.WriteString("Uptime=100000.00\n")
	if body == listServicesScript {
		sb.WriteString("# system\n")
		for _, u := range units[:4] {
			sb.WriteString(block(u.id, u.about, u.path) + "\n")
		}
		sb.WriteString("# user\n" + block(units[4].id, units[4].about, units[4].path) + "\n# docker\nredis\tredis:8\t" + container + "\n")
		return sb.String(), nil
	}
	m, _, _, err := b.e.Machine(b.spec.Machine)
	if err != nil {
		return "", err
	}
	for _, id := range m.Services {
		sb.WriteString("# " + id + "\n")
		if id == "docker:redis" {
			sb.WriteString("Status=" + container + "\nExitCode=1\nImage=redis:8\n")
		}
		for _, u := range units {
			if u.id == id {
				sb.WriteString(block(u.id, u.about, u.path))
			}
		}
	}
	return sb.String(), nil
}

func (b *fakeBox) Upload(ctx context.Context, data []byte, path string, mode os.FileMode) error {
	return b.wait(ctx, 1)
}

// wave is a smooth pseudo-random value between 0 and 1 for a point in time.
func wave(t time.Time, seed float64) float64 {
	x := float64(t.Unix())/60 + seed
	v := 0.5 + 0.28*math.Sin(x/7) + 0.17*math.Sin(x/2.3+seed) + 0.09*math.Sin(x*1.7)
	return math.Max(0, math.Min(1, v))
}

func (b *fakeBox) Status(ctx context.Context) (*agentapi.Status, error) {
	if err := b.wait(ctx, 1); err != nil {
		return nil, err
	}
	if err := b.gone(); err != nil {
		return nil, err
	}
	now := time.Now()
	srv := b.spec.Server
	var box fake.BoxState
	_ = b.cloud().Update(func(w *fake.World) error {
		if st := w.Boxes[b.spec.Machine]; st != nil {
			box = *st
			st.VolumeNew = false
		}
		return nil
	})
	m, _, _, err := b.e.Machine(b.spec.Machine)
	if err != nil {
		return nil, err
	}
	seed := float64(len(b.spec.Machine)*7 + int(b.spec.Machine[0]))
	cpus := 8
	for _, o := range fake.Catalog {
		if o.Type == srv.Type {
			cpus = o.CPUs
		}
	}
	// The pretend machine works in waves: busy for a while, then quiet.
	busy := wave(now, seed) > 0.42
	st := &agentapi.Status{
		AgentVersion: b.e.Version, Machine: b.spec.Machine, Hostname: b.spec.Machine, Provider: string(provider.Fake),
		Type: srv.Type, Arch: srv.Arch, Now: now, Booted: srv.Created.Add(9 * time.Second), Created: srv.Created,
		Armed: box.Armed, VolumeMounted: true, VolumeNew: box.VolumeNew,
		Bare: box.Bare, Setup: b.setup(box, now), ToolsHash: box.ToolsHash,
		Network: agentapi.Network{TailscaleName: b.spec.Machine + ".tail-demo.ts.net", TailscaleIP: "100.64.0.7", TailscaleState: "Running"},
	}
	for i := 59; i >= 0; i-- {
		t := now.Add(-time.Duration(i) * time.Minute)
		if t.Before(srv.Created) {
			continue
		}
		w := wave(t, seed)
		st.History = append(st.History, agentapi.Sample{T: t.Unix(), CPU: math.Round(w*w*920) / 10, MemPct: math.Round((28+w*34)*10) / 10, Active: w > 0.42})
	}
	w := wave(now, seed)
	st.System = agentapi.System{
		CPUs: cpus, Load1: math.Round(w*w*float64(cpus)*90) / 100, CPUPercent: math.Round(w*w*920) / 10,
		MemTotalMB: cpus * 2048, MemUsedMB: int(float64(cpus*2048) * (0.28 + w*0.34)),
		HomeTotalGB: float64(m.VolumeGB), HomeUsedGB: math.Round(float64(m.VolumeGB)*0.37*10) / 10,
		RootTotalGB: 160, RootUsedGB: 9.4, Containers: 3,
	}
	// The agents fit the state: one of them works on a busy machine, and all
	// of them are quiet for at least the idle time on an idle one.
	quiet := time.Duration(4+int(now.Unix()/60)%19) * time.Minute
	projects := []string{"~/dev/storefront", "~/dev/api", "~/dev/ios-app"}
	for i, p := range projects {
		tool := []string{"claude", "codex", "claude"}[i]
		// A transcript counts as activity for 5 minutes, so on an idle
		// machine the last write is older than the idle time plus those.
		last := now.Add(-quiet - 5*time.Minute - time.Duration(i*11)*time.Minute)
		if busy && i == 0 {
			last = now.Add(-20 * time.Second)
		}
		st.Agents = append(st.Agents, agentapi.Session{Tool: tool, Project: p, LastActive: last, Active: now.Sub(last) < 5*time.Minute})
	}

	idle := agentapi.Idle{Policy: agentapi.IdlePolicy{Minutes: m.IdleMinutes, Never: m.AlwaysOn, MaxHours: m.MaxHours}}
	age := now.Sub(srv.Created)
	paidUntil := srv.Created.Add(time.Duration(math.Ceil(age.Hours()+1e-9)) * time.Hour)
	switch {
	case !box.Armed:
		idle.Active = true
		idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonUnarmed, Detail: "waiting for salvo up to finish"}}
		idle.Summary = "Starting."
	case st.Setup != nil && st.Setup.Phase == agentapi.SetupRunning:
		idle.Active = true
		idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonHold, Detail: "installing your tools"}}
		idle.Summary = "Installing your tools."
	case box.KeepUntil.After(now):
		idle.Active = true
		ku := box.KeepUntil
		idle.KeepUntil = &ku
		idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonKeep, Detail: "until " + ku.Format("15:04")}}
		idle.Summary = "Kept up until " + ku.Format("15:04") + "."
	case age < 10*time.Minute:
		idle.Active = true
		idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonBoot, Detail: fmt.Sprintf("booted %d min ago", int(age.Minutes()))}}
		idle.Summary = fmt.Sprintf("Started %d min ago.", int(age.Minutes()))
		if age < time.Minute {
			idle.Summary = "Just started."
		}
	case busy:
		idle.Active = true
		idle.Reasons = []agentapi.Reason{
			{Kind: agentapi.ReasonAgent, Detail: "Claude Code is working in ~/dev/storefront", Short: "Claude Code is working"},
			{Kind: agentapi.ReasonCPU, Detail: fmt.Sprintf("processors %.0f %% busy", st.System.CPUPercent)},
		}
		idle.Summary = "Claude Code is working, and 1 more activity."
	default:
		mins := int(quiet / time.Minute)
		idle.IdleSeconds = mins * 60
		idle.LastActive = now.Add(-time.Duration(mins) * time.Minute)
		if !m.AlwaysOn {
			stop := paidUntil.Add(-9 * time.Minute)
			if stop.Before(now) {
				stop = now.Add(2 * time.Minute)
			}
			idle.StopAt = &stop
			idle.Summary = fmt.Sprintf("Idle for %d min. Deletes itself at %s if it stays idle.", mins, stop.Format("15:04"))
		} else {
			idle.Summary = fmt.Sprintf("Idle for %d min. This machine stays up until you stop it.", mins)
		}
	}
	if idle.Active {
		idle.LastActive = now
	}
	st.Idle = idle
	// A server of the user's own has no start time that Salvo knows, and no bill.
	if !srv.Created.IsZero() {
		hours := math.Ceil(age.Hours() + 1e-9)
		st.Billing = agentapi.Billing{Hourly: box.Hourly, Currency: box.Currency, Unit: "hour", Cost: hours * box.Hourly, PaidUntil: &paidUntil}
	}
	return st, nil
}
