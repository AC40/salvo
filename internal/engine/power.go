package engine

// Turning a server of the user's own on and off.
//
// Salvo cannot ask a cloud about a server it did not make, so it goes by the
// SSH port: a server whose port does not answer is off. To start one, Salvo
// runs the start command of the machine on this computer (config.Existing.Up)
// and waits for the port to answer. To stop one, it runs the stop command
// (config.Existing.Down), or, when there is none, `systemctl poweroff` on the
// server through sudo, and waits for the port to go quiet.
//
// `salvo add` proposes both commands from what the server says about itself:
// the metadata service of its cloud, or the hardware address of its network
// card for Wake-on-LAN. The user can change them with
// `salvo set <machine> up=... down=...`.

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/plain"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
)

// How long a server of the user's own may take to boot, and to power off.
var (
	bootWait     = 5 * time.Minute
	poweroffWait = 3 * time.Minute
	powerPoll    = 3 * time.Second
)

// sshPort is the SSH port of a server of the user's own.
func sshPort(m *config.Machine) int {
	if m.Existing != nil && m.Existing.Port != 0 {
		return m.Existing.Port
	}
	return 22
}

// reachTCP reports whether something takes a TCP connection on the port.
func reachTCP(ctx context.Context, host string, port int) error {
	if host == "" {
		return fmt.Errorf("no address")
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return conn.Close()
}

// runLocal runs a command of the user's in /bin/sh on this computer. An app
// that starts from the Finder has a short PATH, so the usual places of
// command line tools are added. A command that starts with `salvo ` runs
// this very program, so that it works from inside the app too.
func runLocal(ctx context.Context, command string, env map[string]string, onLine func(string)) error {
	if rest, ok := strings.CutPrefix(command, "salvo "); ok {
		if self, err := os.Executable(); err == nil {
			command = remote.Quote(self) + " " + rest
		}
	}
	home, _ := os.UserHomeDir()
	path := strings.Join([]string{
		home + "/.local/bin", "/opt/homebrew/bin", "/usr/local/bin",
		home + "/google-cloud-sdk/bin", "/opt/homebrew/share/google-cloud-sdk/bin",
		os.Getenv("PATH"), "/usr/bin:/bin:/usr/sbin:/sbin",
	}, ":")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Env = append(os.Environ(), "PATH="+path)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = nil
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var last []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := plain.Line(sc.Text())
			if strings.TrimSpace(line) == "" {
				continue
			}
			mu.Lock()
			last = append(last, line)
			if len(last) > 4 {
				last = last[1:]
			}
			mu.Unlock()
			if onLine != nil {
				onLine(line)
			}
		}
		_, _ = io.Copy(io.Discard, pr) // after a line that is too long
	}()
	err := cmd.Run()
	pw.Close()
	<-done
	if err != nil {
		mu.Lock()
		defer mu.Unlock()
		if len(last) > 0 {
			return fmt.Errorf("%v: %s", err, strings.Join(last, " "))
		}
		return err
	}
	return nil
}

// powerEnv is what a start or stop command can use.
func powerEnv(name string, m *config.Machine) map[string]string {
	return map[string]string{
		"SALVO_MACHINE": name, "SALVO_SSH_HOST": m.Existing.SSHHost,
		"SALVO_ADDRESS": m.Existing.Address, "SALVO_MAC": m.Existing.MAC,
	}
}

// waitPort waits until the SSH port answers (on) or stops answering (!on).
func (e *Engine) waitPort(ctx context.Context, m *config.Machine, on bool, limit time.Duration) (time.Duration, bool) {
	start := time.Now()
	for {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := e.Reach(cctx, m.Existing.Address, sshPort(m))
		cancel()
		if (err == nil) == on {
			return time.Since(start), true
		}
		if time.Since(start) >= limit || ctx.Err() != nil {
			return time.Since(start), false
		}
		select {
		case <-ctx.Done():
			return time.Since(start), false
		case <-time.After(powerPoll):
		}
	}
}

// errNoStart is the error for a server of the user's own that is off and
// has no start command.
func errNoStart(name string) error {
	return config.Errf("Start it yourself, or tell Salvo how, for example: salvo set "+name+" up='salvo wol <mac>'",
		"%s is off, and Salvo has no command to start it.", name).WithCode(config.CodeOff)
}

// wakeExisting starts a server of the user's own with its start command and
// waits until its SSH port answers.
func (e *Engine) wakeExisting(ctx context.Context, name string, m *config.Machine) error {
	if strings.TrimSpace(m.Existing.Up) == "" {
		return errNoStart(name)
	}
	if err := e.step(name, "wake", "Starting "+name+"|Started "+name, func(s *Step) error {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if err := e.Shell(cctx, m.Existing.Up, powerEnv(name, m), s.Log); err != nil {
			return config.Errf("Try the command by hand, or change it: salvo set "+name+" up='...'",
				"The start command of %s failed: %v", name, err)
		}
		s.Detail("with %s", m.Existing.Up)
		return nil
	}); err != nil {
		return err
	}
	return e.step(name, "boot", "Waiting for "+name+" to boot|Booted", func(s *Step) error {
		took, ok := e.waitPort(ctx, m, true, bootWait)
		if !ok {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return config.Errf("Check that the start command works: "+m.Existing.Up,
				"%s did not answer within %s of its start.", name, Span(bootWait))
		}
		s.Detail("its SSH port answered after %s", Span(took))
		return nil
	})
}

// poweroffScript turns the server off a moment after the SSH session ended,
// so that the session closes cleanly.
const poweroffScript = `nohup sh -c 'sleep 2; systemctl poweroff' >/dev/null 2>&1 &`

// downExisting turns off a server of the user's own.
func (e *Engine) downExisting(ctx context.Context, name string, m *config.Machine, o DownOptions) (*DownResult, error) {
	start := e.Now()
	res := &DownResult{Machine: name}
	if err := e.Reach(ctx, m.Existing.Address, sshPort(m)); err != nil {
		res.WasOff = true
		UpdateState(name, func(st *LocalState) { st.Server, st.Status = nil, nil })
		return res, nil
	}
	done, err := e.beginOp(name, "down")
	if err != nil {
		return nil, err
	}
	defer done()
	srv := existingServer(name, m)
	box := e.Dial(DialSpec{Kind: provider.Existing, Machine: name, Server: srv})
	defer box.Close()

	if !o.Force {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		st, serr := box.Status(cctx)
		cancel()
		if serr == nil {
			if work := workOf(st); len(work) > 0 {
				return nil, config.Errf("Wait for it to finish, or turn it off anyway: salvo down "+name+" --force",
					"%s is working: %s.", name, strings.Join(work, "; ")).WithCode(config.CodeBusy)
			}
		}
	}

	if err := e.step(name, "poweroff", "Turning off "+name+"|Turned off "+name, func(s *Step) error {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if cmd := strings.TrimSpace(m.Existing.Down); cmd != "" {
			if err := e.Shell(cctx, cmd, powerEnv(name, m), s.Log); err != nil {
				return config.Errf("Try the command by hand, or change it: salvo set "+name+" down='...'",
					"The stop command of %s failed: %v", name, err)
			}
			s.Detail("with %s", cmd)
			return nil
		}
		if m.Existing.WatchOnly {
			return config.Errf("Give Salvo a stop command: salvo set "+name+" down='<command>'",
				"Salvo only watches %s, so it cannot turn it off by itself.", name)
		}
		if err := box.Run(cctx, Script{Body: poweroffScript}); err != nil {
			return fmt.Errorf("the server did not take the poweroff: %w", err)
		}
		s.Detail("systemctl poweroff on the server")
		return nil
	}); err != nil {
		return nil, err
	}

	if err := e.step(name, "quiet", "Waiting for "+name+" to shut down|Shut down", func(s *Step) error {
		took, ok := e.waitPort(ctx, m, false, poweroffWait)
		if !ok {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return config.Errf("Look at it: salvo ssh "+name, "%s still answers %s after the poweroff.", name, Span(poweroffWait))
		}
		s.Detail("its SSH port went quiet after %s", Span(took))
		return nil
	}); err != nil {
		return nil, err
	}
	if m.Existing.Down == "" {
		switch m.Existing.Cloud {
		case "azure":
			e.warn(name, "Let Salvo deallocate it instead: salvo set "+name+" down='az vm deallocate --ids <id>'",
				"Azure bills a VM that was shut down from inside until it is deallocated.")
		case "hetzner":
			e.note(name, "Hetzner bills a server that is off. Only deleting it stops the bill.")
		}
	}
	end := e.Now()
	UpdateState(name, func(st *LocalState) { st.Server, st.Status, st.LastDown = nil, nil, end })
	res.Seconds = end.Sub(start).Seconds()
	return res, nil
}

// workOf lists the work that `salvo down` does not cut off without --force.
func workOf(st *agentapi.Status) []string {
	var work []string
	for _, r := range st.Idle.Reasons {
		if workReasons[r.Kind] {
			work = append(work, r.Detail)
		}
	}
	return work
}

// Power is what Salvo proposes for the start and stop of a server of the
// user's own, with the words that explain it.
type Power struct {
	Up    string
	Down  string
	Notes []string
	// Missing says why there is no start command.
	Missing string
}

func (p Power) report(e *Engine, name string) {
	if p.Up != "" {
		e.note(name, "Salvo starts it when it is off with: %s", p.Up)
	}
	if p.Down != "" {
		e.note(name, "Salvo stops it with: %s", p.Down)
	}
	for _, n := range p.Notes {
		e.note(name, "%s", n)
	}
	if p.Up == "" && p.Missing != "" {
		e.note(name, "%s", p.Missing)
	}
}

// What a cloud can call a server, and nothing else. The names come from the
// server, and they go into a command that runs in a shell on this computer.
// None of them can start with "-", so none can become an option.
var (
	cloudNameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)                               // a Google instance or zone
	gcpProjectRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{1,60}[a-z0-9](:[a-z][a-z0-9-]{1,40})?$`) // also example.com:project
	azureNameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)
	azureGroupRE = regexp.MustCompile(`^[A-Za-z0-9_(][A-Za-z0-9._()-]{0,89}$`)
	uuidRE       = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	numberRE     = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// checkPower empties the facts for SuggestPower that do not look like what
// they should be. A server that lies about its name gets no start command.
func (p *Probe) checkPower() {
	ok := true
	switch p.Cloud {
	case "gcp":
		ok = cloudNameRE.MatchString(p.Instance) && cloudNameRE.MatchString(p.Zone) && gcpProjectRE.MatchString(p.Project)
	case "azure":
		ok = azureNameRE.MatchString(p.Instance) && azureGroupRE.MatchString(p.Group) && uuidRE.MatchString(p.Project)
	case "hetzner":
		ok = numberRE.MatchString(p.Instance)
	}
	if !ok {
		p.Instance, p.Project, p.Group = "", "", ""
	}
	if hw, err := ParseMAC(p.MAC); err == nil {
		p.MAC = hw.String()
	} else {
		p.MAC = ""
	}
	if ip, n, err := net.ParseCIDR(p.LAN); err == nil {
		ones, _ := n.Mask.Size()
		p.LAN = ip.String() + "/" + strconv.Itoa(ones)
	} else {
		p.LAN = ""
	}
}

// word is s as one word of a shell command, in quotes only when it needs them.
func word(s string) string {
	if plainWordRE.MatchString(s) {
		return s
	}
	return remote.Quote(s)
}

var plainWordRE = regexp.MustCompile(`^[A-Za-z0-9/._:-]+$`)

// SuggestPower proposes start and stop commands from what the probe found.
// nets are the IPv4 networks of this computer.
func SuggestPower(probe *Probe, nets []*net.IPNet) Power {
	var w Power
	checked := *probe
	p := &checked
	p.checkPower()
	switch p.Cloud {
	case "gcp":
		if p.Instance != "" && p.Zone != "" && p.Project != "" {
			w.Up = "gcloud compute instances start " + word(p.Instance) + " --zone " + word(p.Zone) + " --project " + word(p.Project) + " --quiet"
			// A poweroff from inside stops the VM, and Google stops billing its processors.
			return w
		}
	case "azure":
		if p.Instance != "" && p.Group != "" && p.Project != "" {
			id := "/subscriptions/" + p.Project + "/resourceGroups/" + p.Group + "/providers/Microsoft.Compute/virtualMachines/" + p.Instance
			id = word(id)
			w.Up = "az vm start --ids " + id
			// A poweroff from inside leaves the VM allocated, and billed.
			w.Down = "az vm deallocate --ids " + id
			return w
		}
	case "hetzner":
		if p.Instance != "" {
			w.Up = "hcloud server poweron " + p.Instance
			w.Notes = append(w.Notes, "Hetzner bills a server that is off. Only deleting it stops the bill.")
			return w
		}
	}
	if p.MAC == "" || p.Cloud != "" {
		w.Missing = "Salvo found no way to start it when it is off. Give it one: salvo set <machine> up='<command>'"
		return w
	}
	wol := "salvo wol " + p.MAC
	switch {
	case p.WOL == "d":
		w.Missing = "Its network card can wake it (Wake-on-LAN), but that is off: turn it on in the firmware, or with `sudo ethtool -s <card> wol g`. Then: salvo set <machine> up='" + wol + "'"
	case sameLAN(p.LAN, nets):
		w.Up = wol
		w.Notes = append(w.Notes, "That works while this computer is on the same network. From elsewhere, send it through a computer there that is always on: salvo set <machine> up='"+wol+" --via <ssh host>'")
	default:
		w.Missing = "It can wake by Wake-on-LAN, from a computer on its network (" + p.LAN + "). Name one that is always on: salvo set <machine> up='" + wol + " --via <ssh host>'"
	}
	return w
}

// sameLAN reports whether lan (192.168.1.20/24) is one of the networks.
func sameLAN(lan string, nets []*net.IPNet) bool {
	ip, _, err := net.ParseCIDR(lan)
	if err != nil || !ip.IsPrivate() {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// localNetworks are the IPv4 networks of this computer.
func localNetworks() []*net.IPNet {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []*net.IPNet
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			out = append(out, n)
		}
	}
	return out
}

// ParseMAC reads a hardware address such as 00:00:5e:00:53:01.
func ParseMAC(s string) (net.HardwareAddr, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(hw) != 6 {
		return nil, config.Errf("Example: salvo wol 00:00:5e:00:53:01", "%q is not a hardware address.", s)
	}
	return hw, nil
}

// MagicPacket is the Wake-on-LAN packet: six bytes of 0xff, then the
// hardware address sixteen times.
func MagicPacket(hw net.HardwareAddr) []byte {
	p := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		p = append(p, 0xff)
	}
	for i := 0; i < 16; i++ {
		p = append(p, hw...)
	}
	return p
}

// WakeOnLAN sends the magic packet to every IPv4 network of this computer.
func WakeOnLAN(hw net.HardwareAddr) error {
	packet := MagicPacket(hw)
	targets := []string{"255.255.255.255"}
	for _, n := range localNetworks() {
		if !n.IP.IsPrivate() {
			continue
		}
		b := make(net.IP, 4)
		ip4, mask := n.IP.To4(), n.Mask
		if len(mask) == 16 {
			mask = mask[12:]
		}
		for i := range b {
			b[i] = ip4[i] | ^mask[i]
		}
		targets = append(targets, b.String())
	}
	sent := 0
	var last error
	for _, t := range targets {
		for _, port := range []string{"9", "7"} {
			conn, err := net.Dial("udp4", net.JoinHostPort(t, port))
			if err != nil {
				last = err
				continue
			}
			if _, err := conn.Write(packet); err != nil {
				last = err
			} else {
				sent++
			}
			conn.Close()
		}
	}
	if sent == 0 {
		return fmt.Errorf("no packet went out: %v", last)
	}
	return nil
}

// WakeOnLANScript sends the magic packet from another Linux or macOS
// computer, for `salvo wol --via`. It uses wakeonlan or etherwake when the
// computer has them, and Python otherwise.
func WakeOnLANScript(hw net.HardwareAddr) string {
	mac := hw.String()
	hexPacket := hex.EncodeToString(MagicPacket(hw))
	return `set -e
if command -v wakeonlan >/dev/null 2>&1; then exec wakeonlan ` + mac + `; fi
if command -v python3 >/dev/null 2>&1; then
  exec python3 -c 'import socket,sys
p = bytes.fromhex(sys.argv[1])
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
s.sendto(p, ("255.255.255.255", 9))
print("Sent a magic packet to ` + mac + `")' ` + hexPacket + `
fi
if command -v etherwake >/dev/null 2>&1 && sudo -n true 2>/dev/null; then exec sudo -n etherwake ` + mac + `; fi
echo "This computer has neither wakeonlan nor python3 to send the packet." >&2
exit 1
`
}
