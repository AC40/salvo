package agent

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// maxSamples is one hour of history, one sample per minute.
const maxSamples = 60

// watchState is what the watch loop knows. It writes the state to
// /run/salvo/state.json once per minute, and `status`, which is another
// process, reads it there.
type watchState struct {
	Updated    time.Time `json:"updated"`
	LastActive time.Time `json:"last_active"`
	// QuietSince is when the last activity of an unarmed server ended.
	QuietSince time.Time `json:"quiet_since"`
	// Observed are the measured reasons of the last minute: ssh, agent,
	// cpu, custom.
	Observed []agentapi.Reason  `json:"observed"`
	Samples  []agentapi.Sample  `json:"samples"`
	CPU      float64            `json:"cpu"`
	System   agentapi.System    `json:"system"`
	Agents   []agentapi.Session `json:"agents"`
	Network  agentapi.Network   `json:"network"`
}

func (e *Env) loadState() (watchState, bool) {
	var s watchState
	if err := e.readJSON(stateFile, &s); err != nil {
		return watchState{}, false
	}
	return s, true
}

// booted returns when this server started. prepare writes the time; the
// kernel's uptime is the fallback.
func (e *Env) booted() time.Time {
	if n, err := strconv.ParseInt(e.readTrim(bootedFile), 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0)
	}
	if f := strings.Fields(e.readTrim("/proc/uptime")); len(f) > 0 {
		if up, err := strconv.ParseFloat(f[0], 64); err == nil {
			return e.Now().Add(-time.Duration(up * float64(time.Second))).Truncate(time.Second)
		}
	}
	return e.Now()
}

// watcher is the watch loop with its memory.
type watcher struct {
	e   *Env
	tun Tuning
	// readings are the processor times of the last 5 minutes.
	readings []cpuTimes
	// evalReading is the reading at the last decision.
	evalReading cpuTimes
	lastEval    time.Time
	lastRetry   time.Time
	st          watchState
}

// stopTimeout is how long a stop may take. Its longest steps have limits of
// their own that add up to less.
const stopTimeout = 20 * time.Minute

// canDelete reports whether this server has what it needs to delete itself: a
// token on Hetzner, and an identity from the cloud on the others.
func (w *watcher) canDelete() bool {
	m, err := w.e.loadMachine()
	if err != nil || m.Existing() {
		return false
	}
	return m.Provider != cloudHetzner || w.e.armHasSecret("token")
}

func newWatcher(e *Env) *watcher {
	w := &watcher{e: e, tun: e.tuning()}
	// A restart of the service (for example for a new agent version) must
	// not forget the history or the time of the last activity.
	if st, ok := e.loadState(); ok {
		w.st = st
	}
	return w
}

// Watch runs until the process ends.
func (e *Env) Watch() error {
	if !e.isRoot() {
		return errors.New("watch must run as root")
	}
	if m, err := e.loadMachine(); err == nil && m.Role == "builder" {
		e.logf("this server is a builder. It has no watch loop")
		for {
			e.Sleep(time.Hour)
		}
	}
	if m, err := e.loadMachine(); err == nil && m.Existing() {
		// /run is empty after a boot, and no prepare runs on this server.
		e.makeExistingRunDirs(m)
	}
	e.finishLeanBoot()
	w := newWatcher(e)
	if w.tun != defaultTuning() {
		e.logf("the times are changed by %s: %+v", tuningFile, w.tun)
	}
	for {
		w.tick()
		e.Sleep(w.tun.SampleEvery)
	}
}

// tick takes one sample, and once per minute it decides.
func (w *watcher) tick() {
	e := w.e
	now := e.Now()
	if r, ok := e.readCPU(); ok {
		if n := len(w.readings); n > 0 {
			w.st.CPU = round1(cpuPercent(w.readings[n-1], r))
		}
		w.readings = append(w.readings, r)
		// Keep one reading that is older than the window, as its start.
		for len(w.readings) > 2 && now.Sub(w.readings[1].At) >= cpuWindow {
			w.readings = w.readings[1:]
		}
	}
	if !w.lastEval.IsZero() && now.Sub(w.lastEval) < w.tun.EvalEvery {
		return
	}
	w.lastEval = now
	w.evaluate(now)
}

// cpuAverage is the use over the last 5 minutes.
func (w *watcher) cpuAverage() float64 {
	if len(w.readings) < 2 {
		return 0
	}
	return cpuPercent(w.readings[0], w.readings[len(w.readings)-1])
}

// evaluate measures the activity, writes the state and stops the server
// when it is due.
func (w *watcher) evaluate(now time.Time) {
	e := w.e
	m, err := e.loadMachine()
	if err != nil {
		e.logf("could not read %s: %v", agentapi.MachineFile, err)
		return
	}
	arm, armed := e.loadArm()
	home := homeOf(m)

	// The measured reasons.
	var observed []agentapi.Reason
	sessions := e.findSessions(home, now)
	observed = append(observed, agentReasons(sessions, home)...)
	sys, names := e.systemAndLogins(w.st.CPU)
	if len(names) > 0 {
		verb := "is"
		if len(names) > 1 {
			verb = "are"
		}
		observed = append(observed, agentapi.Reason{
			Kind:   agentapi.ReasonSSH,
			Detail: fmt.Sprintf("%s %s logged in over SSH", strings.Join(names, " and "), verb),
			// A user name does not start a sentence well.
			Short: "Someone is logged in over SSH",
		})
	}
	if busy, detail := cpuBusy(w.cpuAverage(), sys.CPUs); busy {
		observed = append(observed, agentapi.Reason{Kind: agentapi.ReasonCPU, Detail: detail})
	}
	observed = append(observed, e.busyScripts(m.User, home)...)
	observed = append(observed, setupReasons(e.loadSetup())...)

	holds := e.readHolds()
	e.cleanHolds(holds)
	e.syncKeep()

	d := Decide(DecideInput{
		Now:        now,
		Booted:     e.booted(),
		BootGrace:  w.tun.BootGrace,
		Armed:      armed,
		Arm:        arm,
		Policy:     m.Idle,
		KeepUntil:  e.keepUntil(),
		Holds:      holds,
		Observed:   observed,
		LastActive: w.st.LastActive,
		QuietSince: w.st.QuietSince,
		CanDelete:  w.canDelete(),
		Existing:   m.Existing(),
	})
	w.st.QuietSince = d.QuietSince

	// One sample per minute for the history.
	minuteCPU := w.st.CPU
	if n := len(w.readings); n > 0 {
		if w.evalReading.Total > 0 {
			minuteCPU = cpuPercent(w.evalReading, w.readings[n-1])
		}
		w.evalReading = w.readings[n-1]
	}
	memPct := 0.0
	if sys.MemTotalMB > 0 {
		memPct = float64(sys.MemUsedMB) / float64(sys.MemTotalMB) * 100
	}
	w.st.Samples = append(w.st.Samples, agentapi.Sample{T: now.Unix(), CPU: round1(minuteCPU), MemPct: round1(memPct), Active: d.Active})
	if len(w.st.Samples) > maxSamples {
		w.st.Samples = w.st.Samples[len(w.st.Samples)-maxSamples:]
	}
	w.st.Updated = now.UTC()
	w.st.LastActive = d.LastActive.UTC()
	w.st.Observed = observed
	w.st.System = sys
	w.st.Agents = sessions
	w.st.Network = e.collectNetwork()
	e.writeState(m, w.st)

	// A stop that is under way or done changes what there is to do.
	if st, ok := e.loadStop(); ok {
		w.afterStop(st, now)
		return
	}
	if !d.Stop {
		return
	}
	if w.tun.DryRun {
		e.logf("dry run: would stop now (%s)", d.StopReason)
		return
	}
	e.logf("%s. Stopping and deleting this server", d.StopReason)
	if err := e.Stop(StopOptions{Reason: d.StopReason}); err != nil {
		e.logf("%v", err)
	}
}

// writeState stores what the watch loop knows. On a server that Salvo did not
// make, only root and the machine's user may read it: it names the user's
// projects, and other people can have an account there.
func (e *Env) writeState(m *agentapi.Machine, st watchState) {
	mode := os.FileMode(0o644)
	if m.Existing() {
		mode = 0o600
	}
	if err := e.writeJSON(stateFile, st, mode); err != nil {
		e.logf("could not write %s: %v", stateFile, err)
		return
	}
	if a, ok := e.account(m.User); ok && m.Existing() {
		_ = e.Chown(e.P(stateFile), a.UID, a.GID)
	}
}

// afterStop looks after a server that should be gone.
//
//   - After `stop --no-delete` the caller deletes the server. When the server
//     still exists 15 minutes later, the caller is gone (the CLI died, the
//     laptop went to sleep), and the agent deletes the server itself. A
//     stopped server does no work and costs the full price.
//   - A stop whose process died half way is run again. The services are down
//     then, so the server does no work and costs the full price.
//   - A delete that failed is tried again every 5 minutes.
//   - A delete that the cloud accepted without effect is sent again after 10
//     minutes.
func (w *watcher) afterStop(st stopState, now time.Time) {
	if st.NoDelete && st.Phase == phaseStopped {
		if now.Sub(st.Updated) < w.tun.StopFallback {
			return // the caller still has time
		}
		if w.tun.DryRun {
			w.e.logf("dry run: would delete this server now, %s after the stop", minutes(now.Sub(st.Updated)))
			return
		}
		w.e.logf("this server was stopped %s ago and nobody deleted it. Deleting it now", minutes(now.Sub(st.Updated)))
		w.lastRetry = now
		// The same path as a normal stop: the services are down already,
		// so only the delete is left, with its retries and its report.
		if err := w.e.Stop(StopOptions{Reason: st.Reason}); err != nil {
			w.e.logf("%v", err)
		}
		return
	}
	if st.Phase == phaseRunning {
		if _, alive := w.e.procStartTicks(st.PID); alive && now.Sub(st.Updated) < stopTimeout || now.Sub(st.Updated) < time.Minute {
			return
		}
		if w.tun.DryRun || !w.canDelete() {
			return
		}
		w.e.logf("the stop that began %s ago did not finish. Stopping again", minutes(now.Sub(st.Started)))
		if err := w.e.Stop(StopOptions{Reason: st.Reason}); err != nil {
			w.e.logf("%v", err)
		}
		return
	}
	var wait time.Duration
	switch st.Phase {
	case phaseFailed:
		wait = 5 * time.Minute
	case phaseDeleting:
		wait = 10 * time.Minute
	default:
		return
	}
	last := st.Updated
	if w.lastRetry.After(last) {
		last = w.lastRetry
	}
	if now.Sub(last) < wait {
		return
	}
	w.lastRetry = now
	w.e.retryDelete(st)
}
