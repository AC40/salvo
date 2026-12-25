package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// Status builds the answer of `salvo-agent status`. Any user may call it.
// It reads what the watch loop wrote, and it reads the keep time and the
// holds itself, so that a change shows at once.
func (e *Env) Status() agentapi.Status {
	now := e.Now()
	tun := e.tuning()
	host, _ := os.Hostname()
	s := agentapi.Status{
		AgentVersion:  Version,
		Hostname:      host,
		Arch:          runtime.GOARCH,
		Now:           now.UTC(),
		Booted:        e.booted().UTC(),
		VolumeMounted: e.volumeMounted(),
		VolumeNew:     e.exists(volumeNewFile),
		Agents:        []agentapi.Session{},
		Tools:         []agentapi.Tool{},
		History:       []agentapi.Sample{},
	}
	s.Idle.Reasons = []agentapi.Reason{}

	m, merr := e.loadMachine()
	if merr != nil {
		s.Machine = host
		s.Provider = e.detectCloud()
		s.System = e.collectSystem(0)
		s.Idle.Summary = "This server has no machine config."
		if p := e.readTrim(prepareFile); p != "" {
			s.Problems = append(s.Problems, p)
		} else {
			s.Problems = append(s.Problems, "This server has no machine config ("+agentapi.MachineFile+"). It was not made by Salvo, or its first boot did not finish.")
		}
		return s
	}
	s.Machine = m.Name
	s.Provider = m.Provider
	s.Idle.Policy = m.Idle
	builder := m.Role == "builder"

	arm, armed := e.loadArm()
	s.Armed = armed
	if armed {
		s.Type = arm.Type
		s.Created = arm.Created.UTC()
	}
	s.Billing = billing(arm, armed, now)

	st, haveState := e.loadState()
	fresh := haveState && now.Sub(st.Updated) < 3*tun.EvalEvery+30*time.Second
	home := homeOf(m)
	observed := st.Observed
	if fresh {
		s.System = e.collectSystem(st.CPU)
		s.Agents = st.Agents
		s.Network = st.Network
	} else {
		// The watch loop does not run. Measure what one call can measure.
		s.System = e.collectSystem(0)
		s.Network = e.collectNetwork()
		observed = nil
		if s.VolumeMounted {
			s.Agents = e.findSessions(home, now)
			observed = agentReasons(s.Agents, home)
		}
	}
	if s.Agents == nil {
		s.Agents = []agentapi.Session{}
	}
	if haveState && st.Samples != nil {
		s.History = st.Samples
	}

	// The install is read live, and not from the last look of the watch loop.
	s.Setup = e.loadSetup()
	observed = withSetup(observed, s.Setup)
	if s.VolumeMounted {
		s.ToolsHash = e.readTrim(toolsHashFile)
	}
	s.Bare = !m.Existing() && !builder && !e.exists(bakedFile)
	if s.Setup != nil && s.Setup.Phase == agentapi.SetupFailed {
		s.Problems = append(s.Problems, setupProblem(s.Setup, m.Name))
	}

	keep := e.keepUntil()
	holds := e.readHolds()
	d := Decide(DecideInput{
		Now:        now,
		Booted:     s.Booted,
		BootGrace:  tun.BootGrace,
		Armed:      armed,
		Arm:        arm,
		Policy:     m.Idle,
		KeepUntil:  keep,
		Holds:      holds,
		Observed:   observed,
		LastActive: st.LastActive,
		Existing:   m.Existing(),
	})
	s.Idle.Active = d.Active
	if d.Reasons != nil {
		s.Idle.Reasons = d.Reasons
	}
	s.Idle.LastActive = d.LastActive.UTC()
	s.Idle.IdleSeconds = d.IdleSeconds
	s.Idle.StopAt = utcPtr(d.StopAt)
	s.Idle.Summary = d.Summary
	s.Idle.KeepUntil = utcPtr(keep)
	s.Idle.Holds = d.OpenHolds

	if m.Existing() {
		// Salvo did not make this server: no volume, no arm, no stop. Its
		// home folder is on its own disk.
		s.VolumeMounted = true
		s.Type = m.Type
		s.Created = s.Booted
		s.System.HomeTotalGB, s.System.HomeUsedGB = parseDf(e.quick("df", "-Pk", home))
		s.Idle.StopAt = nil
		if !fresh {
			s.Problems = append(s.Problems, "The watch service does not run. Look at `journalctl -u salvo-agent` on the server.")
		}
		return s
	}

	// Problems, most urgent first.
	if stop, ok := e.loadStop(); ok {
		// After `stop --no-delete` the watch loop deletes the server
		// itself when the caller did not.
		var fallbackAt *time.Time
		if stop.Phase == phaseStopped && stop.NoDelete && fresh && !builder {
			t := stop.Updated.Add(tun.StopFallback)
			fallbackAt = &t
		}
		summary, problems := stopProblems(stop, m.Name, now, fallbackAt)
		s.Idle.Active = false
		s.Idle.StopAt = utcPtr(fallbackAt)
		s.Idle.Summary = summary
		s.Problems = append(s.Problems, problems...)
		return s
	}
	if builder {
		s.Idle.Active = true
		s.Idle.StopAt = nil
		s.Idle.Summary = "This server builds an image. It has no volume and does not delete itself."
		return s
	}
	if p := e.readTrim(prepareFile); p != "" {
		s.Problems = append(s.Problems, p)
	} else if !s.VolumeMounted {
		s.Problems = append(s.Problems, "The volume is not mounted as /home. Tailscale, Docker and your services are off. Look at `journalctl -u salvo-prepare` on the server.")
	}
	if !s.VolumeMounted {
		s.Idle.StopAt = nil
		s.Idle.Summary = "Not ready: the volume is not mounted. This server does not delete itself."
	} else if !fresh {
		s.Idle.StopAt = nil
		// Right after the boot the watch loop has not looked yet.
		if now.Sub(s.Booted) > 2*time.Minute {
			s.Problems = append(s.Problems, "The watch service does not run, so this server does not delete itself when it is idle. Look at `journalctl -u salvo-agent` on the server.")
		}
	}
	if !armed && now.Sub(s.Booted) > unarmedProblemAfter {
		s.Problems = append(s.Problems, fmt.Sprintf("The Salvo CLI has not armed this server for %s, so it does not delete itself. Run `salvo up %s` again on your computer, or `salvo down %s`.", minutes(now.Sub(s.Booted)), m.Name, m.Name))
	}
	if armed && s.Provider == cloudHetzner && !e.armHasSecret("token") && !m.Idle.Never {
		s.Problems = append(s.Problems, fmt.Sprintf("This server has no API token, so it cannot delete itself. Run `salvo up %s` again on your computer.", m.Name))
	}
	if s.System.HomeTotalGB > 0 && s.System.HomeUsedGB/s.System.HomeTotalGB >= 0.95 {
		s.Problems = append(s.Problems, fmt.Sprintf("The volume is almost full: %.1f of %.1f GB are in use.", s.System.HomeUsedGB, s.System.HomeTotalGB))
	}
	return s
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// printStatus writes the status as JSON or as a few lines for people.
func (e *Env) printStatus(asJSON bool) error {
	s := e.Status()
	if asJSON {
		enc := json.NewEncoder(e.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(s)
	}
	now := e.Now()
	w := e.Stdout
	fmt.Fprintf(w, "%s", s.Machine)
	if s.Type != "" {
		fmt.Fprintf(w, "  (%s, %s)", s.Provider, s.Type)
	} else if s.Provider != "" {
		fmt.Fprintf(w, "  (%s)", s.Provider)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, s.Idle.Summary)
	for _, r := range s.Idle.Reasons {
		if len(s.Idle.Reasons) > 1 && r.Kind != agentapi.ReasonUnarmed {
			fmt.Fprintf(w, "  - %s\n", r.Detail)
		}
	}
	if s.Armed {
		line := fmt.Sprintf("Cost so far: %s (%s per hour", money(s.Billing.Cost, s.Billing.Currency, 2), money(s.Billing.Hourly, s.Billing.Currency, 3))
		if s.Billing.PaidUntil != nil {
			line += ", paid until " + clock(*s.Billing.PaidUntil, now)
		}
		fmt.Fprintln(w, line+").")
	}
	fmt.Fprintf(w, "Up for %s. CPU %.0f %%, memory %d of %d MB", minutes(now.Sub(s.Booted)), s.System.CPUPercent, s.System.MemUsedMB, s.System.MemTotalMB)
	if s.System.HomeTotalGB > 0 {
		fmt.Fprintf(w, ", /home %.1f of %.1f GB", s.System.HomeUsedGB, s.System.HomeTotalGB)
	}
	fmt.Fprintln(w, ".")
	if s.Network.TailscaleName != "" {
		fmt.Fprintf(w, "Tailscale: %s (%s).\n", s.Network.TailscaleName, s.Network.TailscaleIP)
	}
	for _, a := range s.Agents {
		if !a.Active {
			continue
		}
		title := toolTitle[a.Tool]
		if title == "" {
			title = a.Tool
		}
		where := ""
		if a.Project != "" {
			where = " in " + a.Project
		}
		fmt.Fprintf(w, "Agent: %s%s.\n", title, where)
	}
	for _, p := range s.Problems {
		fmt.Fprintf(w, "Problem: %s\n", strings.TrimSpace(p))
	}
	return nil
}
