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

// The keep time lives in two files.
//
//   - /run/salvo/user/keep-until is the one that counts. Its folder belongs
//     to the group of the machine's user, so `salvo keep 2h` needs no sudo.
//   - /home/.salvo/keep-until is the copy on the volume. Root writes it, and
//     prepare reads it at boot, so a keep time outlives a new server.
//
// Both hold one time in RFC 3339 form. A missing or empty file means "off".

// parseKeepTime reads the content of a keep file. It also takes unix
// seconds.
func parseKeepTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		t := time.Unix(n, 0)
		return &t
	}
	return nil
}

// liveKeep reads the keep file that the user may write.
func (e *Env) liveKeep() string {
	b, err := e.readUserFile(runKeepFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// keepUntil returns the keep time that is not over, or nil.
func (e *Env) keepUntil() *time.Time {
	t := parseKeepTime(e.liveKeep())
	if t == nil || !t.After(e.Now()) {
		return nil
	}
	return t
}

// parseKeepDuration reads what people type after `salvo keep`: a Go
// duration (90m, 2h30m), a number of hours (3), or days (2d).
func parseKeepDuration(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	bad := fmt.Errorf("%q is not a time span. Use for example 45m, 2h, 1d or 3 (hours)", s)
	if s == "" {
		return 0, bad
	}
	var d time.Duration
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		d = time.Duration(n * float64(time.Hour))
	} else if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil {
			return 0, bad
		}
		d = time.Duration(n * 24 * float64(time.Hour))
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, bad
		}
	}
	if d <= 0 {
		return 0, errors.New("the time span must be longer than zero. To end a keep, use `salvo keep off`")
	}
	if d > 30*24*time.Hour {
		return 0, errors.New("the longest keep is 30 days. For a server that never stops on its own, set the idle rule of the machine to never")
	}
	return d, nil
}

// Keep sets or clears the keep time and tells the caller what it did.
func (e *Env) Keep(arg string) error {
	if !e.exists(dirOf(runKeepFile)) {
		return fmt.Errorf("this server is not ready yet (%s is missing). Try again in a moment", dirOf(runKeepFile))
	}
	if arg == "off" || arg == "0" || arg == "none" {
		if err := os.Remove(e.P(runKeepFile)); err != nil && !os.IsNotExist(err) {
			return keepWriteError(err)
		}
		if e.isRoot() {
			os.Remove(e.P(agentapi.KeepFile))
		}
		fmt.Fprintln(e.Stdout, "Keep is off. The idle rule decides again.")
		return nil
	}
	d, err := parseKeepDuration(arg)
	if err != nil {
		return err
	}
	now := e.Now()
	until := now.Add(d).UTC().Truncate(time.Second)
	data := []byte(until.Format(time.RFC3339) + "\n")
	if err := e.writeFile(runKeepFile, data, 0o664); err != nil {
		return keepWriteError(err)
	}
	if e.isRoot() {
		// Keep the file writable for the user, who may change it later.
		_ = e.Chown(e.P(runKeepFile), 0, e.machineGID())
		if e.volumeMounted() {
			_ = e.writeFile(agentapi.KeepFile, data, 0o600)
		}
	}
	fmt.Fprintf(e.Stdout, "No auto-stop until %s (%s from now).\n", clock(until, now), minutes(d))
	return nil
}

func keepWriteError(err error) error {
	if os.IsPermission(err) {
		return errors.New("you may not change the keep time. Run the command as the machine's user, or with sudo")
	}
	return fmt.Errorf("could not write the keep time: %v", err)
}

// syncKeep copies the live keep time to the volume. The watch loop calls it,
// because a user without sudo cannot write there.
func (e *Env) syncKeep() {
	if !e.volumeMounted() {
		return
	}
	live := e.liveKeep()
	if t := parseKeepTime(live); t == nil || !t.After(e.Now()) {
		live = ""
	}
	if live == e.readTrim(agentapi.KeepFile) {
		return
	}
	if live == "" {
		os.Remove(e.P(agentapi.KeepFile))
		return
	}
	_ = e.writeFile(agentapi.KeepFile, []byte(live+"\n"), 0o600)
}

// restoreKeep brings the keep time of the last server back at boot.
func (e *Env) restoreKeep() {
	if e.exists(runKeepFile) {
		return
	}
	t := parseKeepTime(e.readTrim(agentapi.KeepFile))
	if t == nil || !t.After(e.Now()) {
		os.Remove(e.P(agentapi.KeepFile))
		return
	}
	if err := e.writeFile(runKeepFile, []byte(t.UTC().Format(time.RFC3339)+"\n"), 0o664); err == nil {
		_ = e.Chown(e.P(runKeepFile), 0, e.machineGID())
	}
}

func dirOf(path string) string {
	if i := strings.LastIndex(path, "/"); i > 0 {
		return path[:i]
	}
	return "/"
}
