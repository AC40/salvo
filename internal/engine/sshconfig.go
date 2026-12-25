package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
)

const includeMarker = "# Salvo: makes `ssh <machine>` work for your Salvo machines."

// sshHost is the name of a machine in the SSH config. A machine named like a
// host that the user's SSH config knows already would shadow it, so every
// machine also has the name with the "salvo-" prefix.
func sshHosts(name string) string { return name + " salvo-" + name }

// WriteSSHConfig writes Salvo's SSH config: one Host block per machine.
//
// The block does not hold an address. It runs `salvo proxy <machine>`, which
// finds the server, starts the machine when it is off, and then passes the
// connection through. So `ssh dev`, `scp`, `rsync` and editors with remote
// support work at any time, and they wake the machine.
func WriteSSHConfig(cfg *config.Config) error {
	self, err := os.Executable()
	if err != nil {
		self = "salvo"
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	var sb strings.Builder
	sb.WriteString("# Written by Salvo. Do not edit: `salvo` writes this file again.\n")
	for _, name := range cfg.MachineNames() {
		m := *cfg.Machines[name]
		m.Defaults()
		if x := m.Existing; x != nil {
			// A server of the user's own: no proxy, because there is nothing
			// to start. Only the salvo- name, so that the user's own entry
			// for the server stays as it is.
			port := x.Port
			if port == 0 {
				port = 22
			}
			fmt.Fprintf(&sb, `
Host salvo-%s
    HostName %s
    Port %d
    User %s
    HostKeyAlias %s
    UserKnownHostsFile %s
    StrictHostKeyChecking yes
    IdentityFile %s
    IdentitiesOnly yes
    ServerAliveInterval 15
    ServerAliveCountMax 4
`, name, x.Address, port, m.User, HostAlias(name), quoteSSH(config.KnownHostsPath()), quoteSSH(config.KeyPath()))
			continue
		}
		fmt.Fprintf(&sb, `
Host %s
    User %s
    HostKeyAlias %s
    UserKnownHostsFile %s
    StrictHostKeyChecking accept-new
    IdentityFile %s
    IdentitiesOnly yes
    ProxyCommand %s proxy %s
    ServerAliveInterval 15
    ServerAliveCountMax 4
`, sshHosts(name), m.User, HostAlias(name), quoteSSH(config.KnownHostsPath()), quoteSSH(config.KeyPath()), quoteSSH(self), name)
	}
	return flock.WriteFile(config.SSHConfigPath(), []byte(sb.String()), 0o600)
}

func quoteSSH(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

func userSSHConfig() string {
	// The demo and the tests point this at a file of their own.
	if p := os.Getenv("SALVO_USER_SSH_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh", "config")
}

// SSHIncluded reports whether the user's SSH config includes Salvo's.
func SSHIncluded() bool {
	data, err := os.ReadFile(userSSHConfig())
	if err != nil {
		return false
	}
	return strings.Contains(string(data), config.SSHConfigPath())
}

// IncludeSSH adds one Include line at the top of the user's SSH config, so
// that `ssh <machine>` works. It changes nothing else in the file.
func IncludeSSH() error {
	if SSHIncluded() {
		return nil
	}
	path := userSSHConfig()
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Include must come before the first Host block to apply to all hosts.
	head := includeMarker + "\nInclude " + quoteSSH(config.SSHConfigPath()) + "\n\n"
	return replaceUserConfig(path, append([]byte(head), old...))
}

// replaceUserConfig writes the user's SSH config in one step. The file can be
// a link into a folder of dotfiles: then the file behind it changes, and the
// link stays. The mode stays too.
func replaceUserConfig(path string, data []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	return flock.WriteFile(path, data, mode)
}

// ExcludeSSH removes the Include line again.
func ExcludeSSH() error {
	path := userSSHConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line == includeMarker || (strings.HasPrefix(strings.TrimSpace(line), "Include ") && strings.Contains(line, config.SSHConfigPath())) {
			continue
		}
		out = append(out, line)
	}
	if len(out) == strings.Count(string(data), "\n")+1 {
		return nil // Salvo is not in it
	}
	return replaceUserConfig(path, []byte(strings.TrimLeft(strings.Join(out, "\n"), "\n")))
}
