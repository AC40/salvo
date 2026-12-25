package engine

// Servers that Salvo did not make.
//
// `salvo add <ssh host>` takes a server the user has already, for example a
// cloud server that runs all the time, and puts it next to the Salvo
// machines: the same list, the same live view of load and coding agents, the
// same tool setup and sign-ins. Salvo is a guest there:
//
//   - It logs in once through the user's own SSH config, adds its own key for
//     the same account, and pins the host key that it read over that login.
//   - It installs the agent, which only watches (see internal/agent/existing.go).
//   - It installs the tools that are missing, and leaves alone the ones that
//     were there before (config.Existing.Found).
//   - It never deletes the server and makes nothing in a cloud account. No
//     cloud account is needed.
//   - A server whose SSH port does not answer counts as off. Salvo starts it
//     only with a command the user gave or agreed to (config.Existing.Up),
//     and stops it with config.Existing.Down or `systemctl poweroff` (see
//     power.go).
//   - `salvo rm` takes the agent and Salvo's key off again and forgets the
//     machine. The server and its files stay.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/tools"
)

// IsExisting reports whether the machine is a server that Salvo did not make.
func IsExisting(m *config.Machine) bool { return m != nil && m.Existing != nil }

// ToolIDs is the tool list of a machine as it is installed: with the
// built-in tools on a Salvo machine, exactly as given on an existing server.
func ToolIDs(m *config.Machine) []string {
	if IsExisting(m) {
		ids, _ := tools.Clean(m.Tools)
		return ids
	}
	ids, _ := tools.Normalize(m.Tools)
	return ids
}

// managedToolIDs are the tools whose setup Salvo runs: on an existing server
// only the ones that were not there before Salvo came.
func managedToolIDs(m *config.Machine) []string {
	ids := ToolIDs(m)
	if !IsExisting(m) {
		return ids
	}
	found := map[string]bool{}
	for _, f := range m.Existing.Found {
		found[f] = true
	}
	var out []string
	for _, id := range ids {
		if !found[id] {
			out = append(out, id)
		}
	}
	return out
}

// SetupToolIDs are the tools whose Setup part runs after a login.
func SetupToolIDs(m *config.Machine) []string { return managedToolIDs(m) }

// existingServer is the server of an existing machine, as the rest of the
// engine sees servers.
func existingServer(name string, m *config.Machine) *provider.Server {
	x := m.Existing
	return &provider.Server{
		ID: "existing-" + name, Name: name, Machine: name, Role: provider.RoleServer,
		Location: x.Zone, Type: x.Type, Arch: m.Arch, Status: provider.ServerRunning,
		PublicIP: x.Address, SSHUser: m.User, SSHPort: x.Port,
	}
}

var errExisting = errors.New("Salvo did not make this server, so it does not change it in the cloud")

// existingProvider stands in for a cloud for an existing machine. It knows
// one server and refuses every change. The server is there when its SSH port
// answers; when it does not, Salvo takes it to be off.
type existingProvider struct {
	name  string
	m     *config.Machine
	reach func(ctx context.Context, host string, port int) error
}

func (p existingProvider) Kind() provider.Kind { return provider.Existing }
func (p existingProvider) Check(context.Context) (*provider.Account, error) {
	return &provider.Account{ID: p.name, Name: p.m.Existing.CloudTitle()}, nil
}
func (p existingProvider) Locations(context.Context) ([]provider.Location, error) { return nil, nil }
func (p existingProvider) Offers(context.Context, string) ([]provider.Offer, error) {
	return nil, nil
}
func (p existingProvider) VolumeMonthly(context.Context, string) (float64, error) { return 0, nil }
func (p existingProvider) Prepare(context.Context, string) error                  { return errExisting }
func (p existingProvider) EnsureVolume(context.Context, provider.VolumeSpec) (*provider.Volume, bool, error) {
	return nil, false, errExisting
}
func (p existingProvider) GetVolume(context.Context, string, string) (*provider.Volume, error) {
	return nil, provider.ErrNotFound
}
func (p existingProvider) ResizeVolume(context.Context, string, string, int) error {
	return errExisting
}
func (p existingProvider) DeleteVolume(context.Context, string, string) error { return errExisting }
func (p existingProvider) CreateServer(context.Context, provider.ServerSpec) (*provider.Server, error) {
	return nil, errExisting
}
func (p existingProvider) GetServer(ctx context.Context, _, _ string) (*provider.Server, error) {
	if p.reach != nil {
		if err := p.reach(ctx, p.m.Existing.Address, sshPort(p.m)); err != nil {
			return nil, provider.ErrNotFound
		}
	}
	return existingServer(p.name, p.m), nil
}
func (p existingProvider) StopServer(context.Context, string, string) error   { return errExisting }
func (p existingProvider) DeleteServer(context.Context, string, string) error { return errExisting }
func (p existingProvider) CapturePrep() string                                { return "" }
func (p existingProvider) CaptureImage(context.Context, string, string, provider.ImageSpec) (*provider.Image, error) {
	return nil, errExisting
}
func (p existingProvider) Images(context.Context, string) ([]provider.Image, error) { return nil, nil }
func (p existingProvider) DeleteImage(context.Context, string) error                { return errExisting }
func (p existingProvider) SelfDestructSecrets(context.Context) (map[string]string, error) {
	return nil, nil
}
func (p existingProvider) Inventory(context.Context) (*provider.Inventory, error) {
	return &provider.Inventory{}, nil
}

// refuseExisting is the error for a command that would resize or keep a
// server that Salvo did not make.
func refuseExisting(name, what string) error {
	return config.Errf("Do that in the console of its cloud, or on the server.",
		"%s is a server of your own: Salvo watches it but does not %s it.", name, what)
}

// Probe is what Salvo learns about a server before it adds it.
type Probe struct {
	// SSHHost is what the user gave: a host of their SSH config, a name, or user@address.
	SSHHost string `json:"ssh_host"`
	// Address, User and Port are what ssh resolved from the user's config.
	Address  string  `json:"address"`
	User     string  `json:"user"`
	Port     int     `json:"port"`
	Home     string  `json:"home"`
	Hostname string  `json:"hostname"`
	OS       string  `json:"os"`
	Arch     string  `json:"arch"`
	CPUs     int     `json:"cpus"`
	MemGB    float64 `json:"mem_gb"`
	Cloud    string  `json:"cloud,omitempty"`
	Type     string  `json:"type,omitempty"`
	Zone     string  `json:"zone,omitempty"`
	// Sudo is true when the account may use sudo without a password, or is root.
	Sudo bool `json:"sudo"`
	// Systemd is false on a server without systemd. Salvo needs it.
	Systemd bool `json:"systemd"`
	// SalvoRole is the role of a Salvo agent that is on the server already.
	SalvoRole    string `json:"salvo_role,omitempty"`
	SalvoMachine string `json:"salvo_machine,omitempty"`
	// HostKey is the server's ed25519 host key, read over the user's login.
	HostKey string `json:"-"`
	// Instance, Project and Group name the server in its cloud, from the
	// cloud's metadata service: for the start and stop commands.
	Instance string `json:"instance,omitempty"`
	Project  string `json:"project,omitempty"`
	Group    string `json:"group,omitempty"`
	// MAC and LAN are the hardware address and the IPv4 network
	// (192.168.1.20/24) of the card with the default route. WOL is what
	// ethtool says about Wake-on-LAN: "g" is on, "d" is off, empty is unknown.
	MAC string `json:"mac,omitempty"`
	LAN string `json:"lan,omitempty"`
	WOL string `json:"wol,omitempty"`
}

// probeScript prints facts as key=value lines. It needs nothing but a POSIX shell.
const probeScript = `exec 2>/dev/null
echo "user=$(id -un)"
echo "uid=$(id -u)"
echo "home=$HOME"
echo "hostname=$(hostname -s || hostname)"
echo "kernel=$(uname -s)"
echo "machine=$(uname -m)"
echo "cpus=$(nproc)"
echo "mem_kb=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)"
if [ -r /etc/os-release ]; then . /etc/os-release; echo "os=$PRETTY_NAME"; fi
[ -d /run/systemd/system ] && echo systemd=1
if [ "$(id -u)" = 0 ] || sudo -n true; then echo sudo=1; fi
echo "vendor=$(cat /sys/class/dmi/id/sys_vendor) $(cat /sys/class/dmi/id/product_name)"
if [ -r /etc/salvo/machine.json ]; then
  echo "salvo_role=$(sed -n 's/.*"role": *"\([a-z]*\)".*/\1/p' /etc/salvo/machine.json | head -n1)"
  echo "salvo_machine=$(sed -n 's/.*"name": *"\([^"]*\)".*/\1/p' /etc/salvo/machine.json | head -n1)"
fi
md() { curl -fsS -m 2 "$@"; }
# The firmware names the cloud. A server that is in none of the three does not
# wait for metadata services that are not there.
cloud=
case "$(cat /sys/class/dmi/id/sys_vendor /sys/class/dmi/id/product_name | tr 'A-Z' 'a-z')" in
  *google*) cloud=gcp ;;
  *microsoft*) cloud=azure ;;
  *hetzner*) cloud=hetzner ;;
esac
if [ "$cloud" = gcp ] && md -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/zone >/tmp/.salvo-probe.$$; then
  echo cloud=gcp
  echo "zone=$(sed 's#.*/##' /tmp/.salvo-probe.$$)"
  echo "type=$(md -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/machine-type | sed 's#.*/##')"
  echo "instance=$(md -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/instance/name)"
  echo "project=$(md -H Metadata-Flavor:Google http://metadata.google.internal/computeMetadata/v1/project/project-id)"
elif [ "$cloud" = azure ] && md -H Metadata:true 'http://169.254.169.254/metadata/instance/compute?api-version=2021-02-01' >/tmp/.salvo-probe.$$; then
  echo cloud=azure
  echo "zone=$(sed -n 's/.*"location":"\([^"]*\)".*/\1/p' /tmp/.salvo-probe.$$)"
  echo "type=$(sed -n 's/.*"vmSize":"\([^"]*\)".*/\1/p' /tmp/.salvo-probe.$$)"
  az() { md -H Metadata:true "http://169.254.169.254/metadata/instance/compute/$1?api-version=2021-02-01&format=text"; }
  echo "instance=$(az name)"
  echo "project=$(az subscriptionId)"
  echo "group=$(az resourceGroupName)"
elif [ "$cloud" = hetzner ] && md http://169.254.169.254/hetzner/v1/metadata >/tmp/.salvo-probe.$$; then
  echo cloud=hetzner
  echo "zone=$(sed -n 's/^availability-zone: *//p' /tmp/.salvo-probe.$$)"
  echo "instance=$(sed -n 's/^instance-id: *//p' /tmp/.salvo-probe.$$)"
fi
rm -f /tmp/.salvo-probe.$$
dev=$(ip route show default | awk '{for (i = 1; i < NF; i++) if ($i == "dev") {print $(i+1); exit}}')
if [ -n "$dev" ]; then
  echo "mac=$(cat /sys/class/net/$dev/address)"
  echo "lan=$(ip -4 -o addr show dev $dev | awk '{print $4; exit}')"
  if command -v ethtool >/dev/null; then
    echo "wol=$(sudo -n ethtool $dev | sed -n 's/^[[:space:]]*Wake-on: *//p')"
  fi
fi
echo "hostkey=$(cat /etc/ssh/ssh_host_ed25519_key.pub)"
`

// sshG reads what the user's SSH config says about a host.
func sshG(ctx context.Context, host string) (address, user string, port int, err error) {
	out, err := exec.CommandContext(ctx, "ssh", "-G", host).Output()
	if err != nil {
		return "", "", 0, config.Errf("Try it by hand: ssh "+host, "ssh cannot read its config for %q: %v", host, err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		switch k {
		case "hostname":
			address = v
		case "user":
			user = v
		case "port":
			port, _ = strconv.Atoi(v)
		}
	}
	return address, user, port, nil
}

// ProbeExisting logs in through the user's own SSH config and looks at the server.
// With watchOnly the account needs no sudo, because Salvo installs nothing.
func (e *Engine) ProbeExisting(ctx context.Context, sshHost string, watchOnly bool) (*Probe, error) {
	sshHost = strings.TrimSpace(sshHost)
	if sshHost == "" || strings.ContainsAny(sshHost, " \t'\"`;$") || strings.HasPrefix(sshHost, "-") {
		return nil, config.Errf("Give the name from your SSH config, or user@address.", "%q is not an SSH host.", sshHost)
	}
	address, user, port, err := sshG(ctx, sshHost)
	if err != nil {
		return nil, err
	}
	t := remote.Target{Host: sshHost, Config: true}
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	out, err := t.Output(cctx, "sh -s", remote.Opts{Stdin: strings.NewReader(probeScript)})
	if err != nil {
		msg := err.Error()
		var re *remote.Error
		if errors.As(err, &re) && strings.TrimSpace(re.Stderr) != "" {
			msg = strings.TrimSpace(re.Stderr)
		}
		return nil, config.Errf("Salvo logs in the way `ssh "+sshHost+"` does. Make that work without a password prompt first.",
			"Salvo could not log in to %s: %s", sshHost, msg)
	}
	p := &Probe{SSHHost: sshHost, Address: address, User: user, Port: port}
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv[k] = strings.TrimSpace(v)
		}
	}
	if kv["user"] != "" {
		p.User = kv["user"]
	}
	p.Home, p.Hostname, p.OS = kv["home"], kv["hostname"], kv["os"]
	p.CPUs, _ = strconv.Atoi(kv["cpus"])
	if kb, err := strconv.ParseFloat(kv["mem_kb"], 64); err == nil {
		p.MemGB = float64(int(kb/1024/1024*10+0.5)) / 10
	}
	switch kv["machine"] {
	case "x86_64", "amd64":
		p.Arch = provider.ArchAMD64
	case "aarch64", "arm64":
		p.Arch = provider.ArchARM64
	default:
		p.Arch = kv["machine"]
	}
	p.Sudo, p.Systemd = kv["sudo"] == "1", kv["systemd"] == "1"
	p.Cloud, p.Zone, p.Type = kv["cloud"], kv["zone"], kv["type"]
	if p.Cloud == "" {
		v := strings.ToLower(kv["vendor"])
		switch {
		case strings.Contains(v, "amazon"):
			p.Cloud = "aws"
		case strings.Contains(v, "digitalocean"):
			p.Cloud = "digitalocean"
		}
	}
	p.SalvoRole, p.SalvoMachine = kv["salvo_role"], kv["salvo_machine"]
	p.Instance, p.Project, p.Group = kv["instance"], kv["project"], kv["group"]
	p.MAC, p.LAN, p.WOL = strings.ToLower(kv["mac"]), kv["lan"], kv["wol"]
	p.checkPower()
	if f := strings.Fields(kv["hostkey"]); len(f) >= 2 && f[0] == "ssh-ed25519" {
		p.HostKey = f[0] + " " + f[1]
	}

	badUser := config.ValidExistingUser(p.User)
	switch {
	case kv["kernel"] != "Linux":
		return p, config.Errf("", "%s runs %s. Salvo needs Linux.", sshHost, orText(kv["kernel"], "an unknown system"))
	case badUser != nil:
		// The name goes into a hint below that the user may paste into a shell.
		return p, badUser
	case !p.Systemd:
		return p, config.Errf("", "%s has no systemd. Salvo's agent runs as a systemd service.", sshHost)
	case p.Arch != provider.ArchAMD64 && p.Arch != provider.ArchARM64 && !watchOnly:
		return p, config.Errf("Salvo can still watch it: salvo add "+sshHost+" --watch-only", "%s has the processor type %s. Salvo runs on x86_64 and arm64.", sshHost, p.Arch)
	case !p.Sudo && !watchOnly:
		return p, config.Errf("Allow it on the server, then add it again:\n  echo '"+p.User+" ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/90-salvo-"+strings.ReplaceAll(p.User, ".", "-")+"\nOr let Salvo only watch it, which needs no sudo: salvo add "+sshHost+" --watch-only",
			"The account %s on %s needs sudo without a password. Salvo installs its agent and your tools as root.", p.User, sshHost)
	case p.SalvoRole != "" && p.SalvoRole != agentapi.RoleExisting:
		hint := "See the machines of your cloud account that this computer does not know: salvo doctor"
		if config.ValidName(p.SalvoMachine) == nil {
			hint = "To use it here: salvo adopt " + p.SalvoMachine
		}
		return p, config.Errf(hint, "%s is the Salvo machine %q already.", sshHost, p.SalvoMachine)
	case p.HostKey == "":
		return p, config.Errf("", "%s has no ed25519 host key in /etc/ssh. Salvo pins that key.", sshHost)
	}
	return p, nil
}

// AddOptions change `salvo add`.
type AddOptions struct {
	// Tools is the tool list. Nil means: the tools that are there already,
	// and the defaults of a new machine.
	Tools []string
	Note  string
	// WatchOnly installs nothing on the server: no agent, no tools.
	WatchOnly bool
	// AskPower lets the user say yes or no to the start and stop commands
	// that Salvo made from what the server says about itself. They run on
	// this computer. Nil takes them, and Salvo shows them as a note.
	AskPower func(Power) (bool, error)
}

// SuggestName turns an SSH host into a machine name.
func SuggestName(sshHost string) string {
	h := sshHost
	if _, after, ok := strings.Cut(h, "@"); ok {
		h = after
	}
	h, _, _ = strings.Cut(h, ".")
	h = strings.ToLower(h)
	var b strings.Builder
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 24 {
		s = s[:24]
	}
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = "server-" + s
	}
	return strings.Trim(s, "-")
}

// AddExisting adds a server that Salvo did not make, and sets it up.
func (e *Engine) AddExisting(ctx context.Context, name, sshHost string, o AddOptions) (*UpResult, error) {
	if err := config.ValidName(name); err != nil {
		return nil, config.Errf("Give another name with --name.", "%v.", err)
	}
	if old, ok := e.Cfg.Machines[name]; ok {
		if !IsExisting(old) || old.Existing.SSHHost != sshHost {
			return nil, config.Errf("Give another name with --name.", "A machine named %q exists already.", name)
		}
		if o.WatchOnly && !old.Existing.WatchOnly {
			return nil, config.Errf("Take it off first: salvo rm "+name+". The server and its files stay.",
				"%s has Salvo's agent already, and that watches it too.", name)
		}
	}

	var p *Probe
	if err := e.step(name, "probe", "Logging in with your SSH config|Logged in with your SSH config", func(s *Step) error {
		var err error
		p, err = e.ProbeExisting(ctx, sshHost, o.WatchOnly)
		if err != nil {
			return err
		}
		where := p.OS
		if p.Cloud != "" {
			where += ", " + (&config.Existing{Cloud: p.Cloud}).CloudTitle()
			if p.Type != "" {
				where += " " + p.Type
			}
		}
		s.Detail("%s@%s · %s · %d CPUs, %s GB", p.User, p.Hostname, where, p.CPUs, trimFloat(p.MemGB))
		return nil
	}); err != nil {
		return nil, err
	}

	if err := e.step(name, "key", "Adding Salvo's key to "+p.User+"@"+sshHost+"|Added Salvo's key to "+p.User+"@"+sshHost, func(s *Step) error {
		key, err := remote.EnsureKey(config.KeyPath(), "salvo")
		if err != nil {
			return fmt.Errorf("cannot make Salvo's SSH key: %w", err)
		}
		f := strings.Fields(key)
		body := f[0] + " " + f[1]
		script := `set -e
umask 077
mkdir -p "$HOME/.ssh"
touch "$HOME/.ssh/authorized_keys"
` + addKeyScript(body, key)
		t := remote.Target{Host: sshHost, Config: true}
		if err := t.Run(ctx, "sh -s", remote.Opts{Stdin: strings.NewReader(script)}); err != nil {
			return err
		}
		// The host key was read over the user's own, checked login. Pin it
		// under the machine's name, as for every Salvo machine.
		if err := pinHostKey(name, p.HostKey); err != nil {
			return err
		}
		s.Detail("for the account %s; your own login stays as it is", p.User)
		return nil
	}); err != nil {
		return nil, err
	}

	m := config.Machine{
		Location: p.Zone, Arch: p.Arch, User: p.User, Note: o.Note,
		Existing: &config.Existing{
			SSHHost: sshHost, Address: p.Address, Home: p.Home,
			Cloud: p.Cloud, Type: p.Type, Zone: p.Zone, Arch: p.Arch, MAC: p.MAC,
			LAN: lanAddress(p), WatchOnly: o.WatchOnly,
		},
	}
	if o.WatchOnly {
		// Watching is all that such a server is here for.
		o.Tools, m.Existing.Found, m.Alerts = []string{}, []string{}, true
	}
	if p.Port != 0 && p.Port != 22 {
		m.Existing.Port = p.Port
	}
	power := SuggestPower(p, localNetworks())
	if o.AskPower != nil && (power.Up != "" || power.Down != "") && !e.hasPower(name) {
		ok, err := o.AskPower(power)
		if err != nil {
			return nil, err
		}
		if !ok {
			power = Power{Missing: "Salvo has no command to start it when it is off. Give it one: salvo set " + name + " up='<command>'"}
		}
	}
	m.Existing.Up, m.Existing.Down = power.Up, power.Down
	if old, ok := e.Cfg.Machines[name]; ok && IsExisting(old) {
		// Adding the same server again keeps what Salvo knew, and the
		// commands that the user chose.
		m.Services, m.Alerts = old.Services, old.Alerts
		if !old.Existing.WatchOnly {
			m.Existing.Found = old.Existing.Found
		}
		if old.Existing.Up != "" || old.Existing.Down != "" {
			m.Existing.Up, m.Existing.Down = old.Existing.Up, old.Existing.Down
			power = Power{}
		}
		if o.Tools == nil && !old.Existing.WatchOnly {
			o.Tools = old.Tools
		}
		if m.Note == "" {
			m.Note = old.Note
		}
	}
	if o.Tools != nil {
		valid, unknown := tools.Clean(o.Tools)
		if len(unknown) > 0 {
			return nil, config.Errf("See the catalog: salvo tools", "Salvo does not know these tools: %s.", strings.Join(unknown, ", "))
		}
		m.Tools = valid
	}
	e.Cfg.Machines[name] = &m
	if len(e.Cfg.Machines) == 1 {
		e.Cfg.Settings.DefaultMachine = name
	}
	if err := e.Cfg.Save(); err != nil {
		return nil, err
	}
	if err := WriteSSHConfig(e.Cfg); err != nil {
		e.warn(name, "", "The SSH config was not written: %v", err)
	}
	power.report(e, name)
	return e.Up(ctx, name, UpOptions{defaultTools: o.Tools == nil, noWake: true})
}

// hasPower reports whether the machine has a start or stop command already.
func (e *Engine) hasPower(name string) bool {
	m, ok := e.Cfg.Machines[name]
	return ok && IsExisting(m) && (m.Existing.Up != "" || m.Existing.Down != "")
}

// pinHostKey writes the host key of a machine into Salvo's known_hosts.
func pinHostKey(machine, key string) error {
	path := config.KnownHostsPath()
	return flock.With(path, func() error {
		dropHostKey(machine)
		old, _ := os.ReadFile(path)
		if len(old) > 0 && old[len(old)-1] != '\n' {
			old = append(old, '\n')
		}
		line := HostAlias(machine) + " " + key + "\n"
		return flock.WriteFile(path, append(old, []byte(line)...), 0o600)
	})
}

// upExisting connects to an existing server and brings it to the ready
// state: agent, watch, tools. It never starts the server.
func (e *Engine) upExisting(ctx context.Context, name string, m *config.Machine, o UpOptions) (*UpResult, error) {
	start := e.Now()
	if o.Size != "" || o.Spot != nil {
		return nil, refuseExisting(name, "resize")
	}
	done, err := e.beginOp(name, "up")
	if err != nil {
		return nil, err
	}
	defer done()
	res := &UpResult{AlreadyUp: true}
	srv := existingServer(name, m)

	if err := e.Reach(ctx, m.Existing.Address, sshPort(m)); err != nil {
		if o.noWake {
			// Salvo was logged in a moment ago. It does not run a command
			// on this computer because a server it hardly knows went quiet.
			return nil, config.Errf("Look at it, then connect: salvo up "+name,
				"%s took Salvo's key, but its SSH port does not answer any more.", name)
		}
		if err := e.wakeExisting(ctx, name, m); err != nil {
			return nil, err
		}
		res.AlreadyUp = false
	}

	box := e.Dial(DialSpec{Kind: provider.Existing, Machine: name, Server: srv})
	defer box.Close()

	if err := e.step(name, "ssh", "Connecting to "+name+"|Connected to "+name, func(s *Step) error {
		if err := box.WaitReady(ctx, 45*time.Second); err != nil {
			return config.Errf("Check that `ssh "+m.Existing.SSHHost+"` works, then run: salvo add "+m.Existing.SSHHost+" --name "+name,
				"%s does not answer over SSH: %v", name, err)
		}
		s.Detail("%s@%s", m.User, m.Existing.Address)
		return nil
	}); err != nil {
		return nil, err
	}

	if m.Existing.WatchOnly {
		return e.finishLight(ctx, name, m, box, srv, res, start)
	}

	attach := false
	if e.AgentBinary != nil && e.AgentVersion != "" {
		if have := box.AgentVersion(ctx); have != e.AgentVersion {
			if err := e.step(name, "agent", "Installing the agent|Installed the agent", func(s *Step) error {
				bin, err := e.AgentBinary(m.Arch)
				if err != nil {
					return err
				}
				s.Detail("%s → %s", orDash(have), e.AgentVersion)
				return box.InstallAgent(ctx, bin)
			}); err != nil {
				return nil, err
			}
			attach = true
		}
	}
	before, err := box.Status(ctx)
	if err != nil || before.Machine != name || len(before.Problems) > 0 {
		attach = true
	}
	if attach {
		if err := e.step(name, "attach", "Turning on the watch|Turned on the watch", func(s *Step) error {
			doc, _ := json.Marshal(agentapi.Machine{
				Name: name, Provider: m.Existing.Cloud, Location: m.Existing.Zone, User: m.User,
				Role: agentapi.RoleExisting, Home: m.Existing.Home, Type: m.Existing.Type,
				Idle: agentapi.IdlePolicy{Never: true}, Tools: ToolIDs(m),
			})
			body := agentapi.AgentPath + " attach <<'SALVO_ATTACH_EOF'\n" + string(doc) + "\nSALVO_ATTACH_EOF"
			if err := box.Run(ctx, Script{Body: body}); err != nil {
				return err
			}
			s.Detail("load, agents and logins; it never stops the server")
			return nil
		}); err != nil {
			return nil, err
		}
	}

	// The server is in the list now, with its load and its agents, and the
	// user could log in all along. The tools come behind that.
	res.ReadySeconds = e.Now().Sub(start).Seconds()
	e.emit(Event{Machine: name, Kind: Ready, Title: name + " is connected", Detail: "salvo ssh " + name, Seconds: res.ReadySeconds})

	// The first time: which tools are there already? Salvo leaves those alone.
	var found []agentapi.Tool
	if m.Existing.Found == nil {
		all := make([]string, 0)
		for _, t := range tools.All() {
			all = append(all, t.ID)
		}
		state := e.checkToolIDs(ctx, box, m, all)
		ids := []string{}
		for _, t := range state {
			if t.Installed {
				ids = append(ids, t.ID)
				found = append(found, t)
			}
		}
		if o.defaultTools && len(m.Tools) == 0 {
			m.Tools = mergeIDs(ids, tools.Defaults())
		}
		if err := e.updateExisting(name, func(c *config.Machine) {
			c.Existing.Found = ids
			c.Tools = m.Tools
		}); err != nil {
			return nil, err
		}
		m.Existing.Found = ids
		if len(ids) > 0 {
			e.note(name, "Found on the server: %s. Salvo leaves their setup as it is.", strings.Join(ids, ", "))
		}
	}

	if !o.reinstall {
		e.noteSetup(name, m, before)
	}
	local := LoadState(name)
	ids := ToolIDs(m)
	todo := managedToolIDs(m)
	wantHash := tools.HashOf(ids)
	if !local.ToolsReady || local.ToolsHash != wantHash {
		if before != nil && before.Setup != nil && before.Setup.Phase == agentapi.SetupRunning && before.Setup.Hash == wantHash {
			res.ToolsInstalling = true
		} else if len(todo) > 0 {
			e.handOver(ctx, box, name, agentapi.SetupRequest{
				Hash: wantHash, User: m.User,
				System: tools.HostScript(todo), Env: map[string]string{"SALVO_USER": m.User, "SALVO_HOME": m.Existing.Home},
				Tools: tools.InstallScript(todo),
			}, len(todo), res)
		} else {
			UpdateState(name, func(st *LocalState) { st.ToolsReady, st.ToolsHash = true, wantHash })
		}
	}

	toolState := found
	if toolState == nil || !res.ToolsInstalling {
		toolState = e.checkTools(ctx, box, m)
	}
	if res.ToolsInstalling {
		res.NeedLogin = expectedLogins(ids, toolState)
	} else {
		res.NeedLogin = tools.NeedLogin(toolState)
	}
	status, err := box.Status(ctx)
	if err != nil {
		return nil, config.Errf("Look at it: salvo ssh "+name+" --root journalctl -u salvo-agent", "The agent on %s does not answer: %v", name, err)
	}
	status.Tools = toolState
	UpdateState(name, func(st *LocalState) {
		if st.Op != nil && st.Op.PID == os.Getpid() {
			st.Op = nil
		}
		st.Server, st.Status, st.StatusAt, st.LastUp = srv, status, e.Now(), e.Now()
		st.Tools = toolState
		if status.Network.TailscaleName != "" {
			st.TailscaleName = status.Network.TailscaleName
		}
		st.LastUpSeconds = res.ReadySeconds
	})
	if err := WriteSSHConfig(e.Cfg); err != nil {
		e.warn(name, "", "The SSH config was not written: %v", err)
	}
	acc := &config.Account{Kind: provider.Existing}
	res.View = e.buildView(name, m, acc, srv, status, nil)
	res.View.Services = e.servicesOf(name, m)
	res.Seconds = e.Now().Sub(start).Seconds()
	return res, nil
}

// updateExisting changes the saved config of a machine.
func (e *Engine) updateExisting(name string, fn func(m *config.Machine)) error {
	m, ok := e.Cfg.Machines[name]
	if !ok {
		return nil
	}
	fn(m)
	return e.Cfg.Save()
}

func mergeIDs(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range [][]string{a, b} {
		for _, id := range l {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	ids, _ := tools.Clean(out)
	return ids
}

// removeExisting takes Salvo off a server it did not make, and forgets the
// machine. The server and its files stay.
func (e *Engine) removeExisting(ctx context.Context, name string, m *config.Machine) error {
	_ = e.step(name, "detach", "Taking the agent and Salvo's key off "+name+"|Took the agent and Salvo's key off "+name, func(s *Step) error {
		srv := existingServer(name, m)
		box := e.Dial(DialSpec{Kind: provider.Existing, Machine: name, Server: srv})
		defer box.Close()
		cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		if m.Existing.WatchOnly {
			if _, err := box.UserOutput(cctx, m.User, dropKeyScript()); err != nil {
				s.Skip("the server did not answer; the line \"salvo\" stays in ~/.ssh/authorized_keys there")
				return nil
			}
			s.Detail("the server and its files stay")
			return nil
		}
		if err := box.Run(cctx, Script{Body: "if [ -x " + agentapi.AgentPath + " ]; then " + agentapi.AgentPath + " detach; fi"}); err != nil {
			s.Skip("that did not work. Still there: the agent (remove it with: sudo salvo-agent detach) and Salvo's key (the line \"salvo\" in ~/.ssh/authorized_keys)")
			return nil
		}
		if err := box.Run(cctx, Script{User: m.User, Body: dropKeyScript()}); err != nil {
			e.warn(name, "Take the line \"salvo\" out of ~/.ssh/authorized_keys there.", "Salvo's key is still on %s, and it opens the account %s.", name, m.User)
		}
		s.Detail("the server and its files stay")
		return nil
	})
	delete(e.Cfg.Machines, name)
	if e.Cfg.Settings.DefaultMachine == name {
		e.Cfg.Settings.DefaultMachine = ""
		if n := e.Cfg.MachineNames(); len(n) == 1 {
			e.Cfg.Settings.DefaultMachine = n[0]
		}
	}
	RemoveState(name)
	forgetHostKey(name)
	if err := e.Cfg.Save(); err != nil {
		return err
	}
	return WriteSSHConfig(e.Cfg)
}

// addKeyScript adds a key to the account's authorized_keys. A file whose last
// line has no end gets one first: without it, the new key would become part
// of the last line and break the key that is there.
func addKeyScript(body, key string) string {
	return `f="$HOME/.ssh/authorized_keys"
if ! grep -v '^[[:space:]]*#' "$f" | grep -qF ` + remote.Quote(body) + `; then
  if [ -s "$f" ] && [ -n "$(tail -c 1 "$f")" ]; then echo >>"$f"; fi
  printf '%s\n' ` + remote.Quote(key) + ` >>"$f"
fi
`
}

// dropKeyScript takes Salvo's key out of the account's authorized_keys.
func dropKeyScript() string {
	key, err := remote.EnsureKey(config.KeyPath(), "salvo")
	if err != nil {
		return "true"
	}
	f := strings.Fields(key)
	return dropKeyLines(f[0] + " " + f[1])
}

// dropKeyLines writes authorized_keys again without the lines of one key. It
// keeps the old file when it cannot write the whole new one (a full disk):
// half a file would lock other people out. The end status says whether the
// key is gone.
func dropKeyLines(body string) string {
	return `f="$HOME/.ssh/authorized_keys"
[ -f "$f" ] || exit 0
umask 077
t="$f.salvo-tmp"
grep -vF ` + remote.Quote(body) + ` "$f" >"$t"
if [ $? -gt 1 ] || ! cp -p "$f" "$f.salvo-old" || ! cat "$t" >"$f"; then
  [ -f "$f.salvo-old" ] && cp -p "$f.salvo-old" "$f"
  rm -f "$t" "$f.salvo-old"
  exit 1
fi
rm -f "$t" "$f.salvo-old"`
}

// SSHCandidate is a host of the user's SSH config that `salvo add` can take.
type SSHCandidate struct {
	Host string `json:"host"`
	// Address is the HostName of the entry, when it has one.
	Address string `json:"address,omitempty"`
	User    string `json:"user,omitempty"`
	// Machine is set when the host is a Salvo machine of this computer already.
	Machine string `json:"machine,omitempty"`
	// Name is the machine name that `salvo add` would give it.
	Name string `json:"name"`
}

var gitHosts = map[string]bool{"github.com": true, "gitlab.com": true, "bitbucket.org": true, "ssh.dev.azure.com": true, "codeberg.org": true}

// SSHCandidates lists the hosts of the user's SSH config, without patterns
// and without Salvo's own entries.
func (e *Engine) SSHCandidates() []SSHCandidate {
	home, _ := os.UserHomeDir()
	seen := map[string]bool{}
	var out []SSHCandidate
	var cur []int
	var read func(path string, depth int)
	read = func(path string, depth int) {
		if depth > 3 || path == config.SSHConfigPath() {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, _ := strings.Cut(strings.ReplaceAll(line, "=", " "), " ")
			v = strings.TrimSpace(v)
			switch strings.ToLower(k) {
			case "include":
				for _, pat := range strings.Fields(v) {
					if strings.HasPrefix(pat, "~/") {
						pat = home + pat[1:]
					} else if !strings.HasPrefix(pat, "/") {
						pat = home + "/.ssh/" + pat
					}
					files, _ := filepath.Glob(pat)
					for _, f := range files {
						read(f, depth+1)
					}
				}
			case "host":
				cur = nil
				for _, h := range strings.Fields(v) {
					if strings.ContainsAny(h, "*?!") || seen[h] || strings.HasPrefix(h, "salvo-") {
						continue
					}
					seen[h] = true
					out = append(out, SSHCandidate{Host: h, Name: SuggestName(h)})
					cur = append(cur, len(out)-1)
				}
			case "match":
				cur = nil
			case "hostname":
				for _, i := range cur {
					if out[i].Address == "" {
						out[i].Address = v
					}
				}
			case "user":
				for _, i := range cur {
					if out[i].User == "" {
						out[i].User = v
					}
				}
			}
		}
	}
	read(home+"/.ssh/config", 0)
	// Git hosts are not servers.
	kept := out[:0]
	for _, c := range out {
		if c.User == "git" || gitHosts[strings.ToLower(c.Address)] || gitHosts[strings.ToLower(c.Host)] {
			continue
		}
		kept = append(kept, c)
	}
	out = kept
	for i := range out {
		for _, n := range e.Cfg.MachineNames() {
			if n == out[i].Host {
				out[i].Machine = n
			}
			if m := e.Cfg.Machines[n]; IsExisting(m) && m.Existing.SSHHost == out[i].Host {
				out[i].Machine = n
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

var addressRE = regexp.MustCompile(`^[A-Za-z0-9:_][A-Za-z0-9.:_%-]{0,252}$`)

// setExisting changes one field of an existing machine. Size, volume and
// idle rules belong to the server's owner, not to Salvo.
func (e *Engine) setExisting(name string, orig *config.Machine, key, value string) (string, error) {
	m := *orig
	x := *orig.Existing
	m.Existing = &x
	note := ""
	switch key {
	case "note":
		m.Note = value
	case "alerts":
		on, err := parseSwitch(key, value)
		if err != nil {
			return "", err
		}
		m.Alerts, note = on, alertsNote(name, on)
	case "lan":
		if value != "" && net.ParseIP(value) == nil {
			return "", config.Errf("Example: 192.168.1.20", "%q is not an IP address.", value)
		}
		x.LAN = value
	case "tools":
		if x.WatchOnly {
			return "", config.Errf("Let Salvo set it up: salvo add "+x.SSHHost+" --name "+name+". That needs sudo without a password.",
				"Salvo only watches %s, so it installs no tools there.", name)
		}
		list := append([]string(nil), m.Tools...)
		if strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
			for _, part := range strings.Split(value, ",") {
				part = strings.TrimSpace(part)
				id := strings.TrimLeft(part, "+-")
				if strings.HasPrefix(part, "-") {
					var kept []string
					for _, t := range list {
						if t != id {
							kept = append(kept, t)
						}
					}
					list = kept
				} else {
					list = append(list, id)
				}
			}
		} else {
			list = strings.Split(value, ",")
		}
		valid, unknown := tools.Clean(list)
		if len(unknown) > 0 {
			return "", config.Errf("See the catalog: salvo tools", "Salvo does not know these tools: %s.", strings.Join(unknown, ", "))
		}
		m.Tools = valid
		note = "New tools install at the next `salvo up " + name + "`. Salvo does not uninstall a tool you take off the list."
	case "address", "host":
		// The address goes into an SSH config file, where a line end would
		// start a new setting.
		if !addressRE.MatchString(value) {
			return "", config.Errf("", "%q is not an address.", value)
		}
		x.Address = value
		note = "The host key stays pinned. If the server is new, add it again: salvo add " + x.SSHHost + " --name " + name
	case "port":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 65535 {
			return "", config.Errf("", "%q is not a port.", value)
		}
		x.Port = n
		if n == 22 {
			x.Port = 0
		}
	case "up", "start":
		x.Up = strings.TrimSpace(value)
		if x.Up == "" {
			note = "Salvo cannot start " + name + " now when it is off."
		} else {
			note = "Salvo starts " + name + " with this command when it is off. Try it: salvo up " + name
		}
	case "down", "stop":
		x.Down = strings.TrimSpace(value)
		if x.Down == "" {
			note = "Salvo turns " + name + " off with `systemctl poweroff` on the server."
		}
	case "mac":
		if value != "" {
			hw, err := ParseMAC(value)
			if err != nil {
				return "", err
			}
			value = hw.String()
		}
		x.MAC = value
	default:
		return "", config.Errf("You can set: note, alerts, tools, up, down, mac, address, port, lan", "%s is a server of your own. Salvo does not change its %s.", name, key)
	}
	e.Cfg.Machines[name] = &m
	if err := e.Cfg.Save(); err != nil {
		return "", err
	}
	return note, WriteSSHConfig(e.Cfg)
}
