// Package config reads and writes the user's Salvo config and knows where
// Salvo keeps its files. The config holds no secrets.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"

	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
)

// Config is the content of config.toml.
type Config struct {
	Version  int      `toml:"version" json:"version"`
	Settings Settings `toml:"settings" json:"settings"`
	// Providers are the connected cloud accounts, by the name the user gave
	// them. The name is the kind unless the user connects two of a kind.
	Providers map[string]*Account `toml:"providers" json:"providers"`
	Machines  map[string]*Machine `toml:"machines" json:"machines"`

	path string
	// base is what the file held when this Config last read or wrote it. Save
	// compares with it, so that it writes only what this process changed.
	base table
}

// Settings apply to everything.
type Settings struct {
	// DefaultMachine is what `salvo up` without a name starts.
	DefaultMachine string `toml:"default_machine,omitempty" json:"default_machine,omitempty"`
	// TaxPercent is added to prices on screen, for example 19 for German VAT.
	// Clouds list prices without tax.
	TaxPercent float64 `toml:"tax_percent,omitempty" json:"tax_percent,omitempty"`
	// Packages are extra apt packages for the image, for every machine.
	Packages []string `toml:"packages,omitempty" json:"packages,omitempty"`
	// OpenLinks is false when Salvo must not open login links in the browser.
	NoOpenLinks bool `toml:"no_open_links,omitempty" json:"no_open_links,omitempty"`
	// NotifyCommand is a command that runs on this computer for each alert
	// about a server or a service, next to the app's own notification. It
	// gets the alert in SALVO_ALERT_TITLE and SALVO_ALERT_TEXT.
	NotifyCommand string `toml:"notify_command,omitempty" json:"notify_command,omitempty"`
}

// Account is one connected cloud account.
type Account struct {
	Kind provider.Kind `toml:"kind" json:"kind"`
	// Location is the default for new machines.
	Location string `toml:"location,omitempty" json:"location,omitempty"`
	// Fields are the non-secret credential fields, for example a
	// subscription or project ID. Secret fields are in the keychain.
	Fields map[string]string `toml:"fields,omitempty" json:"fields,omitempty"`
	// AccountID and AccountName are what the cloud said at the last check.
	AccountID   string `toml:"account_id,omitempty" json:"account_id,omitempty"`
	AccountName string `toml:"account_name,omitempty" json:"account_name,omitempty"`
}

// Machine is one named machine.
type Machine struct {
	Provider string `toml:"provider" json:"provider"`
	Location string `toml:"location" json:"location"`
	// Size is xs, s, m, l, xl, a pair such as "8x32" (CPUs x GB), or the
	// exact name of a server type of the cloud.
	Size string `toml:"size" json:"size"`
	Arch string `toml:"arch,omitempty" json:"arch,omitempty"`
	// VolumeGB is the size of the home volume.
	VolumeGB int `toml:"volume_gb" json:"volume_gb"`
	// User is the Linux account on the machine.
	User string `toml:"user" json:"user"`
	// IdleMinutes of no activity before the machine stops itself.
	IdleMinutes int `toml:"idle_minutes" json:"idle_minutes"`
	// AlwaysOn machines stop only with `salvo down`.
	AlwaysOn bool `toml:"always_on,omitempty" json:"always_on,omitempty"`
	// MaxHours stops the machine after this many hours, even when it is busy. 0 is no limit.
	MaxHours int `toml:"max_hours,omitempty" json:"max_hours,omitempty"`
	// Spot asks for cheaper compute that the cloud may take back at any time.
	Spot bool `toml:"spot,omitempty" json:"spot,omitempty"`
	// Tools are tool IDs from the catalog.
	Tools []string `toml:"tools" json:"tools"`
	// Note is a free line that shows in lists.
	Note string `toml:"note,omitempty" json:"note,omitempty"`
	// Services are the services on the machine that Salvo watches:
	// "tailscaled" (systemd), "user:rex" (systemd of the user) or
	// "docker:redis" (a container).
	Services []string `toml:"services,omitempty" json:"services,omitempty"`
	// Alerts is true when Salvo tells the user that the machine, or one of
	// Services, went down.
	Alerts bool `toml:"alerts,omitempty" json:"alerts,omitempty"`
	// Existing is set for a server that Salvo did not make: one the user
	// added with `salvo add`. Salvo watches it and sets up its tools, but
	// never starts, stops or deletes it. Provider is empty then.
	Existing *Existing `toml:"existing,omitempty" json:"existing,omitempty"`
	// New is true until Salvo made the machine's volume. A volume or a
	// server of that name that is in the cloud before belongs to somebody
	// else who uses the account, or to another computer.
	New bool `toml:"new,omitempty" json:"new,omitempty"`
}

// Existing describes a server that Salvo did not make.
type Existing struct {
	// SSHHost is what the user gave to `salvo add`: a host of their SSH
	// config, a name or an address.
	SSHHost string `toml:"ssh_host" json:"ssh_host"`
	// Address and Port are where Salvo connects, with its own key.
	Address string `toml:"address" json:"address"`
	Port    int    `toml:"port,omitempty" json:"port,omitempty"`
	// Home is the home folder of User on the server.
	Home string `toml:"home,omitempty" json:"home,omitempty"`
	// Cloud is the cloud the server runs in, when Salvo could tell: gcp,
	// azure, hetzner, aws. Empty for anything else.
	Cloud string `toml:"cloud,omitempty" json:"cloud,omitempty"`
	// Type and Zone are what the cloud calls the server's size and place.
	Type string `toml:"type,omitempty" json:"type,omitempty"`
	Zone string `toml:"zone,omitempty" json:"zone,omitempty"`
	Arch string `toml:"arch,omitempty" json:"arch,omitempty"`
	// Found are the tools that were on the server before Salvo came. Salvo
	// leaves their setup alone.
	Found []string `toml:"found,omitempty" json:"found,omitempty"`
	// Up is a command that runs on this computer and starts the server when
	// it is off: a cloud CLI, a Wake-on-LAN packet, anything. Empty means
	// Salvo cannot start it.
	Up string `toml:"up,omitempty" json:"up,omitempty"`
	// Down is a command that runs on this computer and stops the server.
	// Empty means: `systemctl poweroff` on the server, through sudo.
	Down string `toml:"down,omitempty" json:"down,omitempty"`
	// MAC is the hardware address of the server's network card, for
	// Wake-on-LAN. Salvo reads it when it adds the server.
	MAC string `toml:"mac,omitempty" json:"mac,omitempty"`
	// LAN is the server's address on its local network, when Address is
	// another one, for example its address in the tailnet. Salvo asks there
	// when Address does not answer: a server whose Tailscale died is not off.
	LAN string `toml:"lan,omitempty" json:"lan,omitempty"`
	// WatchOnly is true for a server where Salvo installs nothing: no agent
	// and no tools. It needs no sudo there. Salvo reads the load and the
	// services over SSH.
	WatchOnly bool `toml:"watch_only,omitempty" json:"watch_only,omitempty"`
}

// CloudTitle is the name of the existing server's cloud for people.
func (x *Existing) CloudTitle() string {
	switch x.Cloud {
	case "gcp":
		return "Google Cloud"
	case "azure":
		return "Azure"
	case "hetzner":
		return "Hetzner"
	case "aws":
		return "AWS"
	case "digitalocean":
		return "DigitalOcean"
	}
	return "Your server"
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,22}[a-z0-9]$|^[a-z]$`)
var userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)
var packageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.+:-]*$`)

// reservedUsers cannot be the machine's account, because the image or the
// cloud's own provisioning uses them.
var reservedUsers = map[string]bool{"root": true, "salvoadmin": true, "ubuntu": true, "admin": true, "daemon": true, "nobody": true}

// ValidName reports whether s can name a machine or an account. The name
// becomes part of resource names, host names and labels on every cloud.
func ValidName(s string) error {
	if !nameRE.MatchString(s) {
		return fmt.Errorf("%q is not a valid name. Use 1 to 24 lower case letters, digits and hyphens, and start with a letter", s)
	}
	return nil
}

// ValidNewName is ValidName for a machine that Salvo is about to make. It
// refuses the names whose resources would share a name with those of an image
// build, or with the volume of another machine.
func ValidNewName(s string) error {
	if err := ValidName(s); err != nil {
		return err
	}
	if strings.HasPrefix(s, "builder-") || strings.HasPrefix(s, "image-") || strings.HasSuffix(s, "-home") {
		return fmt.Errorf("Salvo uses names like %q for its own resources. Use a name that does not start with builder- or image- and does not end with -home", s)
	}
	return nil
}

// ValidUser reports whether s can be the Linux account of a machine.
func ValidUser(s string) error {
	if !userRE.MatchString(s) || reservedUsers[s] {
		return fmt.Errorf("%q cannot be the account name on a machine. Use lower case letters, digits, _ and -, and not a system name such as root", s)
	}
	return nil
}

// ValidPackage reports whether s looks like an apt package name.
func ValidPackage(s string) error {
	if !packageRE.MatchString(s) {
		return fmt.Errorf("%q is not a package name", s)
	}
	return nil
}

// Dir is the folder of the config, the SSH key and the pinned host keys.
func Dir() string {
	if d := os.Getenv("SALVO_CONFIG_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "salvo")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "salvo")
}

// StateDir is the folder for the ledger, caches and the state of running commands.
func StateDir() string {
	if d := os.Getenv("SALVO_STATE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "salvo")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "salvo")
}

func Path() string           { return filepath.Join(Dir(), "config.toml") }
func KeyPath() string        { return filepath.Join(Dir(), "id_ed25519") }
func KnownHostsPath() string { return filepath.Join(Dir(), "known_hosts") }
func SSHConfigPath() string  { return filepath.Join(Dir(), "ssh_config") }

// ControlDir holds the sockets of shared SSH connections. The path must be
// short: a Unix socket path may have about 100 characters, and ssh adds a
// name of 40 characters to this folder.
func ControlDir() string {
	d := filepath.Join(StateDir(), "cm")
	if len(d) > 50 {
		d = fmt.Sprintf("/tmp/salvo-cm-%d", os.Getuid())
	}
	_ = os.MkdirAll(d, 0o700)
	if !privateDir(d) {
		// ssh then opens one connection per command, which is only slower.
		return ""
	}
	return d
}

// privateDir reports whether d is a real folder of this user that nobody else
// can write to. In /tmp somebody else could have made it before, and whoever
// owns the socket of a shared connection answers in place of the server.
func privateDir(d string) bool {
	info, err := os.Lstat(d)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// Load reads the config. A missing file gives an empty config, not an error.
func Load() (*Config, error) { return LoadFrom(Path()) }

// LoadFrom reads the config at path.
func LoadFrom(path string) (*Config, error) {
	c := &Config{Version: 1, path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c.init()
		c.base = table{}
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if _, err := toml.Decode(string(data), c); err != nil {
		return nil, fmt.Errorf("%s has an error: %w. Fix the file, or move it away to start fresh", path, err)
	}
	c.init()
	var err2 error
	if c.base, err2 = c.table(); err2 != nil {
		return nil, err2
	}
	return c, nil
}

func (c *Config) init() {
	if c.Providers == nil {
		c.Providers = map[string]*Account{}
	}
	if c.Machines == nil {
		c.Machines = map[string]*Machine{}
	}
	if c.Version == 0 {
		c.Version = 1
	}
}

// Save writes what this process changed since it read the file. Another
// Salvo process may have written the file meanwhile, for example the app while
// a terminal waits for a token: its changes stay, and c gets them too. The
// file is written through a temporary one, so that a crash cannot leave half.
func (c *Config) Save() error {
	if c.path == "" {
		c.path = Path()
	}
	return flock.With(c.path, func() error {
		if c.base != nil {
			if err := c.merge(); err != nil {
				return err
			}
		}
		if err := c.write(); err != nil {
			return err
		}
		base, err := c.table()
		if err != nil {
			return err
		}
		c.base = base
		return nil
	})
}

func (c *Config) write() error {
	var buf bytes.Buffer
	buf.WriteString("# Salvo config. `salvo` writes this file; you can edit it too.\n# It holds no secrets. Those are in the keychain.\n\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(c); err != nil {
		return err
	}
	return flock.WriteFile(c.path, buf.Bytes(), 0o600)
}

// Empty reports whether nothing is set up yet.
func (c *Config) Empty() bool { return len(c.Providers) == 0 && len(c.Machines) == 0 }

// MachineNames lists the machines by name.
func (c *Config) MachineNames() []string {
	out := make([]string, 0, len(c.Machines))
	for n := range c.Machines {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// AccountNames lists the connected accounts by name.
func (c *Config) AccountNames() []string {
	out := make([]string, 0, len(c.Providers))
	for n := range c.Providers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ResolveMachine returns the name to act on when the user gave name, which may be empty.
func (c *Config) ResolveMachine(name string) (string, error) {
	if name != "" {
		if _, ok := c.Machines[name]; !ok {
			return "", &UserError{
				Message: fmt.Sprintf("There is no machine named %q.", name),
				Hint:    c.machineHint(),
			}
		}
		return name, nil
	}
	if d := c.Settings.DefaultMachine; d != "" {
		if _, ok := c.Machines[d]; ok {
			return d, nil
		}
	}
	switch len(c.Machines) {
	case 0:
		return "", &UserError{Message: "You have no machine yet.", Hint: "Make one with: salvo new"}
	case 1:
		return c.MachineNames()[0], nil
	}
	return "", &UserError{
		Message: "Which machine? You have " + strings.Join(c.MachineNames(), ", ") + ".",
		Hint:    "Name it, for example: salvo up " + c.MachineNames()[0] + ". Or set a default: salvo default <name>",
	}
}

func (c *Config) machineHint() string {
	if len(c.Machines) == 0 {
		return "Make one with: salvo new"
	}
	return "Your machines: " + strings.Join(c.MachineNames(), ", ")
}

// UserError is an error with a plain message and a next step. The CLI prints
// both and no Go error chain.
type UserError struct {
	Message string
	Hint    string
	// Code names the kind of error for programs, when a program can do
	// something about it: "busy", "off", "ssh_not_included".
	Code string
	Err  error
}

func (e *UserError) Error() string { return e.Message }
func (e *UserError) Unwrap() error { return e.Err }

// Error codes that the app answers with a button.
const (
	// CodeBusy: the machine is working, and the command would cut the work off.
	CodeBusy = "busy"
	// CodeOff: the command needs a running machine.
	CodeOff = "off"
	// CodeSSHNotIncluded: the user's SSH config does not include Salvo's.
	CodeSSHNotIncluded = "ssh_not_included"
	// CodeSoldOut: the cloud has no stock for the size right now.
	CodeSoldOut = "sold_out"
)

// WithCode sets the code of a UserError and returns it.
func (e *UserError) WithCode(code string) *UserError {
	e.Code = code
	return e
}

// Errf builds a UserError.
func Errf(hint, format string, a ...any) *UserError {
	return &UserError{Message: fmt.Sprintf(format, a...), Hint: hint}
}

// DefaultUser is the account name for new machines: the local login when it
// is a legal Linux name, else "dev".
func DefaultUser() string {
	if u, err := user.Current(); err == nil {
		name := strings.ToLower(u.Username)
		if ValidUser(name) == nil {
			return name
		}
	}
	return "dev"
}

// ValidExistingUser reports whether s can be the login on a server that
// Salvo did not make. Such a server may use names with dots, and root.
func ValidExistingUser(s string) error {
	if !existingUserRE.MatchString(s) {
		return fmt.Errorf("%q cannot be the account Salvo uses on the server", s)
	}
	return nil
}

var existingUserRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// Defaults fills the empty fields of a machine.
func (m *Machine) Defaults() {
	if m.Existing != nil {
		// Size, volume and idle rules do not apply to a server Salvo did not make.
		if m.Arch == "" {
			m.Arch = m.Existing.Arch
		}
		m.AlwaysOn = true
		return
	}
	if m.Size == "" {
		m.Size = "m"
	}
	if m.Arch == "" {
		m.Arch = provider.ArchAMD64
	}
	if m.VolumeGB == 0 {
		m.VolumeGB = 40
	}
	if m.User == "" {
		m.User = DefaultUser()
	}
	if m.IdleMinutes == 0 {
		m.IdleMinutes = 30
	}
}
