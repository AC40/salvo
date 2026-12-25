package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// The install of the tools takes one to three minutes. Nobody should wait for
// it, and it must not end when the user closes the laptop. So the CLI hands
// over the scripts and goes, and the install runs in a systemd unit of its
// own. While it runs, the server counts as busy.

const (
	setupUnit = "salvo-setup"
	// setupStep and setupFail start the lines that the scripts print for us.
	// They are the same as in internal/tools and in the image recipe.
	setupStep = "==> "
	setupFail = "!! "
	// toolsHashFile is on the volume, next to the tools that it stands for.
	toolsHashFile = agentapi.StateDir + "/tools-hash"
	// systemTries is how often the system packages are tried. A package
	// server can fail for a moment.
	systemTries = 3
)

// loadSetup reads the state of the install. An install whose process is gone
// was cut off.
func (e *Env) loadSetup() *agentapi.Setup {
	var s agentapi.Setup
	if err := e.readJSON(setupFile, &s); err != nil || s.Phase == "" {
		return nil
	}
	if s.Phase == agentapi.SetupRunning {
		alive := false
		if s.PID > 0 {
			_, alive = e.procStartTicks(s.PID)
		} else {
			// The unit has not started yet.
			alive = e.Now().Sub(s.Started) < 2*time.Minute
		}
		if !alive {
			s.Phase, s.Error = agentapi.SetupFailed, "it was cut off"
		}
	}
	return &s
}

// setupReasons keeps the server up while the install runs.
func setupReasons(s *agentapi.Setup) []agentapi.Reason {
	if s == nil || s.Phase != agentapi.SetupRunning {
		return nil
	}
	return []agentapi.Reason{{Kind: agentapi.ReasonHold, Detail: setupDetail, Short: setupDetail}}
}

const setupDetail = "installing your tools"

// withSetup puts the live state of the install into the reasons that the
// watch loop saw up to a minute ago.
func withSetup(observed []agentapi.Reason, s *agentapi.Setup) []agentapi.Reason {
	out := setupReasons(s)
	for _, r := range observed {
		if r.Kind != agentapi.ReasonHold || r.Detail != setupDetail {
			out = append(out, r)
		}
	}
	return out
}

func setupProblem(s *agentapi.Setup, machine string) string {
	what := "The install of your tools did not finish"
	if len(s.Failed) > 0 {
		what = "These tools did not install: " + strings.Join(s.Failed, ", ")
	}
	if s.Error != "" {
		what += " (" + strings.TrimSuffix(s.Error, ".") + ")"
	}
	return what + ". Try again: salvo tools " + machine + " --install"
}

// StartSetup takes the scripts and starts the install. It returns at once.
func (e *Env) StartSetup(r io.Reader) error {
	if !e.isRoot() {
		return errors.New("setup must run as root")
	}
	data, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil {
		return err
	}
	var req agentapi.SetupRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return fmt.Errorf("the setup request is not valid JSON: %v", err)
	}
	if !existingUserRE.MatchString(req.User) {
		return fmt.Errorf("%q is not an account name", req.User)
	}
	if old := e.loadSetup(); old != nil && old.Phase == agentapi.SetupRunning {
		if old.Hash == req.Hash {
			fmt.Fprintln(e.Stdout, "running")
			return nil
		}
		return errors.New("another install of tools runs on this server. Wait for it to finish")
	}
	if err := e.mkdir(setupDir, 0o700); err != nil {
		return err
	}
	if err := e.writeFile(setupDir+"/request.json", data, 0o600); err != nil {
		return err
	}
	st := agentapi.Setup{Phase: agentapi.SetupRunning, Title: "Getting ready", Started: e.Now().UTC(), Hash: req.Hash}
	if err := e.writeJSON(setupFile, st, 0o644); err != nil {
		return err
	}
	e.try("systemctl", "reset-failed", setupUnit+".service")
	if _, err := e.run("systemd-run", "--quiet", "--collect", "--no-block", "--unit", setupUnit,
		"--description", "Salvo: install your tools", agentapi.AgentPath, "setup-run"); err != nil {
		os.Remove(e.P(setupFile))
		return fmt.Errorf("the install did not start: %v", err)
	}
	fmt.Fprintln(e.Stdout, "started")
	return nil
}

// RunSetup is the install itself. The unit salvo-setup runs it.
func (e *Env) RunSetup() error {
	if !e.isRoot() {
		return errors.New("setup-run must run as root")
	}
	var req agentapi.SetupRequest
	if err := e.readJSON(setupDir+"/request.json", &req); err != nil {
		return fmt.Errorf("could not read the setup request: %v", err)
	}
	st := agentapi.Setup{Phase: agentapi.SetupRunning, Title: "Getting ready", Started: e.Now().UTC(), Hash: req.Hash, PID: os.Getpid()}
	save := func() {
		if err := e.writeJSON(setupFile, st, 0o644); err != nil {
			e.logf("could not write %s: %v", setupFile, err)
		}
	}
	save()
	log, err := os.OpenFile(e.P(setupDir+"/log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()

	last := ""
	onLine := func(line string) {
		fmt.Fprintln(log, line)
		switch {
		case strings.HasPrefix(line, setupStep):
			st.Title = strings.TrimPrefix(line, setupStep)
			save()
		case strings.HasPrefix(line, setupFail):
			st.Failed = append(st.Failed, strings.TrimPrefix(line, setupFail))
			save()
		case strings.TrimSpace(line) != "":
			last = strings.TrimSpace(line)
		}
	}
	if req.System != "" {
		var env []string
		for k, v := range req.Env {
			env = append(env, k+"="+v)
		}
		failed := st.Failed
		for try := 1; ; try++ {
			st.Failed = failed
			code, err := e.Stream(Cmd{Name: "bash", Args: []string{"-s"}, Env: env}, req.System, onLine)
			if err == nil && code == 0 {
				break
			}
			if err != nil {
				last = err.Error()
			}
			e.logf("the system packages did not install (try %d): %s", try, last)
			if try == systemTries {
				st.Failed = append(st.Failed, "system")
				st.Error = clipText(last, 200)
				break
			}
			e.Sleep(time.Duration(try) * 10 * time.Second)
		}
	}
	if req.Tools != "" {
		// The user's own services need the user's service manager, and early in
		// the boot it was not there to be started.
		e.try("loginctl", "enable-linger", req.User)
		code, err := e.Stream(Cmd{Name: "sudo", Args: []string{"-u", req.User, "-H", "bash", "-lc", "exec bash -s"}}, req.Tools, onLine)
		if err != nil || code != 0 {
			if err != nil {
				last = err.Error()
			}
			st.Failed = append(st.Failed, "tools")
			st.Error = clipText(last, 200)
		}
	}
	now := e.Now().UTC()
	st.Finished, st.PID, st.Title = &now, 0, ""
	st.Phase = agentapi.SetupDone
	if len(st.Failed) > 0 {
		st.Phase = agentapi.SetupFailed
		e.logf("the install of the tools ended with failures: %s", strings.Join(st.Failed, ", "))
	} else if req.Tools != "" && e.volumeMounted() && e.exists(agentapi.StateDir) {
		if err := e.writeFile(toolsHashFile, []byte(req.Hash+"\n"), 0o600); err != nil {
			e.logf("could not write %s: %v", toolsHashFile, err)
		}
	}
	save()
	return nil
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
