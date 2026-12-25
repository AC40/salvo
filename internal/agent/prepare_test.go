package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/agentapi"
)

const testDevice = "/dev/disk/by-id/scsi-0HC_Volume_123"

// prepareEnv is a fake server that starts from the Salvo image on Hetzner.
func prepareEnv(t *testing.T, machine string) *testEnv {
	t.Helper()
	te := newTestEnv(t)
	te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
	te.web.text("GET http://169.254.169.254/hetzner/v1/userdata", 200, machine)
	te.write("/etc/passwd", passwdSalvo)
	te.write("/etc/group", groupSalvo)
	te.write("/etc/skel/.bashrc", "# bashrc\n")
	te.write("/etc/skel/.config/tool/settings", "x\n")
	te.write("/etc/hosts", "127.0.0.1 localhost\n")
	te.write("/proc/mounts", "/dev/sda1 / ext4 rw 0 0\n")
	te.fakeMounts()
	// usermod and groupmod change the fake account files.
	te.run.on("usermod", func(c Cmd) (Result, error) {
		if len(c.Args) == 5 && c.Args[0] == "-l" {
			old, name, home := c.Args[4], c.Args[1], c.Args[3]
			te.write("/etc/passwd", strings.ReplaceAll(te.read("/etc/passwd"), old+":x:1000:1000::/home/"+old, name+":x:1000:1000::"+home))
		}
		return Result{}, nil
	})
	te.run.on("groupmod", func(c Cmd) (Result, error) {
		te.write("/etc/group", strings.ReplaceAll(te.read("/etc/group"), c.Args[2]+":x:1000:", c.Args[1]+":x:1000:"))
		return Result{}, nil
	})
	te.run.on("ssh-keygen", func(c Cmd) (Result, error) {
		for i, a := range c.Args {
			if a == "-f" {
				te.write(c.Args[i+1], "PRIVATE KEY\n")
				te.write(c.Args[i+1]+".pub", "ssh-ed25519 HOSTKEY salvo-ci\n")
			}
		}
		return Result{}, nil
	})
	return te
}

func serverMachine() string {
	return `{"name":"ci","provider":"hetzner","user":"robin","role":"server",
		"authorized_keys":["ssh-ed25519 AAAA1 salvo@mac"],
		"volume_devices":["` + testDevice + `"],"idle":{"minutes":30}}`
}

func TestPrepareNewVolume(t *testing.T) {
	te := prepareEnv(t, serverMachine())
	// A new, empty disk: zeros, and blkid finds nothing.
	te.write(testDevice, string(make([]byte, 4<<20)))
	te.run.on("blkid", func(Cmd) (Result, error) { return Result{Code: 2}, nil })
	te.write("/root/.ssh/authorized_keys", "ssh-rsa ROOTS own\n")

	if err := te.Prepare(); err != nil {
		t.Fatalf("Prepare: %v\n%s", err, te.errOut.String())
	}
	mk := te.run.called("mkfs.ext4")
	if len(mk) != 1 || !strings.Contains(mk[0], "-L salvo-home") || !strings.HasSuffix(mk[0], testDevice) {
		t.Errorf("mkfs calls = %q", mk)
	}
	if m := te.run.called("mount -o discard " + testDevice + " /home"); len(m) != 1 {
		t.Errorf("mount calls = %q", te.run.called("mount"))
	}
	if !te.exists(volumeNewFile) {
		t.Error("the boot did not remember that it made the volume new")
	}
	if len(te.run.called("resize2fs")) != 0 {
		t.Error("a new file system needs no grow")
	}
	// The account has the name from the machine config.
	if got := te.run.called("usermod"); len(got) != 1 || got[0] != "usermod -l robin -d /home/robin salvo" {
		t.Errorf("usermod = %q", got)
	}
	if got := te.run.called("groupmod"); len(got) != 1 || got[0] != "groupmod -n robin salvo" {
		t.Errorf("groupmod = %q", got)
	}
	// The bind mounts.
	for _, want := range []string{
		"mount --bind /home/.salvo/tailscale /var/lib/tailscale",
		"mount --bind /home/.salvo/docker /var/lib/docker",
		"mount --bind /scratch/containerd /var/lib/containerd",
	} {
		if len(te.run.called(want)) != 1 {
			t.Errorf("missing: %s", want)
		}
	}
	// The host key is made once on the volume and copied to /etc/ssh.
	if te.read("/home/.salvo/ssh/ssh_host_ed25519_key") != "PRIVATE KEY\n" || te.read("/etc/ssh/ssh_host_ed25519_key") != "PRIVATE KEY\n" ||
		te.read("/etc/ssh/ssh_host_ed25519_key.pub") != "ssh-ed25519 HOSTKEY salvo-ci\n" {
		t.Error("the host key is not on the volume and in /etc/ssh")
	}
	if fi, _ := os.Stat(te.P("/etc/ssh/ssh_host_ed25519_key")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of the host key = %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(te.P(agentapi.StateDir)); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode of %s = %v, want root only", agentapi.StateDir, fi.Mode().Perm())
	}
	// The home folder comes from /etc/skel and belongs to the user.
	if te.read("/home/robin/.bashrc") != "# bashrc\n" || te.read("/home/robin/.config/tool/settings") != "x\n" {
		t.Error("the home folder was not made from /etc/skel")
	}
	for _, p := range []string{"/home/robin", "/home/robin/.bashrc", "/home/robin/.config/tool/settings", "/home/robin/.ssh/authorized_keys", "/scratch/robin"} {
		if te.chowns[p] != [2]int{1000, 1000} {
			t.Errorf("owner of %s = %v", p, te.chowns[p])
		}
	}
	// Keys: root keeps its own line, both get the block.
	root := te.read("/root/.ssh/authorized_keys")
	if !strings.Contains(root, "ssh-ed25519 AAAA1 salvo@mac") || !strings.HasSuffix(root, "ssh-rsa ROOTS own\n") {
		t.Errorf("root keys:\n%s", root)
	}
	if !strings.Contains(te.read("/home/robin/.ssh/authorized_keys"), "ssh-ed25519 AAAA1 salvo@mac") {
		t.Error("the user has no keys")
	}
	if got := te.run.called("hostname"); len(got) != 1 || got[0] != "hostname ci" || te.read("/etc/hostname") != "ci\n" {
		t.Errorf("hostname = %q", got)
	}
	if !strings.Contains(te.read("/etc/hosts"), "127.0.1.1 ci # salvo") {
		t.Errorf("/etc/hosts:\n%s", te.read("/etc/hosts"))
	}
	if !te.exists("/var/lib/systemd/linger/robin") {
		t.Error("lingering is off")
	}
	if !te.exists(bootedFile) || !te.exists(agentapi.MachineFile) || te.exists(prepareFile) {
		t.Error("booted, machine.json or the problem file are wrong")
	}
	if te.chowns[agentapi.HoldsDir] != [2]int{0, 1000} {
		t.Errorf("owner of the holds folder = %v", te.chowns[agentapi.HoldsDir])
	}

	// A second run changes nothing and formats nothing.
	before := len(te.run.calls)
	hosts := te.read("/etc/hosts")
	keys := te.read("/home/robin/.ssh/authorized_keys")
	if err := te.Prepare(); err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	for _, c := range te.run.calls[before:] {
		for _, bad := range []string{"mkfs", "mount", "usermod", "groupmod", "ssh-keygen -q", "blkid", "resize2fs"} {
			if strings.HasPrefix(c, bad) {
				t.Errorf("the second run called: %s", c)
			}
		}
	}
	if te.read("/etc/hosts") != hosts || te.read("/home/robin/.ssh/authorized_keys") != keys {
		t.Error("the second run changed files")
	}
}

func TestPrepareExistingVolume(t *testing.T) {
	te := prepareEnv(t, serverMachine())
	te.write(testDevice, "\x00\x00ext4 data")
	te.run.on("blkid", func(Cmd) (Result, error) {
		return Result{Stdout: "DEVNAME=" + testDevice + "\nLABEL=salvo-home\nTYPE=ext4\n"}, nil
	})
	// The user made the volume larger in the cloud: 20 GB disk, 10 GB
	// file system.
	te.run.on("blockdev", func(Cmd) (Result, error) { return Result{Stdout: "21474836480\n"}, nil })
	te.run.on("tune2fs", func(Cmd) (Result, error) {
		return Result{Stdout: "Block count:              2621440\nBlock size:               4096\n"}, nil
	})
	// What the last server left on the volume.
	te.write("/home/.salvo/ssh/ssh_host_ed25519_key", "OLD KEY\n")
	te.write("/home/.salvo/ssh/ssh_host_ed25519_key.pub", "ssh-ed25519 OLD\n")
	te.write("/home/.salvo/docker/containers/abc123/config.v2.json", "{}")
	te.write("/home/.salvo/docker/buildkit/cache.db", "x")
	te.write("/home/.salvo/docker/volumes/pgdata/_data/PG_VERSION", "16")
	te.write("/home/robin/.bashrc", "# mine\n")
	te.write("/home/robin/.ssh/authorized_keys", "ssh-rsa MINE laptop\n")
	te.write("/home/robin/.local/state/rex/machine-owner", "old-machine-id")
	te.write("/home/.salvo/keep-until", testStart.Add(3600e9).Format("2006-01-02T15:04:05Z07:00")+"\n")

	if err := te.Prepare(); err != nil {
		t.Fatalf("Prepare: %v\n%s", err, te.errOut.String())
	}
	if len(te.run.called("mkfs")) != 0 {
		t.Fatal("a volume with a file system was formatted")
	}
	if te.exists(volumeNewFile) {
		t.Error("an old volume counts as new")
	}
	if got := te.run.called("resize2fs"); len(got) != 1 || got[0] != "resize2fs "+testDevice {
		t.Errorf("resize2fs = %q", got)
	}
	// The host key stays the same.
	if strings.Contains(strings.Join(te.run.called("ssh-keygen"), "\n"), "/home/.salvo") || te.read("/etc/ssh/ssh_host_ed25519_key") != "OLD KEY\n" {
		t.Error("the host key changed")
	}
	// The image store is new on this server, so old containers and the
	// build cache go. Named volumes stay.
	if te.exists("/home/.salvo/docker/containers/abc123") || te.exists("/home/.salvo/docker/buildkit/cache.db") {
		t.Error("old containers or the build cache are still there")
	}
	if !te.exists("/home/.salvo/docker/volumes/pgdata/_data/PG_VERSION") {
		t.Error("a named volume is gone")
	}
	// The home folder is not touched, own keys stay.
	if te.read("/home/robin/.bashrc") != "# mine\n" {
		t.Error("the home folder was made again")
	}
	if !strings.HasSuffix(te.read("/home/robin/.ssh/authorized_keys"), "ssh-rsa MINE laptop\n") {
		t.Error("the user's own key is gone")
	}
	if te.exists("/home/robin/.local/state/rex/machine-owner") {
		t.Error("the claim file of Rex is still there")
	}
	if u := te.keepUntil(); u == nil {
		t.Error("the keep time of the last server did not come back")
	}

	// A reboot of the same server: the image store is still there, so the
	// containers stay.
	te.write("/home/.salvo/docker/containers/new1/config.v2.json", "{}")
	if err := te.Prepare(); err != nil {
		t.Fatal(err)
	}
	if !te.exists("/home/.salvo/docker/containers/new1/config.v2.json") {
		t.Error("containers were removed although the image store is not new")
	}
}

func TestPrepareNeverFormatsData(t *testing.T) {
	t.Run("a partition table", func(t *testing.T) {
		te := prepareEnv(t, serverMachine())
		te.write(testDevice, string(make([]byte, 1<<20)))
		te.run.on("blkid", func(Cmd) (Result, error) { return Result{Stdout: "PTUUID=1234\nPTTYPE=gpt\n"}, nil })
		err := te.Prepare()
		if err == nil || !strings.Contains(err.Error(), "partition table") {
			t.Errorf("err = %v", err)
		}
		if len(te.run.called("mkfs")) != 0 || len(te.run.called("mount -o")) != 0 {
			t.Errorf("calls = %q", te.run.calls)
		}
	})
	t.Run("data that blkid does not know", func(t *testing.T) {
		te := prepareEnv(t, serverMachine())
		data := make([]byte, 2<<20)
		data[1<<20+17] = 0x42 // one byte, far from the start
		te.write(testDevice, string(data))
		te.run.on("blkid", func(Cmd) (Result, error) { return Result{Code: 2}, nil })
		err := te.Prepare()
		if err == nil || !strings.Contains(err.Error(), "never formats") {
			t.Errorf("err = %v", err)
		}
		if len(te.run.called("mkfs")) != 0 {
			t.Fatal("a disk with unknown data was formatted")
		}
		// `status` shows the reason.
		if !strings.Contains(te.read(prepareFile), "never formats") {
			t.Error("the problem file does not say why")
		}
	})
	t.Run("blkid fails", func(t *testing.T) {
		te := prepareEnv(t, serverMachine())
		te.write(testDevice, string(make([]byte, 1<<20)))
		te.run.on("blkid", func(Cmd) (Result, error) { return Result{Code: 4, Stderr: "usage error"}, nil })
		if err := te.Prepare(); err == nil {
			t.Error("want an error")
		}
		if len(te.run.called("mkfs")) != 0 {
			t.Fatal("formatted after a failed check")
		}
	})
	t.Run("another file system mounts as it is", func(t *testing.T) {
		te := prepareEnv(t, serverMachine())
		te.write(testDevice, "XFSB")
		te.run.on("blkid", func(Cmd) (Result, error) { return Result{Stdout: "TYPE=xfs\n"}, nil })
		if err := te.Prepare(); err != nil {
			t.Fatal(err)
		}
		if len(te.run.called("mkfs")) != 0 || len(te.run.called("resize2fs")) != 0 {
			t.Errorf("calls = %q", te.run.calls)
		}
	})
}

func TestPrepareNoVolume(t *testing.T) {
	te := prepareEnv(t, serverMachine())
	start := te.clock.Now()
	err := te.Prepare()
	if err == nil || !strings.Contains(err.Error(), "no volume is attached") {
		t.Fatalf("err = %v", err)
	}
	if waited := te.clock.Now().Sub(start); waited < volumeWait {
		t.Errorf("waited %v for the volume, want %v", waited, volumeWait)
	}
	// Root can still log in to look.
	if !strings.Contains(te.read("/root/.ssh/authorized_keys"), "ssh-ed25519 AAAA1 salvo@mac") {
		t.Error("root has no keys")
	}
	// Nothing was mounted, so nothing can write to the server's disk.
	if len(te.run.called("mount")) != 0 {
		t.Errorf("mount calls = %q", te.run.called("mount"))
	}
	st := te.Status()
	if st.VolumeMounted || len(st.Problems) == 0 || !strings.Contains(st.Problems[0], "no volume is attached") {
		t.Errorf("status = mounted %v, problems %q", st.VolumeMounted, st.Problems)
	}
	if st.Idle.StopAt != nil {
		t.Error("a server without its volume must not plan a stop")
	}
}

func TestPrepareVolumeByLabel(t *testing.T) {
	// The device hint of the cloud is wrong; the label finds the volume.
	te := prepareEnv(t, serverMachine())
	te.write("/dev/disk/by-label/salvo-home", "ext4")
	te.run.on("blkid", func(Cmd) (Result, error) { return Result{Stdout: "TYPE=ext4\nLABEL=salvo-home\n"}, nil })
	if err := te.Prepare(); err != nil {
		t.Fatal(err)
	}
	if len(te.run.called("mount -o discard /dev/disk/by-label/salvo-home /home")) != 1 {
		t.Errorf("mount calls = %q", te.run.called("mount"))
	}
}

func TestPrepareBuilder(t *testing.T) {
	te := prepareEnv(t, `{"name":"builder-amd64","role":"builder","authorized_keys":["ssh-ed25519 AAAA1 salvo@mac"]}`)
	if err := te.Prepare(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(te.read("/root/.ssh/authorized_keys"), "ssh-ed25519 AAAA1 salvo@mac") {
		t.Error("root has no keys")
	}
	for _, c := range te.run.calls {
		if !strings.HasPrefix(c, "ssh-keygen ") {
			t.Errorf("a builder called: %s", c)
		}
	}
	if !te.exists(builderFile) {
		t.Error("the builder marker is missing")
	}
	if te.read("/etc/passwd") != passwdSalvo {
		t.Error("a builder changed the accounts")
	}
}

func TestPrepareUsesOldConfig(t *testing.T) {
	te := prepareEnv(t, serverMachine())
	te.web.routes = nil // the metadata service is gone
	te.write(agentapi.MachineFile, serverMachine())
	te.write(testDevice, "ext4")
	te.run.on("blkid", func(Cmd) (Result, error) { return Result{Stdout: "TYPE=ext4\n"}, nil })
	if err := te.Prepare(); err != nil {
		t.Fatalf("Prepare with the old config: %v", err)
	}
	if !te.volumeMounted() {
		t.Error("the volume is not mounted")
	}
	// Without an old config there is nothing to go on with.
	te2 := prepareEnv(t, serverMachine())
	te2.web.routes = nil
	if err := te2.Prepare(); err == nil {
		t.Error("want an error")
	}
}

func TestEnsureUser(t *testing.T) {
	// The name is right already: nothing to do.
	te := prepareEnv(t, "")
	if err := te.ensureUser("salvo"); err != nil || len(te.run.calls) != 0 {
		t.Errorf("same name: %v, calls %q", err, te.run.calls)
	}
	// The name belongs to another account.
	te.write("/etc/passwd", passwdSalvo+"salvoadmin:x:1001:1001::/home/salvoadmin:/bin/bash\n")
	if err := te.ensureUser("salvoadmin"); err == nil {
		t.Error("want an error for a name that is taken")
	}
	// The lock on the account files is busy for a moment.
	te = prepareEnv(t, "")
	tries := 0
	inner := te.run.handlers["usermod"]
	te.run.on("usermod", func(c Cmd) (Result, error) {
		tries++
		if tries < 3 {
			return Result{Code: 10, Stderr: "usermod: cannot lock /etc/passwd; try again later."}, nil
		}
		return inner(c)
	})
	if err := te.ensureUser("robin"); err != nil || tries != 3 {
		t.Errorf("busy lock: %v after %d tries", err, tries)
	}
	// No account with uid 1000 at all: make it.
	te = prepareEnv(t, "")
	te.write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\n")
	if err := te.ensureUser("robin"); err != nil {
		t.Fatal(err)
	}
	if got := te.run.called("useradd"); len(got) != 1 || got[0] != "useradd -M -d /home/robin -u 1000 -U -s /bin/bash -G sudo,docker robin" {
		t.Errorf("useradd = %q", got)
	}
}
