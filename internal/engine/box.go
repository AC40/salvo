package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/plain"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
)

// DialSpec says which server to connect to.
type DialSpec struct {
	Kind    provider.Kind
	Machine string
	Server  *provider.Server
	// Builder is true for an image builder: a stock image, a login that may
	// not be root, and a host key that nobody pins.
	Builder bool
	// Pin makes a Builder keep its host key under Machine, so that the key
	// can be proven before a secret goes there.
	Pin bool
}

// Script is a shell script to run on a server.
type Script struct {
	Body string
	// User runs the script as that account, in a login shell, so that the
	// PATH of the user applies. Empty means root.
	User string
	Env  map[string]string
	// OnLine receives each line of output while the script runs.
	OnLine func(line string)
}

// Box is a server as the engine sees it: a place to run the agent and
// scripts. The real one works over SSH.
type Box interface {
	WaitReady(ctx context.Context, timeout time.Duration) error
	// Status asks the agent. It fails when the agent is not installed.
	Status(ctx context.Context) (*agentapi.Status, error)
	AgentVersion(ctx context.Context) string
	// InstallAgent puts the agent on the server. bin is gzip compressed.
	InstallAgent(ctx context.Context, bin []byte) error
	// BringAgent waits for a server that starts from the cloud's own image
	// and puts the agent there with the first login.
	BringAgent(ctx context.Context, bin []byte, timeout time.Duration) error
	// Bootstrap lets the agent on such a server make the machine. It returns
	// the machine's host key.
	Bootstrap(ctx context.Context) (hostKey string, err error)
	// StartSetup starts the install of tools on the server and returns.
	StartSetup(ctx context.Context, req agentapi.SetupRequest) error
	// SetDeadline makes a build server delete itself after a time.
	SetDeadline(ctx context.Context, arm agentapi.Arm, after time.Duration) error
	Arm(ctx context.Context, arm agentapi.Arm) error
	// HostProof returns the agent's proof of its host key, and the key that
	// this computer pinned (see hostproof.go).
	HostProof(ctx context.Context) (proof, pinned string, err error)
	// Stop makes the server ready for its delete: it writes the session
	// record, stops the services and unmounts the volume.
	Stop(ctx context.Context, reason string) error
	Keep(ctx context.Context, duration string) error
	Sessions(ctx context.Context) ([]agentapi.SessionRecord, error)
	Run(ctx context.Context, s Script) error
	Output(ctx context.Context, s Script) (string, error)
	// UserOutput runs a POSIX shell script as the given account, without
	// root and without a login shell, and returns what it prints.
	UserOutput(ctx context.Context, user, body string) (string, error)
	Upload(ctx context.Context, data []byte, path string, mode os.FileMode) error
	// Target is the SSH login, for commands that a person types into.
	Target() remote.Target
	Close()
}

// HostAlias is the name under which a machine's host key is pinned.
func HostAlias(machine string) string { return "salvo-" + machine }

func (e *Engine) dialDefault(d DialSpec) Box {
	if d.Kind == provider.Fake {
		return &fakeBox{e: e, spec: d}
	}
	t := remote.Target{Host: d.Server.PublicIP, Port: d.Server.SSHPort, KeyPath: config.KeyPath(), ControlDir: config.ControlDir()}
	if d.Kind == provider.Existing {
		// Salvo's own key opens the user's account. Root runs through sudo.
		t.User = d.Server.SSHUser
		t.KnownHosts = config.KnownHostsPath()
		t.HostKeyAlias = HostAlias(d.Machine)
		// `salvo add` pinned the key that it read over the user's own login.
		t.Pinned = true
		m := e.Cfg.Machines[d.Machine]
		return &sshBox{t: t, machine: d.Machine, light: IsExisting(m) && m.Existing.WatchOnly}
	}
	if d.Builder {
		t.User = d.Server.SSHUser
		if d.Pin {
			t.KnownHosts = config.KnownHostsPath()
			t.HostKeyAlias = HostAlias(d.Machine)
		}
	} else {
		t.User = "root"
		t.KnownHosts = config.KnownHostsPath()
		t.HostKeyAlias = HostAlias(d.Machine)
		// Once there is a key, ssh takes no other one, whatever happens to
		// the file in between.
		t.Pinned = remote.Pinned(t.KnownHosts, t.HostKeyAlias)
	}
	return &sshBox{t: t}
}

type sshBox struct {
	t remote.Target
	// light is true for a server without Salvo's agent (see light.go).
	light   bool
	machine string
}

func (b *sshBox) Target() remote.Target { return b.t }
func (b *sshBox) Close()                { b.t.Close() }

func (b *sshBox) WaitReady(ctx context.Context, timeout time.Duration) error {
	return b.t.WaitReady(ctx, timeout)
}

func (b *sshBox) Status(ctx context.Context) (*agentapi.Status, error) {
	if b.light {
		return b.lightStatus(ctx)
	}
	out, err := b.t.Output(ctx, agentapi.AgentPath+" status --json", remote.Opts{Root: true})
	if err != nil {
		return nil, err
	}
	var st agentapi.Status
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return nil, fmt.Errorf("the agent on the server gave an answer that Salvo cannot read: %w", err)
	}
	// JSON can hold control characters in another form. Take them out now.
	plain.Lines(&st)
	return &st, nil
}

func (b *sshBox) AgentVersion(ctx context.Context) string {
	out, err := b.t.Output(ctx, agentapi.AgentPath+" version 2>/dev/null || true", remote.Opts{Root: true})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (b *sshBox) InstallAgent(ctx context.Context, bin []byte) error {
	if err := b.t.UploadGzip(ctx, bin, agentapi.AgentPath, 0o755); err != nil {
		return err
	}
	// Restart the watch loop when it runs, so that the new program takes over.
	return b.t.Run(ctx, "systemctl is-active -q salvo-agent.service 2>/dev/null && systemctl restart salvo-agent.service || true", remote.Opts{Root: true})
}

func (b *sshBox) BringAgent(ctx context.Context, bin []byte, timeout time.Duration) error {
	_, err := b.t.WaitOutput(ctx, timeout, remote.UnpackCommand(agentapi.AgentPath, 0o755), bin)
	return err
}

func (b *sshBox) Bootstrap(ctx context.Context) (string, error) {
	out, err := b.t.Output(ctx, agentapi.AgentPath+" bootstrap", remote.Opts{Root: true})
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if key, ok := strings.CutPrefix(strings.TrimSpace(line), "hostkey "); ok {
			return key, nil
		}
	}
	return "", errors.New("the agent did not report the host key of the machine")
}

func (b *sshBox) StartSetup(ctx context.Context, req agentapi.SetupRequest) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return b.t.Run(ctx, agentapi.AgentPath+" setup", remote.Opts{Root: true, Stdin: bytes.NewReader(data)})
}

func (b *sshBox) SetDeadline(ctx context.Context, arm agentapi.Arm, after time.Duration) error {
	data, err := json.Marshal(arm)
	if err != nil {
		return err
	}
	return b.t.Run(ctx, agentapi.AgentPath+" deadline --after "+after.String(), remote.Opts{Root: true, Stdin: bytes.NewReader(data)})
}

// opened is what the first login to a machine finds out.
type opened struct {
	agentVersion string
	// status is nil when the agent did not answer; statusErr says why.
	status    *agentapi.Status
	statusErr error
	sessions  []agentapi.SessionRecord
	// armed is true when this login armed the server.
	armed bool
}

// opener is a Box that can do the first login in one command.
type opener interface {
	open(ctx context.Context, timeout time.Duration, arm *agentapi.Arm) (*opened, error)
}

// openBox waits for the server, arms it when arm is given and its volume is
// mounted, and reads its state.
func openBox(ctx context.Context, box Box, timeout time.Duration, arm *agentapi.Arm) (*opened, error) {
	if b, ok := box.(opener); ok {
		return b.open(ctx, timeout, arm)
	}
	if err := box.WaitReady(ctx, timeout); err != nil {
		return nil, err
	}
	at := &opened{agentVersion: box.AgentVersion(ctx)}
	at.status, at.statusErr = box.Status(ctx)
	if at.statusErr == nil && at.status.VolumeMounted && !at.status.Armed && arm != nil {
		if err := box.Arm(ctx, *arm); err != nil {
			return nil, err
		}
		at.status.Armed, at.armed = true, true
	}
	at.sessions, _ = box.Sessions(ctx)
	return at, nil
}

// openScript arms the server and prints everything a start wants to know.
// Each question of its own would cost another trip to the server and back.
// The Arm document comes on standard input, empty for none.
const openScript = `a=` + agentapi.AgentPath + `
if mountpoint -q /home && [ ! -e /etc/salvo/arm.json ]; then
  doc="$(cat)"
  if [ -n "$doc" ]; then printf '%s' "$doc" | $a arm >/dev/null || exit 3; echo "#salvo armed"; fi
fi
echo "#salvo version"; $a version 2>/dev/null
echo "#salvo status"; $a status --json 2>&1
echo "#salvo sessions"; $a sessions --json 2>/dev/null
true`

func (b *sshBox) open(ctx context.Context, timeout time.Duration, arm *agentapi.Arm) (*opened, error) {
	in := []byte{}
	if arm != nil {
		var err error
		if in, err = json.Marshal(arm); err != nil {
			return nil, err
		}
	}
	out, err := b.t.WaitOutput(ctx, timeout, openScript, in)
	if err != nil {
		return nil, err
	}
	return parseOpened(out), nil
}

func parseOpened(out string) *opened {
	part := map[string]string{}
	for _, block := range strings.Split("\n"+out, "\n#salvo ") {
		name, body, _ := strings.Cut(block, "\n")
		part[strings.TrimSpace(name)] = strings.TrimSpace(body)
	}
	at := &opened{agentVersion: part["version"]}
	_, at.armed = part["armed"]
	var st agentapi.Status
	if err := json.Unmarshal([]byte(part["status"]), &st); err != nil {
		at.statusErr = errors.New("the agent on the server gave no status: " + clipLine(part["status"]))
	} else {
		// JSON can hold control characters in another form. Take them out now.
		plain.Lines(&st)
		at.status = &st
	}
	_ = json.Unmarshal([]byte(part["sessions"]), &at.sessions)
	plain.Lines(at.sessions)
	return at
}

func clipLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if s == "" {
		return "no answer"
	}
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func (b *sshBox) Arm(ctx context.Context, arm agentapi.Arm) error {
	data, err := json.Marshal(arm)
	if err != nil {
		return err
	}
	return b.t.Run(ctx, agentapi.AgentPath+" arm", remote.Opts{Root: true, Stdin: bytes.NewReader(data)})
}

func (b *sshBox) HostProof(ctx context.Context) (string, string, error) {
	out, err := b.t.Output(ctx, agentapi.AgentPath+" host-proof", remote.Opts{Root: true})
	return strings.TrimSpace(out), pinnedHostKey(strings.TrimPrefix(b.t.HostKeyAlias, HostAlias(""))), err
}

func (b *sshBox) Stop(ctx context.Context, reason string) error {
	return b.t.Run(ctx, agentapi.AgentPath+" stop --no-delete --reason "+remote.Quote(reason), remote.Opts{Root: true})
}

func (b *sshBox) Keep(ctx context.Context, duration string) error {
	return b.t.Run(ctx, agentapi.AgentPath+" keep "+remote.Quote(duration), remote.Opts{Root: true})
}

func (b *sshBox) Sessions(ctx context.Context) ([]agentapi.SessionRecord, error) {
	out, err := b.t.Output(ctx, agentapi.AgentPath+" sessions --json", remote.Opts{Root: true})
	if err != nil {
		return nil, err
	}
	var recs []agentapi.SessionRecord
	if err := json.Unmarshal([]byte(out), &recs); err != nil {
		return nil, err
	}
	plain.Lines(recs)
	return recs, nil
}

func (b *sshBox) UserOutput(ctx context.Context, user, body string) (string, error) {
	cmd := "sh -s"
	if user != "" && user != b.t.User {
		cmd = "sudo -n -u " + remote.Quote(user) + " -H sh -s"
	}
	return b.t.Output(ctx, cmd, remote.Opts{Stdin: strings.NewReader(body)})
}

func (b *sshBox) Upload(ctx context.Context, data []byte, path string, mode os.FileMode) error {
	return b.t.Upload(ctx, bytes.NewReader(data), path, mode)
}

// scriptCommand builds the remote command and the full script text.
func scriptCommand(s Script) (cmd string, body string) {
	var sb strings.Builder
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sb.WriteString("export " + k + "=" + remote.Quote(s.Env[k]) + "\n")
	}
	sb.WriteString(s.Body)
	sb.WriteString("\n")
	if s.User != "" {
		// A login shell, so that ~/.profile and /etc/profile.d set the PATH.
		return "sudo -u " + remote.Quote(s.User) + " -H bash -lc 'exec bash -s'", sb.String()
	}
	return "bash -s", sb.String()
}

func (b *sshBox) Run(ctx context.Context, s Script) error {
	cmd, body := scriptCommand(s)
	if s.OnLine == nil {
		return b.t.Run(ctx, cmd, remote.Opts{Root: true, Stdin: strings.NewReader(body)})
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			s.OnLine(plain.Line(sc.Text()))
		}
		// A line that is too long ends the scanner. Keep reading, or the
		// command would wait for its output to be taken.
		_, _ = io.Copy(io.Discard, pr)
	}()
	// Standard error joins standard output on the server, so that the lines
	// keep their order.
	err := b.t.Run(ctx, "{ "+cmd+"; } 2>&1", remote.Opts{Root: true, Stdin: strings.NewReader(body), Stdout: pw})
	_ = pw.Close()
	<-done
	return err
}

func (b *sshBox) Output(ctx context.Context, s Script) (string, error) {
	cmd, body := scriptCommand(s)
	return b.t.Output(ctx, cmd, remote.Opts{Root: true, Stdin: strings.NewReader(body)})
}
