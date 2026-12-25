package agent

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/agentapi"
)

func setupRequest(t *testing.T, r agentapi.SetupRequest) *strings.Reader {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReader(string(b))
}

func TestSetupRunsBehindTheUser(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.fakeMounts()
	te.write(agentapi.StateDir+"/keep", "")
	req := agentapi.SetupRequest{Hash: "h1", User: "robin", System: "root part", Tools: "user part", Env: map[string]string{"SALVO_EXTRA_PACKAGES": "ffmpeg"}}
	if err := te.StartSetup(setupRequest(t, req)); err != nil {
		t.Fatal(err)
	}
	if got := te.run.called("systemd-run"); len(got) != 1 || !strings.Contains(got[0], "--unit salvo-setup") || !strings.HasSuffix(got[0], "setup-run") {
		t.Errorf("systemd-run = %q", got)
	}
	// The server is busy from now on, also before the unit runs.
	st := te.Status()
	if st.Setup == nil || st.Setup.Phase != agentapi.SetupRunning || !st.Idle.Active || !strings.Contains(st.Idle.Summary, "nstalling your tools") {
		t.Fatalf("setup = %+v, idle = %+v", st.Setup, st.Idle)
	}
	// The same request again changes nothing. Another one has to wait.
	if err := te.StartSetup(setupRequest(t, req)); err != nil || len(te.run.called("systemd-run")) != 1 {
		t.Errorf("the second start: %v, %q", err, te.run.called("systemd-run"))
	}
	other := req
	other.Hash = "h2"
	if err := te.StartSetup(setupRequest(t, other)); err == nil {
		t.Error("two installs at the same time")
	}

	// The system part fails once and works at the second try. One tool fails.
	te.write("/proc/"+itoa(os.Getpid())+"/stat", procStat(os.Getpid(), "salvo-agent", "S", 9))
	tries := 0
	te.Stream = func(c Cmd, stdin string, onLine func(string)) (int, error) {
		switch stdin {
		case "root part":
			tries++
			if c.Name != "bash" || strings.Join(c.Env, ",") != "SALVO_EXTRA_PACKAGES=ffmpeg" {
				t.Errorf("root part: %+v", c)
			}
			onLine("==> Docker")
			if s := te.Status().Setup; s.Title != "Docker" || s.Phase != agentapi.SetupRunning {
				t.Errorf("while it runs: %+v", s)
			}
			if tries == 1 {
				onLine("the package server is away")
				return 100, nil
			}
		case "user part":
			if c.Name != "sudo" || c.Args[1] != "robin" {
				t.Errorf("user part: %+v", c)
			}
			onLine("==> Codex")
			onLine("!! codex")
		}
		return 0, nil
	}
	if err := te.RunSetup(); err != nil {
		t.Fatal(err)
	}
	st = te.Status()
	if tries != 2 || st.Setup.Phase != agentapi.SetupFailed || strings.Join(st.Setup.Failed, ",") != "codex" || st.Setup.Finished == nil {
		t.Errorf("tries %d, setup %+v", tries, st.Setup)
	}
	if !strings.Contains(strings.Join(st.Problems, " "), "did not install: codex") || st.ToolsHash != "" {
		t.Errorf("problems %q, hash %q", st.Problems, st.ToolsHash)
	}

	// The next one works, and the volume remembers it.
	te.Stream = func(Cmd, string, func(string)) (int, error) { return 0, nil }
	if err := te.StartSetup(setupRequest(t, req)); err != nil {
		t.Fatal(err)
	}
	if err := te.RunSetup(); err != nil {
		t.Fatal(err)
	}
	if st = te.Status(); st.Setup.Phase != agentapi.SetupDone || st.ToolsHash != "h1" {
		t.Errorf("setup %+v, hash %q", st.Setup, st.ToolsHash)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestSetupThatWasCutOff(t *testing.T) {
	te := runningServer(t, "hetzner")
	if err := te.writeJSON(setupFile, agentapi.Setup{Phase: agentapi.SetupRunning, PID: 4242, Started: te.Now()}, 0o644); err != nil {
		t.Fatal(err)
	}
	st := te.Status()
	if st.Setup.Phase != agentapi.SetupFailed || !strings.Contains(strings.Join(st.Problems, " "), "cut off") {
		t.Errorf("setup %+v, problems %q", st.Setup, st.Problems)
	}
}

// A build server deletes itself with a token that is only in memory.
func TestDeadline(t *testing.T) {
	te := newTestEnv(t)
	te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
	arm := `{"server_id":"77","secrets":{"token":"SECRET"}}`
	for _, bad := range [][]string{nil, {"--after", "1s"}, {"--after", "x"}} {
		if te.SetDeadline(bad, strings.NewReader(arm)) == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if err := te.SetDeadline([]string{"--after", "25m0s"}, strings.NewReader(arm)); err != nil {
		t.Fatal(err)
	}
	if got := te.run.called("systemd-run"); len(got) != 1 || !strings.Contains(got[0], "--on-active=1500") || !strings.HasSuffix(got[0], "expire") {
		t.Errorf("systemd-run = %q", got)
	}
	if strings.Contains(te.read(deadlineFile), "SECRET") || te.exists(agentapi.SecretsFile) || te.exists(armFile) {
		t.Error("the token must be in /run/salvo/secrets.json only, or it gets into the image")
	}
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "77")
	te.web.text("DELETE https://api.hetzner.cloud/v1/servers/77", 200, "{}")
	if err := te.Expire(); err != nil {
		t.Errorf("Expire: %v", err)
	}

	// A machine of the user never gets a deadline.
	server := runningServer(t, "hetzner")
	if server.SetDeadline([]string{"--after", "25m"}, strings.NewReader(arm)) == nil {
		t.Error("a machine took a deadline")
	}
}

func TestBootstrap(t *testing.T) {
	te := prepareEnv(t, serverMachine())
	te.write(testDevice, string(make([]byte, 4<<20)))
	te.run.on("blkid", func(Cmd) (Result, error) { return Result{Code: 2}, nil })
	te.write(earlySSHPid, "805\n")
	te.write("/run/nologin", "System is booting up.\n")
	if err := te.Bootstrap(); err != nil {
		t.Fatalf("Bootstrap: %v\n%s", err, te.errOut.String())
	}
	if !strings.HasSuffix(te.out.String(), "hostkey ssh-ed25519 HOSTKEY\n") {
		t.Errorf("output:\n%s", te.out.String())
	}
	if len(te.run.called("kill -HUP 805")) != 1 {
		t.Error("sshd did not get the machine's host key")
	}
	if te.exists("/run/nologin") {
		t.Error("the user cannot log in yet")
	}
	if !te.Status().Bare {
		t.Error("the server must say that it has no system packages yet")
	}

	// Without a volume there is no machine, and the CLI must hear it.
	te = prepareEnv(t, serverMachine())
	if err := te.Bootstrap(); err == nil || !strings.Contains(err.Error(), "no volume") {
		t.Errorf("err = %v", err)
	}
}

func TestLeanBoot(t *testing.T) {
	te := newTestEnv(t)
	te.write("/sys/class/dmi/id/sys_vendor", "Hetzner\n")
	// What a server from the image shows: it boots without a RAM disk.
	te.write("/proc/mounts", "/dev/root / ext4 rw,relatime 0 0\n")
	te.write("/proc/self/mountinfo", "22 25 0:20 / /proc rw - proc proc rw\n25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/root rw\n")
	te.write("/sys/dev/block/8:1/uevent", "MAJOR=8\nMINOR=1\nDEVNAME=sda1\nDEVTYPE=partition\n")
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata", 200, `instance-id: 77
network-config:
  config:
  - mac_address: 96:00:00:00:00:01
    name: eth0
    subnets:
    - ipv4: true
      type: dhcp
    - address: 2001:db8:c0c0:1::1/64
      gateway: fe80::1
      ipv6: true
      type: static
public-ipv4: 203.0.113.10
`)
	te.run.on("ip", func(c Cmd) (Result, error) {
		if c.Args[0] == "-4" {
			return Result{Stdout: "default via 172.31.1.1 dev eth0 proto dhcp src 203.0.113.10 metric 1024\n"}, nil
		}
		return Result{}, nil
	})
	te.finishLeanBoot()
	if len(te.run.calls) != 0 {
		t.Errorf("an image with cloud-init does this itself: %q", te.run.calls)
	}
	te.write(leanFile, "")
	te.finishLeanBoot()
	for _, want := range []string{"growpart /dev/sda 1", "resize2fs /dev/sda1", "ip -6 addr replace 2001:db8:c0c0:1::1/64 dev eth0", "ip -6 route replace default via fe80::1 dev eth0"} {
		if len(te.run.called(want)) != 1 {
			t.Errorf("missing: %s in %q", want, te.run.calls)
		}
	}
	// Nothing to grow: growpart says so with its status.
	te.run.on("growpart", func(Cmd) (Result, error) { return Result{Code: 1, Stdout: "NOCHANGE"}, errors.New("x") })
	before := len(te.run.called("resize2fs"))
	te.finishLeanBoot()
	if len(te.run.called("resize2fs")) != before {
		t.Error("the file system was grown for nothing")
	}
}
