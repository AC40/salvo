package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/AC40/salvo/internal/agentapi"
)

// A server that Salvo did not make.
//
// The user adds a server they already have, for example a long-lived cloud
// server, so that it shows up next to their Salvo machines with the same
// view of load, agents and logins. On such a server the agent is a guest:
//
//   - It runs the watch loop only. There is no prepare unit, no volume, no
//     account rename, no sshd or sudoers file.
//   - It never stops the server and never deletes it. `salvo down` refuses.
//   - `salvo-agent detach` takes everything away again.
//
// The CLI sends the machine config once, on standard input of `attach`.
// It is kept in /etc/salvo/machine.json, which survives a reboot.

// existingWatchUnitText is the watch loop of an existing server. Unlike the
// unit of a Salvo server it needs no prepare: nothing mounts here.
const existingWatchUnitText = `# Written by salvo-agent attach. ` + "`salvo-agent detach`" + ` removes it.
[Unit]
Description=Salvo: watch load, agents and logins on this server (it never stops it)
Documentation=https://github.com/AC40/salvo
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=` + agentapi.AgentPath + ` watch
Restart=always
RestartSec=5
Nice=10

[Install]
WantedBy=multi-user.target
`

// existingUserRE is looser than the rule for Salvo's own accounts: an
// existing server can have names with dots, such as first.last.
var existingUserRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// account returns the account with the given name.
func (e *Env) account(name string) (account, bool) {
	for _, a := range e.accounts() {
		if a.Name == name {
			return a, true
		}
	}
	return account{}, false
}

// machineGID is the group that may write holds and the keep time: the
// group of the machine's user.
func (e *Env) machineGID() int {
	if m, err := e.loadMachine(); err == nil && m.Existing() {
		if a, ok := e.account(m.User); ok {
			return a.GID
		}
	}
	return UserID
}

// makeExistingRunDirs makes /run/salvo and gives its two shared folders to
// the user.
func (e *Env) makeExistingRunDirs(m *agentapi.Machine) {
	if err := e.makeRunDirs(); err != nil {
		e.logf("could not make %s: %v", agentapi.RunDir, err)
		return
	}
	a, ok := e.account(m.User)
	if !ok {
		return
	}
	// The folders belong to the user and not to a group: on a server that
	// Salvo did not make, other people can be in the user's group.
	for _, d := range []string{agentapi.HoldsDir, filepath.Dir(runKeepFile)} {
		_ = e.mkdir(d, 0o755)
		if err := e.Chown(e.P(d), a.UID, a.GID); err != nil {
			e.logf("could not open %s for the user: %v", d, err)
		}
	}
}

// Attach makes this server a watched machine. It reads the machine config
// from r. It is safe to run again, for example with a new tool list.
func (e *Env) Attach(r io.Reader) error {
	if !e.isRoot() {
		return errors.New("attach must run as root")
	}
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return err
	}
	var m agentapi.Machine
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("the machine config is not valid JSON: %v", err)
	}
	if m.Role != agentapi.RoleExisting {
		return fmt.Errorf("attach is for a server that Salvo did not make, but the config has the role %q", m.Role)
	}
	if !validHostName(m.Name) {
		return fmt.Errorf("the machine name %q is not a legal host name", m.Name)
	}
	if !existingUserRE.MatchString(m.User) {
		return fmt.Errorf("the user name %q is not an account Salvo can watch", m.User)
	}
	a, ok := e.account(m.User)
	if !ok {
		return fmt.Errorf("this server has no account named %s", m.User)
	}
	if m.Home == "" {
		m.Home = a.Home
	}
	// A server that Salvo made has its own config. Attach must not turn it
	// into a guest: its agent would stop deleting it.
	if old, err := e.loadMachine(); err == nil && !old.Existing() {
		return fmt.Errorf("this server is a Salvo machine (%s). Salvo manages it already", old.Name)
	}
	m.AuthorizedKeys = nil
	m.Idle = agentapi.IdlePolicy{Never: true}

	if err := e.mkdir(agentapi.ConfigDir, 0o755); err != nil {
		return err
	}
	if err := e.writeJSON(agentapi.MachineFile, &m, 0o644); err != nil {
		return fmt.Errorf("could not write %s: %v", agentapi.MachineFile, err)
	}
	if err := e.writeFile(unitDir+"/"+watchUnit, []byte(existingWatchUnitText), 0o644); err != nil {
		return fmt.Errorf("could not write the watch unit: %v", err)
	}
	e.makeExistingRunDirs(&m)

	// `salvo status` and `salvo keep` for people on the server. A program
	// of that name that is not the agent stays.
	link := e.P(friendlyBin)
	if cur, err := os.Readlink(link); err == nil && cur == agentapi.AgentPath {
		// ours already
	} else if _, err := os.Lstat(link); errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink(agentapi.AgentPath, link); err != nil {
			e.logf("could not make the link %s: %v", friendlyBin, err)
		}
	}

	// The user's own services (Rex, T3 Code) start at boot, without a login.
	if err := os.MkdirAll(e.P("/var/lib/systemd/linger"), 0o755); err == nil && !e.exists("/var/lib/systemd/linger/"+m.User) {
		e.try("loginctl", "enable-linger", m.User)
	}

	if _, err := e.run("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemd did not read the new unit: %v", err)
	}
	if _, err := e.run("systemctl", "enable", watchUnit); err != nil {
		return fmt.Errorf("could not turn the watch unit on: %v", err)
	}
	// A restart, so that a new config or a new agent takes over at once.
	if _, err := e.run("systemctl", "restart", watchUnit); err != nil {
		return fmt.Errorf("the watch unit did not start: %v", err)
	}
	fmt.Fprintf(e.Stdout, "Attached %s. Salvo watches this server and never stops it.\n", m.Name)
	return nil
}

// Detach takes the agent off a server that Salvo did not make, with the
// program itself. Linux lets a running program delete its own file.
func (e *Env) Detach() error {
	if !e.isRoot() {
		return errors.New("detach must run as root")
	}
	m, err := e.loadMachine()
	if err == nil && !m.Existing() {
		return fmt.Errorf("this server is a Salvo machine (%s). Remove it on your computer with `salvo rm %s`", m.Name, m.Name)
	}
	e.try("systemctl", "disable", "--now", watchUnit)
	for _, f := range []string{unitDir + "/" + watchUnit, agentapi.MachineFile, armFile} {
		if err := os.Remove(e.P(f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("could not remove %s: %v", f, err)
		}
	}
	_ = os.Remove(e.P(agentapi.ConfigDir))
	_ = os.RemoveAll(e.P(agentapi.RunDir))
	e.try("systemctl", "daemon-reload")
	if cur, err := os.Readlink(e.P(friendlyBin)); err == nil && cur == agentapi.AgentPath {
		_ = os.Remove(e.P(friendlyBin))
	}
	_ = os.Remove(e.P(agentapi.AgentPath))
	fmt.Fprintln(e.Stdout, "Detached. The tools that Salvo installed stay on this server.")
	return nil
}

// refuseStopExisting is the answer of `stop` on a server that Salvo did not make.
func (e *Env) refuseStopExisting() error {
	m, err := e.loadMachine()
	if err != nil || !m.Existing() {
		return nil
	}
	return fmt.Errorf("Salvo did not make %s, so it never stops it. Stop it in the console of its cloud", strings.TrimSpace(m.Name))
}
