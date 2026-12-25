package agent

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/AC40/salvo/internal/agentapi"
)

const (
	unitDir     = "/etc/systemd/system"
	prepareUnit = "salvo-prepare.service"
	watchUnit   = "salvo-agent.service"
	friendlyBin = "/usr/local/bin/salvo"
	sshdConfig  = "/etc/ssh/sshd_config.d/01-salvo.conf"
	sudoersFile = "/etc/sudoers.d/90-salvo"
)

// The order of the boot, and why.
//
// On every cloud, cloud-init runs again on a server that starts from the
// Salvo image, because the server has a new instance ID. Its network stage
// (cloud-init.service) makes new SSH host keys in /etc/ssh and writes the
// keys of the cloud into the accounts it knows. On Azure it also makes the
// admin account (salvoadmin). That stage is ordered before
// network-online.target, and prepare is ordered after that target. So:
//
//  1. cloud-init makes its accounts and keys while /home is still a folder
//     on the server's own disk. The image holds the account with uid 1000
//     already, so a new account gets 1001 or higher and never 1000.
//  2. prepare renames the account with uid 1000, mounts the volume over
//     /home and puts the host key of the volume into /etc/ssh. The home
//     folder that cloud-init made for its admin account is now hidden below
//     the mount. Nobody needs it: on a Salvo image the CLI logs in as root,
//     and prepare opens root for the keys of the machine config.
//  3. Only then SSH, Tailscale, containerd, Docker and the user's own
//     services start.
//
// The guest agent of Google Cloud makes salvoadmin from the metadata at
// about the same time as prepare runs. It may run before or after the mount.
// Both work: its account never has uid 1000, and prepare tries again when
// the guest agent holds the lock on /etc/passwd.
//
// prepare is not ordered against ssh.socket or docker.socket. Sockets start
// early in the boot, and an order against them would be a loop. A connection
// that comes in early waits, because the services behind the sockets are
// ordered after prepare.
const prepareUnitText = `# Written by salvo-agent install. The next image build writes it again.
[Unit]
Description=Salvo: mount the volume as /home and set up the machine
Documentation=https://github.com/AC40/salvo
# After the network: prepare reads the machine config from the metadata
# service. After cloud-init: it makes host keys and accounts first, and
# prepare then puts the volume and the machine's own host key over them.
Wants=network-online.target
After=network-online.target cloud-init.service cloud-init-network.service
Before=ssh.service tailscaled.service containerd.service docker.service user@1000.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=` + agentapi.AgentPath + ` prepare
# A check or a grow of a large volume can take minutes.
TimeoutStartSec=30min

[Install]
WantedBy=multi-user.target
`

const watchUnitText = `# Written by salvo-agent install. The next image build writes it again.
[Unit]
Description=Salvo: watch for activity and delete the server when it is idle
Documentation=https://github.com/AC40/salvo
After=salvo-prepare.service
Requires=salvo-prepare.service
# A server that builds an image has no watch loop.
ConditionPathExists=!` + builderFile + `

[Service]
ExecStart=` + agentapi.AgentPath + ` watch
Restart=always
RestartSec=5
# The watch loop must outlive a server that runs out of memory. Without it
# the server never deletes itself.
OOMScoreAdjust=-900

[Install]
WantedBy=multi-user.target
`

// needsVolume is the drop-in for the services that write to the volume.
// They do not start without it, so nothing writes to the server's own disk
// by mistake. They also stay off on a server that builds an image, so that
// no state gets into the image.
const needsVolume = `# Written by salvo-agent install.
[Unit]
Requires=salvo-prepare.service
After=salvo-prepare.service
ConditionPathExists=!` + builderFile + `
`

// afterPrepare is the drop-in for SSH. SSH waits for prepare, so that the
// first connection sees the host key of the volume. It does not need
// prepare: when the volume is missing, root must still get in to look.
const afterPrepare = `# Written by salvo-agent install.
[Unit]
Wants=salvo-prepare.service
After=salvo-prepare.service
`

// sshdConfigText comes first in sshd_config.d, and sshd takes the first
// value it reads for each setting. So it wins over the files of cloud-init
// and of the cloud's own tools.
const sshdConfigText = `# Written by salvo-agent install.
# The host key on the volume is the same on every server of a machine. The
# key in /etc is the fallback for a boot without the volume.
HostKey ` + volumeSSHDir + `/` + hostKeyName + `
HostKey ` + etcSSHDir + `/` + hostKeyName + `
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
`

// sudoersText names the account by its number, because prepare renames the
// account at boot and the number stays.
const sudoersText = `# Written by salvo-agent install.
# The machine's user (always uid 1000) has sudo without a password.
#1000 ALL=(ALL:ALL) NOPASSWD:ALL
`

// Install writes the systemd units, the sshd config and the sudoers file, and
// turns the units on. The image recipe runs it once.
func (e *Env) Install() error {
	if err := e.installFiles(); err != nil {
		return err
	}
	if _, err := e.run("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemd did not read the new units: %v", err)
	}
	if _, err := e.run("systemctl", "enable", prepareUnit, watchUnit); err != nil {
		return fmt.Errorf("could not turn the units on: %v", err)
	}
	fmt.Fprintf(e.Stdout, "Installed %s.\n", strings.Join([]string{prepareUnit, watchUnit, sshdConfig, sudoersFile, friendlyBin}, ", "))
	return nil
}

// installFiles is Install without a word to systemd.
func (e *Env) installFiles() error {
	if !e.isRoot() {
		return errors.New("install must run as root")
	}
	files := []struct {
		path string
		text string
		mode os.FileMode
	}{
		{unitDir + "/" + prepareUnit, prepareUnitText, 0o644},
		{unitDir + "/" + watchUnit, watchUnitText, 0o644},
		{sshdConfig, sshdConfigText, 0o644},
	}
	for _, unit := range []string{"tailscaled.service", "containerd.service", "docker.service", "user@1000.service"} {
		files = append(files, struct {
			path string
			text string
			mode os.FileMode
		}{unitDir + "/" + unit + ".d/10-salvo.conf", needsVolume, 0o644})
	}
	files = append(files, struct {
		path string
		text string
		mode os.FileMode
	}{unitDir + "/ssh.service.d/10-salvo.conf", afterPrepare, 0o644})
	for _, f := range files {
		if err := e.writeFile(f.path, []byte(f.text), f.mode); err != nil {
			return fmt.Errorf("could not write %s: %v", f.path, err)
		}
	}

	// A broken sudoers file locks everybody out of sudo, so check it first.
	tmp := sudoersFile + ".new"
	if err := e.writeFile(tmp, []byte(sudoersText), 0o440); err != nil {
		return fmt.Errorf("could not write %s: %v", sudoersFile, err)
	}
	if _, err := e.run("visudo", "-cf", e.P(tmp)); err != nil {
		os.Remove(e.P(tmp))
		return fmt.Errorf("the sudoers file did not pass the check of visudo: %v", err)
	}
	if err := os.Rename(e.P(tmp), e.P(sudoersFile)); err != nil {
		return err
	}

	if err := e.mkdir(agentapi.ConfigDir, 0o755); err != nil {
		return err
	}
	for _, d := range []string{"/var/lib/tailscale", "/var/lib/docker", "/var/lib/containerd", agentapi.ScratchDir} {
		if err := os.MkdirAll(e.P(d), 0o755); err != nil {
			return err
		}
	}

	// `salvo keep 2h` for people and coding agents on the server.
	link := e.P(friendlyBin)
	if cur, err := os.Readlink(link); err != nil || cur != agentapi.AgentPath {
		os.Remove(link)
		if err := os.MkdirAll(e.P(dirOf(friendlyBin)), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(agentapi.AgentPath, link); err != nil {
			return fmt.Errorf("could not make the link %s: %v", friendlyBin, err)
		}
	}

	// The user's own services start at boot, without a login.
	for _, a := range e.accounts() {
		if a.UID == UserID {
			if err := os.MkdirAll(e.P("/var/lib/systemd/linger"), 0o755); err == nil {
				_ = os.WriteFile(e.P("/var/lib/systemd/linger/"+a.Name), nil, 0o644)
			}
		}
	}

	return nil
}
