package engine

import (
	"context"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/image"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/skill"
	"github.com/AC40/salvo/internal/tools"
)

// The tools of a machine install on the server on their own, after the user
// can work already (see internal/agent/setup.go). This file starts that
// install, watches it and remembers how it ended.

// machineSkill is the user script that tells coding agents on the machine how
// a Salvo machine behaves: what stays, what keeps it up.
func machineSkill() string {
	return `for d in "$HOME/.claude/skills/salvo-machine" "$HOME/.codex/skills/salvo-machine"; do
  mkdir -p "$d" && cat > "$d/SKILL.md" <<'SALVO_SKILL_EOF'
` + string(skill.Machine) + `
SALVO_SKILL_EOF
done
`
}

// RememberTools keeps the answer of a check of the tools.
func RememberTools(name string, state []agentapi.Tool) {
	if len(state) == 0 {
		return
	}
	UpdateState(name, func(l *LocalState) {
		l.Tools = state
		if l.Status != nil {
			l.Status.Tools = state
		}
	})
}

// updateAgent replaces the agent on a server that runs. The old one works
// too, so a failure is only a warning.
func (e *Engine) updateAgent(ctx context.Context, box Box, name, arch, have string) {
	_ = e.step(name, "agent", "Updating the agent on the server|Updated the agent on the server", func(s *Step) error {
		bin, err := e.AgentBinary(arch)
		if err == nil {
			err = box.InstallAgent(ctx, bin)
		}
		if err != nil {
			s.Skip("the old one stays for now: %v", err)
			return nil
		}
		s.Detail("%s → %s", orDash(have), e.AgentVersion)
		return nil
	})
}

// startTools hands the install of the tools to the server.
func (e *Engine) startTools(ctx context.Context, box Box, name string, m *config.Machine, status *agentapi.Status, hash string, res *UpResult) {
	if s := status.Setup; s != nil && s.Phase == agentapi.SetupRunning && s.Hash == hash {
		// An earlier command started it.
		res.ToolsInstalling = true
		return
	}
	req := agentapi.SetupRequest{Hash: hash, User: m.User, Tools: tools.InstallScript(ToolIDs(m)) + machineSkill()}
	if status.Bare {
		req.System = image.LiveScript(tools.SystemScript())
		req.Env = map[string]string{"SALVO_EXTRA_PACKAGES": strings.Join(e.Cfg.Settings.Packages, " ")}
	}
	e.handOver(ctx, box, name, req, len(ToolIDs(m)), res)
}

func (e *Engine) handOver(ctx context.Context, box Box, name string, req agentapi.SetupRequest, count int, res *UpResult) {
	UpdateState(name, func(st *LocalState) { st.ToolsReady, st.ToolsHash = false, req.Hash })
	_ = e.step(name, "tools", "Starting the install of your tools|Your tools install on the server now", func(s *Step) error {
		if err := box.StartSetup(ctx, req); err != nil {
			s.Skip("it did not start: %v. Try again: salvo tools %s --install", err, name)
			return nil
		}
		res.ToolsInstalling = true
		s.Detail("%d tools, behind your work", count)
		return nil
	})
}

// expectedLogins are the tools that will wait for a login after an install:
// all with a login, but for those that were logged in at the last check.
func expectedLogins(ids []string, known []agentapi.Tool) []string {
	done := map[string]bool{}
	for _, t := range known {
		done[t.ID] = t.LoggedIn != nil && *t.LoggedIn
	}
	var out []string
	for _, id := range ids {
		if t, ok := tools.Get(id); ok && t.Login != "" && !done[id] {
			out = append(out, id)
		}
	}
	return out
}

// noteSetup remembers the end of an install. It returns true when the tools
// got ready since the last look, here or for another computer.
func (e *Engine) noteSetup(name string, m *config.Machine, st *agentapi.Status) bool {
	if st == nil || st.Bare {
		return false
	}
	want := tools.HashOf(ToolIDs(m))
	done := st.ToolsHash == want || (st.Setup != nil && st.Setup.Phase == agentapi.SetupDone && st.Setup.Hash == want)
	if local := LoadState(name); !done || (local.ToolsReady && local.ToolsHash == want) {
		return false
	}
	UpdateState(name, func(l *LocalState) { l.ToolsReady, l.ToolsHash = true, want })
	return true
}

// setupPoll is the time between two looks at an install. Tests shorten it.
var setupPoll = 1500 * time.Millisecond

// WaitTools follows the install of the tools until it is over and shows its
// parts as the step "tools". It returns at once when none runs. The install
// goes on when the wait is stopped.
func (e *Engine) WaitTools(ctx context.Context, name string) error {
	m, acc, p, err := e.Machine(name)
	if err != nil {
		return err
	}
	if IsExisting(m) && m.Existing.WatchOnly {
		return nil
	}
	srv, err := p.GetServer(ctx, provider.ServerName(name), m.Location)
	if err != nil {
		return err
	}
	box := e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv})
	defer box.Close()
	st, err := box.Status(ctx)
	if err != nil {
		return err
	}
	e.noteSetup(name, m, st)
	if st.Setup == nil || st.Setup.Phase == agentapi.SetupDone {
		return nil
	}
	if err := e.step(name, "tools", "Installing your tools|Installed your tools", func(s *Step) error {
		title, misses := "", 0
		for st.Setup != nil && st.Setup.Phase == agentapi.SetupRunning {
			if st.Setup.Title != title {
				title = st.Setup.Title
				s.Retitle("Installing your tools: %s", title)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(setupPoll):
			}
			next, err := box.Status(ctx)
			if err != nil {
				// A short gap in the network is normal.
				if misses++; misses > 20 {
					return err
				}
				continue
			}
			st, misses = next, 0
		}
		return nil
	}); err != nil {
		return err
	}
	e.noteSetup(name, m, st)
	if st.Setup != nil && st.Setup.Phase == agentapi.SetupFailed {
		what := "The install of the tools was cut off."
		if len(st.Setup.Failed) > 0 {
			what = "These tools did not install: " + strings.Join(st.Setup.Failed, ", ") + "."
		}
		if st.Setup.Error != "" && len(st.Setup.Failed) > 0 {
			what += " The last line was: " + st.Setup.Error
		}
		e.warn(name, "Try again: salvo tools "+name+" --install", "%s", what)
	}
	return nil
}

// InstallTools installs the tools of a machine again and waits for the end.
func (e *Engine) InstallTools(ctx context.Context, name string) error {
	UpdateState(name, func(st *LocalState) { st.ToolsReady = false })
	if _, err := e.Up(ctx, name, UpOptions{ReadyOnly: true, reinstall: true}); err != nil {
		return err
	}
	return e.WaitTools(ctx, name)
}
