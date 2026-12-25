package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// holdFile is one file in /run/salvo/holds. It is an agentapi.Hold with the
// start time of the process, so that a new process with the same number is
// not taken for the old one.
type holdFile struct {
	agentapi.Hold
	// StartTicks is field 22 of /proc/<pid>/stat, or 0 when unknown.
	StartTicks int64 `json:"start_ticks,omitempty"`
}

// procStartTicks reads when a process started, in clock ticks since boot. It
// returns false when the process does not exist.
func (e *Env) procStartTicks(pid int) (int64, bool) {
	b, err := os.ReadFile(e.P("/proc/" + strconv.Itoa(pid) + "/stat"))
	if err != nil {
		return 0, false
	}
	// The second field is the program name in brackets and may hold spaces.
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, true
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return 0, true
	}
	// A process that ended and waits for its parent does no work.
	if f[0] == "Z" {
		return 0, false
	}
	n, _ := strconv.ParseInt(f[19], 10, 64)
	return n, true
}

// holdAlive reports whether the process of a hold still runs.
func (e *Env) holdAlive(h holdFile) bool {
	if h.PID <= 0 {
		return false
	}
	ticks, ok := e.procStartTicks(h.PID)
	if !ok {
		return false
	}
	return h.StartTicks == 0 || ticks == 0 || ticks == h.StartTicks
}

// maxHolds is the most holds that count. Nobody needs more, and the files
// come from a folder that the user may write to.
const maxHolds = 200

// readHolds reads every hold file, oldest first.
func (e *Env) readHolds() []HoldState {
	entries, err := os.ReadDir(e.P(agentapi.HoldsDir))
	if err != nil {
		return nil
	}
	var out []HoldState
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		var h holdFile
		if len(out) >= maxHolds {
			break
		}
		b, err := e.readUserFile(agentapi.HoldsDir + "/" + ent.Name())
		if err != nil || json.Unmarshal(b, &h) != nil || h.ID == "" {
			continue
		}
		out = append(out, HoldState{Hold: h.Hold, Alive: e.holdAlive(h)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// cleanHolds removes the files of holds that are over. Only root calls it.
func (e *Env) cleanHolds(holds []HoldState) {
	now := e.Now()
	for _, h := range holds {
		if !h.Alive || (h.Expires != nil && !h.Expires.After(now)) {
			os.Remove(e.P(holdPath(h.ID)))
		}
	}
}

func holdPath(id string) string { return agentapi.HoldsDir + "/" + filepath.Base(id) + ".json" }

func newHoldID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b)
}

// Hold runs a command and keeps the server up while it runs. It returns the
// exit status of the command.
func (e *Env) Hold(reason string, limit time.Duration, argv []string) (int, error) {
	if len(argv) == 0 {
		return 2, errors.New("give a command after `--`, for example: salvo hold -- npm test")
	}
	if !e.exists(agentapi.HoldsDir) {
		return 1, fmt.Errorf("%s is missing, so this server is not ready yet. Try again in a moment", agentapi.HoldsDir)
	}
	if reason == "" {
		reason = filepath.Base(argv[0])
	}
	proc, err := e.Start(argv)
	if err != nil {
		return 127, fmt.Errorf("could not start %s: %v", argv[0], err)
	}
	h := holdFile{Hold: agentapi.Hold{ID: newHoldID(), Reason: reason, PID: proc.Pid(), Since: e.Now().UTC()}}
	h.StartTicks, _ = e.procStartTicks(h.PID)
	if limit > 0 {
		t := h.Since.Add(limit)
		h.Expires = &t
	}
	// The folder belongs to the group of the machine's user, so this needs
	// no sudo.
	werr := e.writeJSON(holdPath(h.ID), h, 0o664)
	if werr != nil {
		e.logf("could not write the hold (%v). The command runs, but it does not keep the server up", werr)
	}

	// Pass the signals of the terminal on, so that Ctrl-C ends the command
	// and not only this wrapper.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				proc.Signal(s)
			case <-done:
				return
			}
		}
	}()
	code := proc.Wait()
	close(done)
	signal.Stop(sigs)
	if werr == nil {
		os.Remove(e.P(holdPath(h.ID)))
	}
	return code, nil
}

// printHolds writes the holds as a table or as JSON.
func (e *Env) printHolds(asJSON bool) error {
	holds := e.readHolds()
	now := e.Now()
	if asJSON {
		out := []agentapi.Hold{}
		for _, h := range holds {
			if h.Alive && (h.Expires == nil || h.Expires.After(now)) {
				out = append(out, h.Hold)
			}
		}
		return json.NewEncoder(e.Stdout).Encode(out)
	}
	open := 0
	for _, h := range holds {
		if !h.Alive || (h.Expires != nil && !h.Expires.After(now)) {
			continue
		}
		open++
		line := fmt.Sprintf("%s  %-24s  pid %-7d  for %s", h.ID, h.Reason, h.PID, minutes(now.Sub(h.Since)))
		if h.Expires != nil {
			line += ", ends at " + clock(*h.Expires, now)
		}
		fmt.Fprintln(e.Stdout, line)
	}
	if open == 0 {
		fmt.Fprintln(e.Stdout, "No holds are open.")
	}
	return nil
}
