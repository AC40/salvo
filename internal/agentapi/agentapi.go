// Package agentapi holds the documents that the Salvo CLI and the agent on a
// server exchange. Both sides compile this package, so the JSON stays in step.
//
// The CLI talks to the agent over SSH only: it runs `salvo-agent <command>`
// as root and reads JSON from standard output. The agent opens no port.
package agentapi

import "time"

// Paths on a server. The agent owns all of them.
const (
	// ConfigDir is on the server's own disk and is written at each boot.
	ConfigDir   = "/etc/salvo"
	MachineFile = "/etc/salvo/machine.json"
	// RunDir is gone after each boot.
	RunDir = "/run/salvo"
	// StateDir is on the volume, so it outlives the server. Root only.
	StateDir     = "/home/.salvo"
	SecretsFile  = "/home/.salvo/secrets.json"
	SessionsFile = "/home/.salvo/sessions.jsonl"
	KeepFile     = "/home/.salvo/keep-until"
	HoldsDir     = "/run/salvo/holds"
	// ScratchDir is on the server's own disk: fast, large, and empty on each
	// new server. For caches that rebuild on their own.
	ScratchDir = "/scratch"
	// VolumeLabel is the file system label of the home volume.
	VolumeLabel = "salvo-home"
	AgentPath   = "/usr/local/bin/salvo-agent"
)

// Machine is the config that the CLI passes to a new server as user data. The
// agent reads it from the metadata service of the cloud at each boot. It holds
// no secrets.
type Machine struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Location string `json:"location"`
	// User is the Linux account that owns /home/<user>. It always has uid 1000.
	User string `json:"user"`
	// AuthorizedKeys open root and User.
	AuthorizedKeys []string `json:"authorized_keys"`
	// VolumeDevices are paths to try for the home volume, most likely first.
	VolumeDevices []string `json:"volume_devices"`
	// Role is "server", "builder" or "existing". A builder has no volume and
	// no watchdog. An existing server is one that Salvo did not make: the
	// agent only watches it, and never stops or deletes it.
	Role string `json:"role"`
	// Home is the home folder of User when it is not /home/<user>. Only an
	// existing server sets it.
	Home string `json:"home,omitempty"`
	// Type is the server type that the cloud reports, for an existing
	// server, for example "n4d-standard-8".
	Type string     `json:"type,omitempty"`
	Idle IdlePolicy `json:"idle"`
	// Timezone is the IANA time zone of the user's computer, for example
	// "Europe/Berlin". The agent sets the server's clock to it, so that the
	// times it prints match the user's clock. Empty means UTC.
	Timezone string `json:"timezone,omitempty"`
	// Tools are the IDs of the tools that this machine uses. The agent reads
	// them to know which activity to watch and which services to start.
	Tools []string `json:"tools"`
	// HostProof is a random number with which the server proves its host key
	// at the first contact (see engine/hostproof.go). It opens nothing.
	HostProof string `json:"host_proof,omitempty"`
}

// Machine roles.
const (
	RoleServer   = "server"
	RoleBuilder  = "builder"
	RoleExisting = "existing"
)

// Existing reports whether the machine is a server that Salvo did not make.
func (m *Machine) Existing() bool { return m.Role == RoleExisting }

// IdlePolicy says when a server deletes itself.
type IdlePolicy struct {
	// Minutes of no activity after which the server may be deleted.
	Minutes int `json:"minutes"`
	// Never is true for a machine that only `salvo down` stops.
	Never bool `json:"never"`
	// MaxHours deletes the server after this many hours even when it is
	// busy. 0 means no limit.
	MaxHours int `json:"max_hours,omitempty"`
}

// Arm is what the CLI sends on standard input of `salvo-agent arm` after a
// server came up. Only this document may hold secrets.
type Arm struct {
	Type     string  `json:"type"`
	Hourly   float64 `json:"hourly"`
	Currency string  `json:"currency"`
	// BillingUnit is "hour" or "second".
	BillingUnit string `json:"billing_unit"`
	MinSeconds  int    `json:"min_seconds,omitempty"`
	// Created is when the cloud made the server. Paid hours count from here.
	Created  time.Time `json:"created"`
	ServerID string    `json:"server_id"`
	Spot     bool      `json:"spot,omitempty"`
	// Secrets are for self-destruct, from Provider.SelfDestructSecrets.
	Secrets map[string]string `json:"secrets,omitempty"`
}

// Status is the answer of `salvo-agent status --json`.
type Status struct {
	AgentVersion string    `json:"agent_version"`
	Machine      string    `json:"machine"`
	Hostname     string    `json:"hostname"`
	Provider     string    `json:"provider"`
	Type         string    `json:"type"`
	Arch         string    `json:"arch"`
	Now          time.Time `json:"now"`
	Booted       time.Time `json:"booted"`
	Created      time.Time `json:"created"`
	// Armed is false until the CLI sent the Arm document. An unarmed server
	// does not delete itself.
	Armed bool `json:"armed"`
	// VolumeMounted is false when /home is not the volume. Then Tailscale,
	// Docker and the user's services stay off.
	VolumeMounted bool `json:"volume_mounted"`
	// VolumeNew is true when this boot formatted the volume.
	VolumeNew bool `json:"volume_new"`

	Idle    Idle      `json:"idle"`
	Billing Billing   `json:"billing"`
	System  System    `json:"system"`
	Agents  []Session `json:"agents"`
	Network Network   `json:"network"`
	Tools   []Tool    `json:"tools"`
	// History holds one sample per minute for the last hour, oldest first.
	History []Sample `json:"history"`
	// Problems are things the user should know, in plain words.
	Problems []string `json:"problems,omitempty"`

	// Bare is true on a server that started from the cloud's own Ubuntu image
	// and that does not have the system packages of a Salvo image yet.
	Bare bool `json:"bare,omitempty"`
	// ToolsHash names the tool list that is installed on the volume. The
	// agent writes it at the end of an install, so it outlives the server.
	// Only root can read it.
	ToolsHash string `json:"tools_hash,omitempty"`
	// Setup is the install of the tools that runs, or ran, on this server
	// since its boot. Nil when there was none.
	Setup *Setup `json:"setup,omitempty"`
}

// Phases of a Setup.
const (
	SetupRunning = "running"
	SetupDone    = "done"
	// SetupFailed: at least one tool did not install, or the install was cut off.
	SetupFailed = "failed"
)

// Setup is the state of an install that runs on the server on its own, so
// that the machine can be used in the meantime and the user's computer can go
// away.
type Setup struct {
	Phase string `json:"phase"`
	// Title is the part that runs now, for example "Docker".
	Title   string    `json:"title,omitempty"`
	Started time.Time `json:"started"`
	// Finished is nil while it runs.
	Finished *time.Time `json:"finished,omitempty"`
	// Failed are the IDs of the tools that did not install. "system" stands
	// for the system packages.
	Failed []string `json:"failed,omitempty"`
	// Error is the last line of output of a part that failed.
	Error string `json:"error,omitempty"`
	// Hash names the tool list that the install was for.
	Hash string `json:"hash,omitempty"`
	PID  int    `json:"pid,omitempty"`
}

// SetupRequest is what the CLI sends on standard input of `salvo-agent setup`.
type SetupRequest struct {
	Hash string `json:"hash"`
	User string `json:"user"`
	// System runs as root, and Env is its environment. Tools runs as User
	// after it. Either may be empty.
	System string            `json:"system,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
	Tools  string            `json:"tools,omitempty"`
}

// Idle describes activity and the planned stop.
type Idle struct {
	// Active is true when at least one reason keeps the server up.
	Active  bool     `json:"active"`
	Reasons []Reason `json:"reasons"`
	// LastActive is the last time a reason was seen.
	LastActive time.Time `json:"last_active"`
	// IdleSeconds is the time since LastActive.
	IdleSeconds int        `json:"idle_seconds"`
	Policy      IdlePolicy `json:"policy"`
	// StopAt is when the server deletes itself if it stays idle. Nil when the
	// policy is never, or the server is not armed.
	StopAt *time.Time `json:"stop_at,omitempty"`
	// Summary is one plain sentence for people.
	Summary   string     `json:"summary"`
	KeepUntil *time.Time `json:"keep_until,omitempty"`
	Holds     []Hold     `json:"holds,omitempty"`
}

// Reason kinds.
const (
	ReasonBoot    = "boot"    // fresh boot, grace time
	ReasonKeep    = "keep"    // `salvo keep`
	ReasonHold    = "hold"    // a job that asked to keep the server
	ReasonSSH     = "ssh"     // an interactive login
	ReasonAgent   = "agent"   // a coding agent wrote to its transcript
	ReasonCPU     = "cpu"     // the processors are busy
	ReasonCustom  = "custom"  // a script in ~/.config/salvo/busy.d said so
	ReasonUnarmed = "unarmed" // the CLI has not armed the watchdog yet
)

// Reason is one thing that keeps the server up.
type Reason struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	// Short is Detail without the folder, for the one sentence of the
	// summary: "Claude Code is working". Empty when Detail is short already.
	Short string `json:"short,omitempty"`
}

// Hold keeps the server up while a job runs.
type Hold struct {
	ID      string     `json:"id"`
	Reason  string     `json:"reason"`
	PID     int        `json:"pid,omitempty"`
	Since   time.Time  `json:"since"`
	Expires *time.Time `json:"expires,omitempty"`
}

// Billing is the cost of the running session.
type Billing struct {
	Hourly   float64 `json:"hourly"`
	Currency string  `json:"currency"`
	Unit     string  `json:"unit"`
	// Cost is what the session costs so far, in Currency, without tax.
	Cost float64 `json:"cost"`
	// PaidUntil is the end of the paid hour, for hourly billing.
	PaidUntil *time.Time `json:"paid_until,omitempty"`
}

// System is a snapshot of load and space.
type System struct {
	CPUs        int     `json:"cpus"`
	Load1       float64 `json:"load1"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemTotalMB  int     `json:"mem_total_mb"`
	MemUsedMB   int     `json:"mem_used_mb"`
	HomeTotalGB float64 `json:"home_total_gb"`
	HomeUsedGB  float64 `json:"home_used_gb"`
	RootTotalGB float64 `json:"root_total_gb"`
	RootUsedGB  float64 `json:"root_used_gb"`
	Containers  int     `json:"containers"`
	SSHSessions int     `json:"ssh_sessions"`
}

// Session is one coding agent session that the agent found on the volume.
type Session struct {
	// Tool is the tool ID: claude, codex, opencode.
	Tool string `json:"tool"`
	// Project is the folder the session works in, when known.
	Project    string    `json:"project"`
	LastActive time.Time `json:"last_active"`
	Active     bool      `json:"active"`
}

// Network is how to reach the server.
type Network struct {
	// TailscaleName is the MagicDNS name, without the last dot, or empty
	// when Tailscale is not logged in.
	TailscaleName string `json:"tailscale_name,omitempty"`
	TailscaleIP   string `json:"tailscale_ip,omitempty"`
	// TailscaleState is Running, NeedsLogin, Stopped or "" when not installed.
	TailscaleState string `json:"tailscale_state,omitempty"`
}

// Tool is the state of one tool on the server.
type Tool struct {
	ID        string `json:"id"`
	Installed bool   `json:"installed"`
	// LoggedIn is nil for a tool that needs no login.
	LoggedIn *bool  `json:"logged_in,omitempty"`
	Version  string `json:"version,omitempty"`
	// Detail is one short line, for example an address or an account name.
	Detail string `json:"detail,omitempty"`
}

// Sample is one minute of history.
type Sample struct {
	T      int64   `json:"t"` // unix seconds
	CPU    float64 `json:"cpu"`
	MemPct float64 `json:"mem"`
	Active bool    `json:"active"`
}

// SessionRecord is one line of SessionsFile: one life of a server.
type SessionRecord struct {
	Machine  string    `json:"machine"`
	Provider string    `json:"provider"`
	Type     string    `json:"type"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	// BilledSeconds is the charged time, rounded up to the billing unit.
	BilledSeconds int     `json:"billed_seconds"`
	Hourly        float64 `json:"hourly"`
	Cost          float64 `json:"cost"`
	Currency      string  `json:"currency"`
	// Reason says why the server stopped: "salvo down", "idle 30 min", and so on.
	Reason string `json:"reason"`
	Spot   bool   `json:"spot,omitempty"`
}
