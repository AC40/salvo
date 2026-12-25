package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// Phases of a stop, as written to /run/salvo/stop.json.
const (
	phaseRunning  = "running"  // services are going down
	phaseStopped  = "stopped"  // the volume is unmounted; the caller deletes the server
	phaseDeleting = "deleting" // the cloud accepted the delete
	phaseFailed   = "failed"   // the server could not delete itself
)

// stopState is what a stop leaves for `status` and for the watch loop.
type stopState struct {
	Phase    string    `json:"phase"`
	Reason   string    `json:"reason"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
	NoDelete bool      `json:"no_delete,omitempty"`
	// Error is why the delete failed, in plain words and without secrets.
	Error string `json:"error,omitempty"`
	PID   int    `json:"pid,omitempty"`
}

// StopOptions are the flags of `salvo-agent stop`.
type StopOptions struct {
	Reason string
	// NoDelete leaves the delete of the server to the caller.
	NoDelete bool
}

func (e *Env) loadStop() (stopState, bool) {
	var s stopState
	if err := e.readJSON(stopFile, &s); err != nil || s.Phase == "" {
		return stopState{}, false
	}
	return s, true
}

func (e *Env) saveStop(s stopState) {
	s.Updated = e.Now().UTC()
	if err := e.writeJSON(stopFile, s, 0o644); err != nil {
		e.logf("could not write %s: %v", stopFile, err)
	}
}

// loadSecrets reads the self-destruct secrets: from the volume, or from the
// copy in /run that a stop makes before it unmounts the volume.
func (e *Env) loadSecrets() map[string]string {
	for _, f := range []string{agentapi.SecretsFile, runSecrets} {
		var s map[string]string
		if err := e.readJSON(f, &s); err == nil && len(s) > 0 {
			return s
		}
	}
	return nil
}

// sessionRecord describes the life of this server up to now.
func sessionRecord(m *agentapi.Machine, arm agentapi.Arm, armed bool, booted, now time.Time, reason string) agentapi.SessionRecord {
	rec := agentapi.SessionRecord{End: now.UTC().Truncate(time.Second), Reason: reason}
	if m != nil {
		rec.Machine, rec.Provider = m.Name, m.Provider
	}
	if !armed {
		// No price is known. The record still says that the server ran.
		rec.Start = booted.UTC().Truncate(time.Second)
		rec.BilledSeconds = int(now.Sub(booted) / time.Second)
		return rec
	}
	// The start is the creation time from the Arm document, so that this
	// record and the CLI's own record of the session match.
	rec.Start = arm.Created.UTC()
	rec.Type = arm.Type
	rec.Hourly = arm.Hourly
	rec.Currency = arm.Currency
	rec.Spot = arm.Spot
	rec.BilledSeconds = billedSeconds(arm, now.Sub(arm.Created))
	rec.Cost = cost(rec.BilledSeconds, arm.Hourly)
	return rec
}

// appendSession adds one line to the session file on the volume.
func (e *Env) appendSession(rec agentapi.SessionRecord) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(e.P(agentapi.SessionsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// readSessions reads the session file. A line that is not a record is
// skipped.
func (e *Env) readSessions() ([]agentapi.SessionRecord, error) {
	out := []agentapi.SessionRecord{}
	f, err := os.Open(e.P(agentapi.SessionsFile))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var rec agentapi.SessionRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil && !rec.End.IsZero() {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}

// hoursText writes billed seconds as hours for the hook: "2" or "0.25".
func hoursText(billed int) string {
	return strconv.FormatFloat(float64(billed)/3600, 'f', -1, 64)
}

// runStopHook runs the user's hook ~/.config/salvo/hooks/stopping, for
// example to send a push message. It runs as the user and has 20 seconds.
func (e *Env) runStopHook(m *agentapi.Machine, rec agentapi.SessionRecord) {
	hook := homeOf(m) + "/.config/salvo/hooks/stopping"
	info, err := os.Stat(e.P(hook))
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return
	}
	res, err := e.Runner.Run(context.Background(), Cmd{
		Name: "runuser",
		Args: []string{"-u", m.User, "--", hook},
		Env: []string{
			"HOME=" + homeOf(m),
			"SALVO_MACHINE=" + m.Name,
			"SALVO_REASON=" + rec.Reason,
			"SALVO_HOURS=" + hoursText(rec.BilledSeconds),
			"SALVO_COST=" + strconv.FormatFloat(rec.Cost, 'f', 2, 64),
			"SALVO_CURRENCY=" + rec.Currency,
		},
		Timeout: 20 * time.Second,
	})
	switch {
	case err != nil:
		e.logf("the hook %s did not finish: %v", hook, err)
	case res.Code != 0:
		e.logf("the hook %s ended with status %d", hook, res.Code)
	}
}

// waitForNobody gives the programs of the user time to end cleanly. It
// returns as soon as none is left.
func (e *Env) waitForNobody(user string, limit time.Duration) {
	const step = 100 * time.Millisecond
	for waited := time.Duration(0); waited < limit; waited += step {
		// pgrep ends with status 1 when it finds nothing.
		res, err := e.Runner.Run(context.Background(), Cmd{Name: "pgrep", Args: []string{"-u", user}, Timeout: 2 * time.Second})
		if err == nil && res.Code == 1 {
			return
		}
		e.Sleep(step)
	}
}

// shutDown ends everything that writes to the volume and unmounts it. It
// reports whether /home is free.
func (e *Env) shutDown(user string) bool {
	// The process must not stand in a folder of the volume.
	if e.Root == "" {
		_ = os.Chdir("/")
	}
	if s := e.loadSetup(); s != nil && s.Phase == agentapi.SetupRunning {
		e.try("systemctl", "stop", "salvo-setup.service")
	}
	e.try("loginctl", "terminate-user", user)
	// One call: systemd stops them at the same time, in the order that they need.
	e.try("systemctl", "stop", "docker.socket", "docker.service", "containerd.service", "tailscaled.service")
	e.waitForNobody(user, 2*time.Second)
	e.try("pkill", "-KILL", "-u", user)
	e.try("sync")
	for _, p := range []string{"/var/lib/docker", "/var/lib/containerd", "/var/lib/tailscale"} {
		if e.isMounted(p) {
			// -R also takes mounts that a container left below it.
			if _, err := e.run("umount", "-R", p); err != nil {
				e.try("umount", "-l", p)
			}
		}
	}
	clean := true
	if e.volumeMounted() {
		_, err := e.run("umount", homeDir)
		if err != nil {
			e.Sleep(3 * time.Second)
			e.try("pkill", "-KILL", "-u", user)
			_, err = e.run("umount", homeDir)
		}
		if err != nil {
			// Something still holds a file. A lazy unmount frees the mount
			// point now and the disk when the last file closes.
			e.logf("/home is busy (%v). Unmounting it lazily", err)
			e.try("umount", "-l", homeDir)
			clean = false
		}
	}
	e.try("sync")
	return clean
}

// Stop writes the session record, stops everything that writes to the
// volume, unmounts it and deletes the server.
func (e *Env) Stop(opt StopOptions) error {
	if !e.isRoot() {
		return errors.New("stop must run as root")
	}
	if opt.Reason == "" {
		opt.Reason = "salvo down"
	}
	now := e.Now()
	m, _ := e.loadMachine()
	arm, armed := e.loadArm()
	prev, hadPrev := e.loadStop()
	if hadPrev && prev.Phase == phaseRunning && prev.PID > 0 && prev.PID != os.Getpid() && now.Sub(prev.Started) < 10*time.Minute {
		if _, alive := e.procStartTicks(prev.PID); alive {
			return errors.New("a stop is already under way on this server")
		}
	}

	// Read the secrets before the volume goes away, and keep a copy in
	// memory-backed /run for a later try.
	secrets := e.loadSecrets()
	if len(secrets) > 0 && !e.exists(runSecrets) {
		_ = e.writeJSON(runSecrets, secrets, 0o600)
	}

	st := stopState{Phase: phaseRunning, Reason: opt.Reason, Started: now.UTC(), NoDelete: opt.NoDelete, PID: os.Getpid()}
	alreadyDown := hadPrev && prev.Phase != phaseRunning && !e.volumeMounted()
	if alreadyDown {
		// An earlier stop did the work. Only the delete is left.
		st.Started = prev.Started
		st.Reason = prev.Reason
	}
	e.saveStop(st)

	if !alreadyDown && m != nil && m.Role != "builder" {
		rec := sessionRecord(m, arm, armed, e.booted(), now, opt.Reason)
		if e.volumeMounted() {
			if err := e.appendSession(rec); err != nil {
				e.logf("could not write the session record: %v", err)
			}
		}
		e.runStopHook(m, rec)
		e.logf("stopping services (%s)", opt.Reason)
		if !e.shutDown(m.User) {
			e.logf("the volume was busy at the unmount. The data is synced")
		}
	}

	if opt.NoDelete {
		st.Phase = phaseStopped
		e.saveStop(st)
		fmt.Fprintln(e.Stdout, "stopped")
		return nil
	}

	err := e.deleteWithRetry(selfDelete{Machine: m, Arm: arm, Secrets: secrets})
	if err != nil {
		st.Phase = phaseFailed
		st.Error = err.Error()
		e.saveStop(st)
		name := "<machine>"
		if m != nil {
			name = m.Name
		}
		return fmt.Errorf("this server could not delete itself: %v. It keeps billing. Run `salvo down %s` on your computer", err, name)
	}
	st.Phase = phaseDeleting
	e.saveStop(st)
	fmt.Fprintln(e.Stdout, "The cloud accepted the delete. This server goes away now.")
	return nil
}

// retryDelete is called by the watch loop for a server that should be gone:
// its delete failed, or the cloud accepted it and nothing happened.
func (e *Env) retryDelete(st stopState) {
	m, _ := e.loadMachine()
	arm, _ := e.loadArm()
	err := e.deleteSelf(selfDelete{Machine: m, Arm: arm, Secrets: e.loadSecrets()})
	if err != nil {
		st.Phase = phaseFailed
		st.Error = err.Error()
		e.logf("this server still cannot delete itself: %v. It keeps billing", err)
	} else {
		st.Phase = phaseDeleting
		st.Error = ""
		e.logf("the cloud accepted the delete")
	}
	e.saveStop(st)
}

// stopProblems says what `status` reports about a stop.
//
// fallbackAt is when the agent deletes a server that was stopped with
// --no-delete and that nobody deleted, or nil when no watch loop runs.
func stopProblems(st stopState, machine string, now time.Time, fallbackAt *time.Time) (summary string, problems []string) {
	since := minutes(now.Sub(st.Started))
	switch st.Phase {
	case phaseRunning:
		summary = fmt.Sprintf("Stopping now (%s).", st.Reason)
	case phaseStopped:
		summary = fmt.Sprintf("Stopped %s ago (%s). The volume is unmounted and the server waits for its delete.", since, st.Reason)
		switch {
		case fallbackAt == nil:
			if now.Sub(st.Updated) > 10*time.Minute {
				problems = append(problems, fmt.Sprintf("This server was stopped %s ago and still exists. It keeps billing. Run `salvo down %s` on your computer.", since, machine))
			}
		case fallbackAt.After(now):
			summary += fmt.Sprintf(" If nobody deletes it, it deletes itself at %s.", clock(*fallbackAt, now))
		default:
			summary += " Nobody deleted it, so it deletes itself now."
		}
	case phaseDeleting:
		summary = fmt.Sprintf("Stopped (%s). The cloud accepted the delete %s ago.", st.Reason, minutes(now.Sub(st.Updated)))
		if now.Sub(st.Updated) > 10*time.Minute {
			problems = append(problems, fmt.Sprintf("The cloud accepted the delete of this server %s ago, and the server still exists. It keeps billing. Run `salvo down %s` on your computer.", minutes(now.Sub(st.Updated)), machine))
		}
	case phaseFailed:
		summary = fmt.Sprintf("Stopped (%s), but the delete failed. This server keeps billing.", st.Reason)
		problems = append(problems, fmt.Sprintf("This server could not delete itself: %s. It keeps billing. Run `salvo down %s` on your computer.", strings.TrimSuffix(st.Error, "."), machine))
	}
	return summary, problems
}
