package agent

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/AC40/salvo/internal/agentapi"
)

// Bootstrap turns a server that started from the cloud's own Ubuntu image
// into a Salvo machine: the units, the volume as /home, the account and the
// machine's own host key. The CLI runs it over SSH, often while the server
// still boots, so it does not go through the units: they wait for the end of
// cloud-init, and the user waits too.
//
// The last line of its output is the machine's host key, for the CLI to pin.
func (e *Env) Bootstrap() error {
	if !e.isRoot() {
		return errors.New("bootstrap must run as root")
	}
	if err := e.installFiles(); err != nil {
		return err
	}
	if err := e.Prepare(); err != nil {
		return err
	}
	// sshd of the boot hook listens with the server's own host key. A reload
	// makes it read the sshd config and the host key of the machine. The
	// connections that are open stay open.
	if pid, err := strconv.Atoi(e.readTrim(earlySSHPid)); err == nil && pid > 1 {
		if _, err := e.run("kill", "-HUP", strconv.Itoa(pid)); err != nil {
			return fmt.Errorf("sshd did not take the machine's host key: %v", err)
		}
	} else {
		e.try("systemctl", "reload-or-restart", "--no-block", "ssh.service")
	}
	// Until the boot is over, this file keeps everybody but root out. The home
	// folder is there now, so the user can come in.
	os.Remove(e.P("/run/nologin"))
	// systemd needs a second to read the new units, more while it still
	// boots. Nothing that the user waits for needs them.
	if _, err := e.run("systemd-run", "--quiet", "--collect", "--no-block", "--unit", "salvo-units", "--description", "Salvo: turn the units on",
		"sh", "-c", "systemctl daemon-reload && systemctl enable "+prepareUnit+" "+watchUnit+" && systemctl start "+prepareUnit+" "+watchUnit); err != nil {
		return fmt.Errorf("the units of the agent did not start: %v", err)
	}
	pub := strings.Fields(e.readTrim(volumeSSHDir + "/" + hostKeyName + ".pub"))
	if len(pub) < 2 {
		return errors.New("the machine has no SSH host key")
	}
	fmt.Fprintf(e.Stdout, "hostkey %s %s\n", pub[0], pub[1])
	return nil
}

var (
	ipv6RE    = regexp.MustCompile(`(?m)^\s*(?:-\s+)?address:\s*'?"?([0-9a-fA-F:]*:[0-9a-fA-F:]*/[0-9]{1,3})`)
	rootDevRE = regexp.MustCompile(`^(/dev/[sv]d[a-z])([0-9]+)$`)
)

// finishLeanBoot does what cloud-init does on other images and what nobody
// waits for: the IPv6 address and the size of the system disk. The watch loop
// calls it once at its start.
func (e *Env) finishLeanBoot() {
	if !e.exists(leanFile) {
		return
	}
	// The image comes from a server with a small disk.
	if d := rootDevRE.FindStringSubmatch(e.rootDevice()); d != nil {
		// growpart ends with status 1 when there is nothing to grow.
		if _, err := e.run("growpart", d[1], d[2]); err == nil {
			if _, err := e.run("resize2fs", d[0]); err != nil {
				e.logf("could not grow the system disk: %v", err)
			}
		}
	}
	// Hetzner gives the IPv4 address by DHCP, and the IPv6 address only in the
	// metadata. Its router is always fe80::1.
	if e.detectCloud() != cloudHetzner {
		return
	}
	doc, err := e.metadataText(metadataIP+"/hetzner/v1/metadata", [2]string{})
	if err != nil {
		e.logf("could not read the IPv6 address of this server: %v", err)
		return
	}
	addr := ipv6RE.FindStringSubmatch(doc)
	dev := ""
	out, _ := e.run("ip", "-4", "route", "show", "default")
	if f := strings.Fields(out); len(f) > 4 {
		for i, w := range f[:len(f)-1] {
			if w == "dev" {
				dev = f[i+1]
				break
			}
		}
	}
	if addr == nil || dev == "" {
		return
	}
	if _, err := e.run("ip", "-6", "addr", "replace", addr[1], "dev", dev); err != nil {
		e.logf("could not set the IPv6 address: %v", err)
		return
	}
	e.try("ip", "-6", "route", "replace", "default", "via", "fe80::1", "dev", dev)
}

// rootDevice is the partition of the system disk, for example /dev/sda1. After
// a boot without an initial RAM disk, the kernel lists it as /dev/root. Its
// number leads to the real name.
func (e *Env) rootDevice() string {
	info, _ := os.ReadFile(e.P("/proc/self/mountinfo"))
	for _, line := range strings.Split(string(info), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[4] != "/" {
			continue
		}
		for _, l := range strings.Split(e.readTrim("/sys/dev/block/"+f[2]+"/uevent"), "\n") {
			if name, ok := strings.CutPrefix(l, "DEVNAME="); ok {
				return "/dev/" + name
			}
		}
	}
	return ""
}

// machineProvider is the cloud of this server, also on a build server, which
// has no machine config.
func (e *Env) machineProvider() *agentapi.Machine {
	if m, err := e.loadMachine(); err == nil && m.Provider != "" {
		return m
	}
	return &agentapi.Machine{Provider: e.detectCloud(), Role: agentapi.RoleBuilder}
}
