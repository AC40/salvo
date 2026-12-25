package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/agentapi"
)

func TestInstall(t *testing.T) {
	te := newTestEnv(t)
	te.write("/etc/passwd", passwdSalvo)
	if err := te.Install(); err != nil {
		t.Fatalf("Install: %v", err)
	}
	prep := te.read("/etc/systemd/system/salvo-prepare.service")
	for _, want := range []string{
		"Type=oneshot", "RemainAfterExit=yes", "ExecStart=/usr/local/bin/salvo-agent prepare",
		"After=network-online.target", "WantedBy=multi-user.target",
	} {
		if !strings.Contains(prep, want) {
			t.Errorf("salvo-prepare.service has no %q", want)
		}
	}
	for _, unit := range []string{"ssh.service", "tailscaled.service", "containerd.service", "docker.service", "user@1000.service"} {
		if !strings.Contains(prep, unit) {
			t.Errorf("salvo-prepare.service is not ordered before %s", unit)
		}
	}
	// An order against a socket would be a loop in the boot.
	if strings.Contains(prep, ".socket") {
		t.Error("salvo-prepare.service is ordered against a socket")
	}
	watch := te.read("/etc/systemd/system/salvo-agent.service")
	for _, want := range []string{"ExecStart=/usr/local/bin/salvo-agent watch", "Restart=always", "Requires=salvo-prepare.service", "After=salvo-prepare.service"} {
		if !strings.Contains(watch, want) {
			t.Errorf("salvo-agent.service has no %q", want)
		}
	}
	for _, unit := range []string{"tailscaled.service", "containerd.service", "docker.service", "user@1000.service"} {
		d := te.read("/etc/systemd/system/" + unit + ".d/10-salvo.conf")
		if !strings.Contains(d, "Requires=salvo-prepare.service") || !strings.Contains(d, "After=salvo-prepare.service") {
			t.Errorf("the drop-in of %s:\n%s", unit, d)
		}
	}
	// SSH waits for prepare but starts without it.
	ssh := te.read("/etc/systemd/system/ssh.service.d/10-salvo.conf")
	if !strings.Contains(ssh, "After=salvo-prepare.service") || strings.Contains(ssh, "Requires=") {
		t.Errorf("the drop-in of ssh:\n%s", ssh)
	}
	conf := te.read(sshdConfig)
	vol := strings.Index(conf, "HostKey /home/.salvo/ssh/ssh_host_ed25519_key")
	etc := strings.Index(conf, "HostKey /etc/ssh/ssh_host_ed25519_key")
	if vol < 0 || etc < 0 || vol > etc {
		t.Errorf("host keys in the sshd config:\n%s", conf)
	}
	if !strings.Contains(conf, "PasswordAuthentication no") || !strings.Contains(conf, "PermitRootLogin prohibit-password") {
		t.Errorf("sshd config:\n%s", conf)
	}
	if !strings.Contains(te.read(sudoersFile), "#1000 ALL=(ALL:ALL) NOPASSWD:ALL") {
		t.Error("the sudoers file does not name the account by its number")
	}
	if fi, _ := os.Stat(te.P(sudoersFile)); fi.Mode().Perm() != 0o440 {
		t.Errorf("mode of the sudoers file = %v", fi.Mode().Perm())
	}
	if len(te.run.called("visudo -cf")) != 1 {
		t.Error("the sudoers file was not checked")
	}
	if link, err := os.Readlink(te.P(friendlyBin)); err != nil || link != agentapi.AgentPath {
		t.Errorf("the link salvo = %q, %v", link, err)
	}
	if !te.exists("/var/lib/systemd/linger/salvo") {
		t.Error("lingering is off")
	}
	if got := te.run.called("systemctl enable"); len(got) != 1 || got[0] != "systemctl enable salvo-prepare.service salvo-agent.service" {
		t.Errorf("enable = %q", got)
	}
	// A second run works.
	if err := te.Install(); err != nil {
		t.Errorf("second Install: %v", err)
	}

	// A sudoers file that visudo refuses is not installed.
	te2 := newTestEnv(t)
	te2.run.on("visudo", func(Cmd) (Result, error) { return Result{Code: 1, Stderr: "syntax error"}, nil })
	if err := te2.Install(); err == nil || te2.exists(sudoersFile) {
		t.Errorf("a bad sudoers file was installed: %v", err)
	}
	// Only root installs.
	te2.euid = 1000
	if err := te2.Install(); err == nil {
		t.Error("want an error for a user")
	}
}

func TestCommandLine(t *testing.T) {
	te := runningServer(t, "hetzner")
	run := func(prog string, args ...string) (int, string, string) {
		te.out.Reset()
		te.errOut.Reset()
		code := te.Run(prog, args)
		return code, te.out.String(), te.errOut.String()
	}

	// version prints only the version.
	if code, out, _ := run("salvo-agent", "version"); code != 0 || out != Version+"\n" {
		t.Errorf("version = %d %q", code, out)
	}
	// Through the link `salvo` the help is the short one for people.
	_, friendly, _ := run("salvo", "help")
	_, full, _ := run("salvo-agent", "help")
	for _, want := range []string{"salvo status", "salvo keep 2h", "salvo keep off", "salvo hold -- <command>", "salvo down", "salvo help"} {
		if !strings.Contains(friendly, want) {
			t.Errorf("the help of salvo has no %q", want)
		}
	}
	if strings.Contains(friendly, "prepare") || !strings.Contains(full, "salvo-agent prepare") {
		t.Error("the two help texts are mixed up")
	}
	if code, out, _ := run("salvo"); code != 0 || out != friendly {
		t.Error("salvo without a command must print the help")
	}
	if code, _, errOut := run("salvo", "frobnicate"); code != 2 || !strings.Contains(errOut, "salvo help") {
		t.Errorf("unknown command = %d %q", code, errOut)
	}

	// The user works without sudo.
	te.euid = 1000
	if code, out, errOut := run("salvo", "keep", "2h"); code != 0 || !strings.Contains(out, "No auto-stop until") {
		t.Errorf("keep = %d %q %q", code, out, errOut)
	}
	if code, out, _ := run("salvo", "keep"); code != 0 || !strings.Contains(out, "14:00 UTC") {
		t.Errorf("keep without a time = %d %q", code, out)
	}
	if code, out, _ := run("salvo", "keep", "off"); code != 0 || !strings.Contains(out, "Keep is off") {
		t.Errorf("keep off = %d %q", code, out)
	}
	if code, _, errOut := run("salvo", "keep", "banana"); code != 1 || !strings.Contains(errOut, "is not a time span") {
		t.Errorf("bad keep = %d %q", code, errOut)
	}
	if code, out, _ := run("salvo", "status"); code != 0 || !strings.HasPrefix(out, "ci") {
		t.Errorf("status = %d %q", code, out)
	}
	var started [][]string
	te.Start = func(argv []string) (Process, error) {
		started = append(started, argv)
		return &fakeProc{pid: 99, code: 7}, nil
	}
	// hold passes the status of the command on.
	if code, _, _ := run("salvo", "hold", "--reason", "tests", "--for", "1h", "--", "npm", "test", "--", "-x"); code != 7 {
		t.Errorf("hold = %d", code)
	}
	if got := strings.Join(started[0], " "); got != "npm test -- -x" {
		t.Errorf("hold started %q", got)
	}
	if code, _, _ := run("salvo", "hold", "make"); code != 7 || strings.Join(started[1], " ") != "make" {
		t.Errorf("hold without `--` = %d %q", code, started)
	}
	if code, _, errOut := run("salvo", "hold"); code != 2 || !strings.Contains(errOut, "Give a command") {
		t.Errorf("hold without a command = %d %q", code, errOut)
	}
	if code, out, _ := run("salvo", "hold", "ls"); code != 0 || !strings.Contains(out, "No holds are open") {
		t.Errorf("hold ls = %d %q", code, out)
	}

	// What needs root goes through sudo.
	started = nil
	if code, out, _ := run("salvo", "down"); code != 7 || !strings.Contains(out, "The volume keeps everything in /home") {
		t.Errorf("down = %d %q", code, out)
	}
	if got := strings.Join(started[0], " "); got != "sudo -n "+agentSelf(te)+" stop --reason salvo down on the server" {
		t.Errorf("down ran %q", got)
	}
	started = nil
	run("salvo-agent", "sessions", "--json")
	if len(started) != 1 || started[0][0] != "sudo" || started[0][len(started[0])-1] != "--json" {
		t.Errorf("sessions as a user ran %q", started)
	}
	if code, _, errOut := run("salvo-agent", "prepare"); code != 1 || !strings.Contains(errOut, "must run as root") {
		t.Errorf("prepare as a user = %d %q", code, errOut)
	}

	// Root: the stop runs in a unit of its own.
	te.euid = 0
	te.run.on("systemd-run", func(c Cmd) (Result, error) {
		// The unit runs the same program again, inside systemd.
		te.envs["INVOCATION_ID"] = "abc"
		defer delete(te.envs, "INVOCATION_ID")
		args := c.Args[len(c.Args)-4:]
		if strings.Join(args, " ") != "stop --reason bye --no-delete" {
			t.Errorf("the unit runs %q", c.Args)
		}
		te.Run("salvo-agent", args)
		return Result{}, nil
	})
	code, out, errOut := run("salvo-agent", "stop", "--no-delete", "--reason", "bye")
	if code != 0 || !strings.HasSuffix(out, "stopped\n") {
		t.Errorf("stop = %d %q %q", code, out, errOut)
	}
	if te.volumeMounted() {
		t.Error("/home is still mounted")
	}
	if code, _, errOut := run("salvo-agent", "stop", "--bogus"); code != 2 || !strings.Contains(errOut, "Unknown option") {
		t.Errorf("bad option = %d %q", code, errOut)
	}
}

// agentSelf is the path that viaSudo uses on this computer.
func agentSelf(te *testEnv) string {
	if te.exists(agentapi.AgentPath) {
		return agentapi.AgentPath
	}
	self, _ := os.Executable()
	return self
}
