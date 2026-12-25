package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// volumeWait is how long prepare waits for the volume to show up. A cloud
// can attach the disk some seconds after the server started.
const volumeWait = 90 * time.Second

// Prepare runs at each boot, before SSH, Tailscale, Docker and the user's
// services. It is safe to run again.
func (e *Env) Prepare() error {
	if !e.isRoot() {
		return errors.New("prepare must run as root")
	}
	err := e.prepare()
	if err != nil {
		// `status` shows this line as a problem.
		_ = e.writeFile(prepareFile, []byte(err.Error()+"\n"), 0o644)
		return err
	}
	os.Remove(e.P(prepareFile))
	return nil
}

func (e *Env) prepare() error {
	if err := e.makeRunDirs(); err != nil {
		return fmt.Errorf("could not make %s: %v", agentapi.RunDir, err)
	}

	m, err := e.fetchMachine()
	if err != nil {
		old, oerr := e.loadMachine()
		if oerr != nil {
			return fmt.Errorf("could not read the machine config: %v. This server was not made by Salvo, or its user data is missing", err)
		}
		e.logf("could not read the machine config (%v). Going on with the one from the last boot", err)
		m = old
	} else {
		if err := e.mkdir(agentapi.ConfigDir, 0o755); err != nil {
			return err
		}
		m.HostProof = "" // see PrintHostProof
		if err := e.writeJSON(agentapi.MachineFile, m, 0o644); err != nil {
			return fmt.Errorf("could not write %s: %v", agentapi.MachineFile, err)
		}
	}

	// Root comes first. When a later step fails, the CLI can still log in
	// and look at the server.
	if err := e.installKeys("/root", 0, 0, m.AuthorizedKeys); err != nil {
		e.logf("could not write the keys of root: %v", err)
	}
	// A server without a host key in /etc has no SSH at all when the volume is
	// missing. cloud-init makes one on a new server; this is the fallback.
	// sshd reads this one key only (see sshdConfigText), so no other is made:
	// an RSA key takes up to a second.
	if key := etcSSHDir + "/" + hostKeyName; !e.exists(key) {
		e.try("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key)
	}

	if m.Role == "builder" {
		// A builder makes an image. It has no volume and no user, and
		// nothing may write state to its disk. The marker keeps Tailscale,
		// Docker and the watch loop off (see the units in install.go).
		if err := e.writeFile(builderFile, []byte("1\n"), 0o644); err != nil {
			return err
		}
		e.writeBooted()
		e.logf("this server is a builder. Opened root for %d key(s). Nothing else to do", len(m.AuthorizedKeys))
		return nil
	}
	os.Remove(e.P(builderFile))
	e.guardMetadata(m)

	e.setTimezone(m.Timezone)
	if err := e.ensureUser(m.User); err != nil {
		return err
	}
	e.setRunDirOwner()

	if err := e.mountVolume(m); err != nil {
		return err
	}
	if err := e.prepareState(m); err != nil {
		return err
	}
	if err := e.prepareHome(m); err != nil {
		return err
	}
	e.setHostname(m.Name)
	e.setLinger(m.User)
	e.restoreKeep()
	e.writeBooted()
	return nil
}

// makeRunDirs makes /run/salvo. The folder is on a memory disk, so it is
// empty after each boot.
func (e *Env) makeRunDirs() error {
	if err := e.mkdir(agentapi.RunDir, 0o755); err != nil {
		return err
	}
	for _, d := range []string{agentapi.HoldsDir, filepath.Dir(runKeepFile)} {
		if err := e.mkdir(d, 0o775|os.ModeSetgid); err != nil {
			return err
		}
	}
	return nil
}

// setRunDirOwner lets the machine's user write holds and the keep time
// without sudo. Only these two folders are open. The rest of /run/salvo
// belongs to root.
func (e *Env) setRunDirOwner() {
	for _, d := range []string{agentapi.HoldsDir, filepath.Dir(runKeepFile)} {
		if err := e.Chown(e.P(d), 0, UserID); err != nil {
			e.logf("could not open %s for the user: %v", d, err)
		}
	}
}

func (e *Env) writeBooted() {
	if e.exists(bootedFile) {
		return
	}
	_ = e.writeFile(bootedFile, []byte(strconv.FormatInt(e.Now().Unix(), 10)+"\n"), 0o644)
}

// mountEntry is one line of /proc/mounts.
type mountEntry struct {
	Device string
	Point  string
	Type   string
}

func (e *Env) mounts() []mountEntry {
	b, err := os.ReadFile(e.P("/proc/mounts"))
	if err != nil {
		return nil
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out []mountEntry
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		out = append(out, mountEntry{Device: unescape.Replace(f[0]), Point: unescape.Replace(f[1]), Type: f[2]})
	}
	return out
}

// isMounted reports whether something is mounted at exactly this path.
func (e *Env) isMounted(point string) bool {
	for _, m := range e.mounts() {
		if m.Point == point {
			return true
		}
	}
	return false
}

// volumeMounted reports whether /home is the volume.
func (e *Env) volumeMounted() bool { return e.isMounted(homeDir) }

// findVolume waits for the volume and returns its device path.
func (e *Env) findVolume(m *agentapi.Machine) string {
	candidates := append([]string{}, m.VolumeDevices...)
	candidates = append(candidates, "/dev/disk/by-label/"+agentapi.VolumeLabel)
	deadline := e.Now().Add(volumeWait)
	for {
		for _, c := range candidates {
			if c != "" && e.IsBlockDevice(e.P(c)) {
				return c
			}
		}
		if !e.Now().Before(deadline) {
			return ""
		}
		e.Sleep(100 * time.Millisecond)
	}
}

// probe is what blkid knows about a device.
type probe struct {
	// Empty is true when the device has no signature at all: no file
	// system, no partition table, nothing that blkid knows.
	Empty  bool
	FSType string
	PTType string
	Label  string
}

// parseBlkid reads the answer of `blkid -p -o export`. Exit status 2 means
// that blkid found nothing.
func parseBlkid(code int, stdout string) (probe, error) {
	var p probe
	tags := 0
	for _, line := range strings.Split(stdout, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "TYPE":
			p.FSType = v
		case "PTTYPE":
			p.PTType = v
		case "LABEL":
			p.Label = v
		case "DEVNAME":
			continue
		}
		tags++
	}
	switch {
	case code == 0:
		return p, nil
	case code == 2 && tags == 0:
		p.Empty = true
		return p, nil
	case code == 2:
		return p, nil
	}
	return p, fmt.Errorf("blkid ended with status %d", code)
}

func (e *Env) probeDevice(dev string) (probe, error) {
	res, err := e.Runner.Run(context.Background(), Cmd{Name: "blkid", Args: []string{"-p", "-o", "export", dev}})
	if err != nil {
		return probe{}, err
	}
	return parseBlkid(res.Code, res.Stdout)
}

// startIsZero reports whether the first 2 MiB of a device hold only zeros,
// as a new cloud disk does. It is the second check before a format: blkid
// does not know every format in the world.
func (e *Env) startIsZero(dev string) (bool, error) {
	f, err := os.Open(e.P(dev))
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	for read := 0; read < 2<<20; {
		n, err := f.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return false, nil
			}
		}
		read += n
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// mountVolume finds the volume, formats it when it is new, and mounts it as
// /home.
func (e *Env) mountVolume(m *agentapi.Machine) error {
	if e.volumeMounted() {
		return nil
	}
	dev := e.findVolume(m)
	if dev == "" {
		return fmt.Errorf("no volume is attached to this server (waited %d seconds). Tailscale, Docker and the user's services stay off, so that nothing writes to the server's own disk. Run `salvo down %s` and `salvo up %s` on your computer", int(volumeWait.Seconds()), m.Name, m.Name)
	}
	p, err := e.probeDevice(dev)
	if err != nil {
		return fmt.Errorf("could not look at the volume %s: %v. Salvo did not touch it", dev, err)
	}
	isNew := false
	if p.Empty {
		zero, zerr := e.startIsZero(dev)
		if zerr != nil {
			return fmt.Errorf("could not read the volume %s: %v. Salvo did not touch it", dev, zerr)
		}
		if !zero {
			return fmt.Errorf("the volume %s holds data in a format that this server does not know. Salvo never formats a disk that is not empty. Attach an empty volume, or wipe this one yourself", dev)
		}
		e.logf("the volume %s is empty. Formatting it as ext4 with the label %s", dev, agentapi.VolumeLabel)
		if _, err := e.runCmd(Cmd{
			Name: "mkfs.ext4",
			// nodiscard: a new disk has nothing to discard, and on some
			// clouds the discard of a large disk takes minutes.
			Args:    []string{"-q", "-L", agentapi.VolumeLabel, "-m", "1", "-E", "nodiscard", dev},
			Timeout: 10 * time.Minute,
		}); err != nil {
			return fmt.Errorf("could not format the volume %s: %v", dev, err)
		}
		isNew = true
		p = probe{FSType: "ext4", Label: agentapi.VolumeLabel}
	}
	if p.FSType == "" {
		return fmt.Errorf("the volume %s has a partition table (%s) and no file system. Salvo expects the file system on the whole disk and never formats a disk that is not empty", dev, p.PTType)
	}
	if err := os.MkdirAll(e.P(homeDir), 0o755); err != nil {
		return err
	}
	if _, err := e.run("mount", "-o", "discard", dev, homeDir); err != nil {
		// A server that died without an unmount can leave a file system
		// that needs a check first.
		if strings.HasPrefix(p.FSType, "ext") {
			e.logf("the mount failed (%v). Checking the file system", err)
			_, _ = e.runCmd(Cmd{Name: "e2fsck", Args: []string{"-p", dev}, Timeout: 20 * time.Minute})
			_, err = e.run("mount", "-o", "discard", dev, homeDir)
		}
		if err != nil {
			return fmt.Errorf("could not mount the volume %s at /home: %v", dev, err)
		}
	}
	e.logf("mounted %s at /home", dev)
	if isNew {
		_ = e.writeFile(volumeNewFile, []byte("1\n"), 0o644)
	}
	if p.FSType == "ext4" && !isNew {
		e.growVolume(dev)
	}
	return nil
}

// needsGrow reports whether the device is larger than its file system by
// more than a rounding step.
func needsGrow(deviceBytes, fsBytes int64) bool {
	return deviceBytes > 0 && fsBytes > 0 && deviceBytes-fsBytes >= 1<<20
}

// parseTune2fs returns the size of an ext file system in bytes.
func parseTune2fs(out string) int64 {
	var count, size int64
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Block count":
			count = n
		case "Block size":
			size = n
		}
	}
	return count * size
}

// growVolume makes the file system as large as the disk. So a volume that
// the user resized in the cloud just works at the next boot.
func (e *Env) growVolume(dev string) {
	devOut, err1 := e.run("blockdev", "--getsize64", dev)
	fsOut, err2 := e.run("tune2fs", "-l", dev)
	if err1 == nil && err2 == nil {
		devBytes, _ := strconv.ParseInt(strings.TrimSpace(devOut), 10, 64)
		if !needsGrow(devBytes, parseTune2fs(fsOut)) {
			return
		}
		e.logf("the volume is larger than its file system. Growing the file system to %d GB", devBytes>>30)
	}
	if _, err := e.runCmd(Cmd{Name: "resize2fs", Args: []string{dev}, Timeout: 20 * time.Minute}); err != nil {
		e.logf("could not grow the file system: %v", err)
	}
}

// prepareState makes the folders on the volume and on the server's own disk
// that Tailscale, Docker and SSH use.
func (e *Env) prepareState(m *agentapi.Machine) error {
	if err := e.mkdir(agentapi.StateDir, 0o700); err != nil {
		return fmt.Errorf("could not make %s: %v", agentapi.StateDir, err)
	}
	for _, d := range []string{"tailscale", "docker", "ssh"} {
		if err := e.mkdir(agentapi.StateDir+"/"+d, 0o700); err != nil {
			return err
		}
	}

	// /scratch is on the server's own disk. That disk is fast and free, but
	// each new server starts with an empty one. Only things that come back
	// on their own go there.
	scratchContainerd := agentapi.ScratchDir + "/containerd"
	fresh := !e.exists(scratchContainerd)
	if fresh {
		// Docker keeps its images in containerd, and that store is new on
		// a new server. The old containers and the build cache point at
		// images that are gone. Remove them. Named volumes stay.
		for _, d := range []string{"containers", "buildkit"} {
			dir := agentapi.StateDir + "/docker/" + d
			entries, _ := os.ReadDir(e.P(dir))
			for _, ent := range entries {
				os.RemoveAll(e.P(dir + "/" + ent.Name()))
			}
			if len(entries) > 0 {
				e.logf("removed %d old entries from Docker's %s folder", len(entries), d)
			}
		}
	}
	if err := e.mkdir(agentapi.ScratchDir, 0o755); err != nil {
		return err
	}
	if err := e.mkdir(scratchContainerd, 0o700); err != nil {
		return err
	}
	userScratch := agentapi.ScratchDir + "/" + m.User
	if err := e.mkdir(userScratch, 0o755); err != nil {
		return err
	}
	if err := e.Chown(e.P(userScratch), UserID, UserID); err != nil {
		e.logf("could not give %s to the user: %v", userScratch, err)
	}

	// Tailscale and Docker write to the volume through these mounts. So
	// Tailscale comes back as the same machine, and Docker keeps its named
	// volumes.
	binds := [][2]string{
		{agentapi.StateDir + "/tailscale", "/var/lib/tailscale"},
		{agentapi.StateDir + "/docker", "/var/lib/docker"},
		{scratchContainerd, "/var/lib/containerd"},
	}
	for _, b := range binds {
		if e.isMounted(b[1]) {
			continue
		}
		if err := os.MkdirAll(e.P(b[1]), 0o755); err != nil {
			return err
		}
		if _, err := e.run("mount", "--bind", b[0], b[1]); err != nil {
			return fmt.Errorf("could not mount %s over %s: %v", b[0], b[1], err)
		}
	}

	// The SSH host key is on the volume, so it is the same on every server
	// of this machine.
	key := volumeSSHDir + "/" + hostKeyName
	if !e.exists(key) {
		if _, err := e.run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "salvo-"+m.Name, "-f", key); err != nil {
			return fmt.Errorf("could not make the SSH host key: %v", err)
		}
		e.logf("made the SSH host key of this machine")
	}
	// Tailscale SSH shows /etc/ssh/ssh_host_ed25519_key, which is new on
	// each server. Give it the volume's key, so both ways in show the same
	// pinned key.
	for _, f := range []struct {
		name string
		mode os.FileMode
	}{{hostKeyName, 0o600}, {hostKeyName + ".pub", 0o644}} {
		data, err := os.ReadFile(e.P(volumeSSHDir + "/" + f.name))
		if err != nil {
			if f.mode == 0o644 {
				continue
			}
			return fmt.Errorf("could not read the SSH host key on the volume: %v", err)
		}
		if err := e.writeFile(etcSSHDir+"/"+f.name, data, f.mode); err != nil {
			return fmt.Errorf("could not install the SSH host key: %v", err)
		}
	}
	return nil
}

// prepareHome makes the user's home folder and opens it for the keys.
func (e *Env) prepareHome(m *agentapi.Machine) error {
	home := userHome(m.User)
	if !e.exists(home) {
		if err := e.copyTree("/etc/skel", home, UserID, UserID); err != nil {
			return fmt.Errorf("could not make %s: %v", home, err)
		}
		_ = os.Chmod(e.P(home), 0o750)
		e.logf("made %s", home)
	}
	if err := e.installKeys(home, UserID, UserID, m.AuthorizedKeys); err != nil {
		return fmt.Errorf("could not write the keys of %s: %v", m.User, err)
	}
	// Rex ties its saved sessions to the machine ID, and each new server
	// has a new ID. Without this claim file, Rex takes over the sessions of
	// the last server.
	os.Remove(e.P(home + "/.local/state/rex/machine-owner"))
	return nil
}

// copyTree copies a folder with its modes and gives every entry to one
// owner.
func (e *Env) copyTree(src, dst string, uid, gid int) error {
	if err := os.MkdirAll(e.P(dst), 0o755); err != nil {
		return err
	}
	if err := e.Chown(e.P(dst), uid, gid); err != nil {
		return err
	}
	root := e.P(src)
	if _, err := os.Stat(root); err != nil {
		return nil // no skeleton: an empty home is fine
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		target := filepath.Join(e.P(dst), rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, data, info.Mode().Perm()); err != nil {
				return err
			}
		default:
			return nil
		}
		return e.Chown(target, uid, gid)
	})
}

var zoneRE = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+)*$`)

// setTimezone sets the clock of the server to the user's time zone, so that
// the times the agent prints match the user's clock. It writes the two
// files that `timedatectl set-timezone` writes. It does not call that
// program, because its service may not answer this early in the boot.
func (e *Env) setTimezone(zone string) {
	if zone == "" {
		// No zone in the machine config means UTC, which is also what the
		// image has.
		zone = "Etc/UTC"
	}
	target := "/usr/share/zoneinfo/" + zone
	if !zoneRE.MatchString(zone) || !e.exists(target) {
		e.logf("the time zone %q is unknown on this server. The clock stays as it is", zone)
		return
	}
	if info, err := os.Stat(e.P(target)); err != nil || !info.Mode().IsRegular() {
		e.logf("the time zone %q is unknown on this server. The clock stays as it is", zone)
		return
	}
	link := e.P("/etc/localtime")
	if cur, err := os.Readlink(link); err != nil || cur != target {
		tmp := link + ".salvo"
		os.Remove(tmp)
		if err := os.Symlink(target, tmp); err != nil {
			e.logf("could not set the time zone: %v", err)
			return
		}
		if err := os.Rename(tmp, link); err != nil {
			os.Remove(tmp)
			e.logf("could not set the time zone: %v", err)
			return
		}
		e.logf("set the time zone to %s", zone)
	}
	if e.readTrim("/etc/timezone") != zone {
		_ = e.writeFile("/etc/timezone", []byte(zone+"\n"), 0o644)
	}
}

// setHostname gives the server the name of the machine.
func (e *Env) setHostname(name string) {
	// The file and the name in the kernel are all there is to it. hostnamectl
	// would start a service first, and the boot waits for this step.
	if e.readTrim("/etc/hostname") != name {
		_ = e.writeFile("/etc/hostname", []byte(name+"\n"), 0o644)
	}
	e.try("hostname", name)
	// Without this line, sudo warns that it cannot resolve the host.
	const mark = "# salvo"
	old, _ := os.ReadFile(e.P("/etc/hosts"))
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
		if !strings.HasSuffix(strings.TrimSpace(line), mark) {
			lines = append(lines, line)
		}
	}
	lines = append(lines, "127.0.1.1 "+name+" "+mark)
	text := strings.Join(lines, "\n") + "\n"
	if text != string(old) {
		_ = e.writeFile("/etc/hosts", []byte(text), 0o644)
	}
}
