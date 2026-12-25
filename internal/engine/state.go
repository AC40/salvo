package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
)

// Op is a command that is changing a machine right now. Other Salvo
// processes, such as the app or a second terminal, read it to show "starting".
type Op struct {
	// Kind is up, down or bake.
	Kind    string    `json:"kind"`
	Step    string    `json:"step,omitempty"`
	Title   string    `json:"title,omitempty"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
}

// LocalState is what this computer remembers about a machine between
// commands. The cloud is the truth; this is a cache that makes lists fast and
// lets the app show the last known facts at once.
type LocalState struct {
	Name string `json:"name"`
	Op   *Op    `json:"op,omitempty"`
	// Server is the server as of the last look, or nil when it was off.
	Server *provider.Server `json:"server,omitempty"`
	Offer  *provider.Offer  `json:"offer,omitempty"`
	// Status is the last answer of the agent.
	Status   *agentapi.Status `json:"status,omitempty"`
	StatusAt time.Time        `json:"status_at,omitempty"`
	// Silent is the last look that got no answer from a server that runs.
	// The next answer clears it.
	Silent time.Time `json:"silent,omitzero"`
	// Services are the watched services as of the last look.
	Services []Service `json:"services,omitempty"`
	// Tools is the answer of the last check of the tools and their logins.
	// It survives a stop, because the logins are on the volume.
	Tools []agentapi.Tool `json:"tools,omitempty"`
	// Bootstrap is the ID of a server that started from the cloud's own
	// Ubuntu and that has no agent yet. A start that was cut off leaves it, so
	// that the next `salvo up` goes on there.
	//
	// Before the cloud has answered, it is bootstrapPending: this computer can
	// go off in that moment, and the server exists all the same.
	Bootstrap   string    `json:"bootstrap,omitempty"`
	BootstrapAt time.Time `json:"bootstrap_at,omitzero"`
	// TailscaleName survives a stop: the machine comes back with the same name.
	TailscaleName string `json:"tailscale_name,omitempty"`
	// ToolsReady is true after the tools were installed on the volume.
	ToolsReady bool `json:"tools_ready,omitempty"`
	// ToolsHash is the tool list that ToolsReady refers to.
	ToolsHash string    `json:"tools_hash,omitempty"`
	LastUp    time.Time `json:"last_up,omitempty"`
	LastDown  time.Time `json:"last_down,omitempty"`
	// HostProof is set while the host key of a new machine waits for its
	// check (see hostproof.go).
	HostProof string `json:"host_proof,omitempty"`
	// ArmKey says which self-destruct secrets the running server holds, as
	// a short hash.
	ArmKey string `json:"arm_key,omitempty"`
	// LastUpSeconds is how long the last `salvo up` took.
	LastUpSeconds float64 `json:"last_up_seconds,omitempty"`
}

const bootstrapPending = "pending"

// unfinished reports whether srv is a server of this computer that started
// from the cloud's own Ubuntu and never became the machine.
func (st *LocalState) unfinished(srv *provider.Server) bool {
	switch {
	case st.Bootstrap == "" || srv == nil:
		return false
	case st.Bootstrap != bootstrapPending:
		return st.Bootstrap == srv.ID
	}
	// The clocks of this computer and of the cloud may differ a little.
	age := srv.Created.Sub(st.BootstrapAt)
	return age > -2*time.Minute && age < 10*time.Minute
}

// NeedsUp reports whether a server that runs still has to go through Up before
// anybody uses it: a start was cut off before the server proved its host key,
// before it became the machine, or before it was told to stop itself.
func (st *LocalState) NeedsUp(srv *provider.Server) bool {
	if st.HostProof != "" || st.unfinished(srv) {
		return true
	}
	return st.Op == nil && (st.Status == nil || !st.Status.Armed)
}

func stateFile(name string) string {
	return filepath.Join(config.StateDir(), "machines", name+".json")
}

// LoadState reads the local state of a machine. A missing file is an empty state.
func LoadState(name string) *LocalState {
	st := &LocalState{Name: name}
	data, err := os.ReadFile(stateFile(name))
	if err != nil {
		return st
	}
	if json.Unmarshal(data, st) != nil {
		return &LocalState{Name: name}
	}
	st.Name = name
	// After a crash, another program can get the process number. No command
	// on a machine takes an hour.
	if st.Op != nil && (!pidAlive(st.Op.PID) || time.Since(st.Op.Started) > opLimit) {
		st.Op = nil
	}
	return st
}

// Save writes the state.
func (st *LocalState) Save() {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = flock.WriteFile(stateFile(st.Name), data, 0o600)
}

// UpdateState loads, changes and saves the state of a machine.
func UpdateState(name string, fn func(st *LocalState)) *LocalState {
	var st *LocalState
	// Two processes may look at one machine at the same time: a terminal
	// and the app. The lock keeps one from undoing the other's change.
	_ = flock.With(stateFile(name), func() error {
		st = LoadState(name)
		fn(st)
		st.Save()
		return nil
	})
	return st
}

// RemoveState forgets a machine.
func RemoveState(name string) {
	_ = os.Remove(stateFile(name))
	_ = os.Remove(cpuFile(name))
}

const opLimit = time.Hour

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// beginOp marks that this process changes a machine. It fails when another
// live process already does.
func (e *Engine) beginOp(machine, kind string) (func(), error) {
	var other *Op
	UpdateState(machine, func(st *LocalState) {
		if st.Op != nil && st.Op.PID != os.Getpid() {
			other = st.Op
			return
		}
		st.Op = &Op{Kind: kind, PID: os.Getpid(), Started: time.Now()}
	})
	if other != nil {
		what := map[string]string{"up": "is starting", "down": "is stopping", "bake": "is building its image"}[other.Kind]
		if what == "" {
			what = "is busy"
		}
		return nil, config.Errf("Wait for it, or watch it: salvo status "+machine,
			"%s %s in another Salvo process (%s).", machine, what, other.Title)
	}
	return func() {
		UpdateState(machine, func(s *LocalState) {
			if s.Op != nil && s.Op.PID == os.Getpid() {
				s.Op = nil
			}
		})
	}, nil
}

func (e *Engine) setOp(machine, step, title string) {
	if machine == "" {
		return
	}
	UpdateState(machine, func(st *LocalState) {
		if st.Op != nil && st.Op.PID == os.Getpid() {
			st.Op.Step, st.Op.Title = step, title
		}
	})
}

func ledgerFile() string { return filepath.Join(config.StateDir(), "ledger.jsonl") }

// parsed holds what a file held when it was last read, for as long as the
// file does not change. `salvo watch` reads the same files for every machine
// at every look.
type parsed[T any] struct {
	mu   sync.Mutex
	path string
	mod  time.Time
	size int64
	val  []T
}

// read returns the content of the file. The caller may add to the list and
// sort it, but must not change what is in it.
func (p *parsed[T]) read(path string, parse func([]byte) []T) []T {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if path != p.path || !st.ModTime().Equal(p.mod) || st.Size() != p.size {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		// The time and size from before the read: a write in between shows
		// as a change at the next call.
		p.path, p.mod, p.size, p.val = path, st.ModTime(), st.Size(), parse(data)
	}
	return slices.Clone(p.val)
}

var ledgerCache parsed[agentapi.SessionRecord]

// Ledger returns every finished session that this computer knows, oldest first.
func Ledger() []agentapi.SessionRecord {
	return ledgerCache.read(ledgerFile(), func(data []byte) []agentapi.SessionRecord {
		var out []agentapi.SessionRecord
		for line := range bytes.Lines(data) {
			var r agentapi.SessionRecord
			if json.Unmarshal(line, &r) == nil && !r.Start.IsZero() {
				out = append(out, r)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
		return out
	})
}

// MergeLedger adds session records to the local ledger and returns how many
// were new. The same session can arrive twice: once from the agent, which
// writes it on the volume, and once from `salvo down`, which writes it here.
// Two records of one machine whose starts are less than three minutes apart
// are the same session.
func MergeLedger(records []agentapi.SessionRecord) int {
	if len(records) == 0 {
		return 0
	}
	have := Ledger()
	known := func(r agentapi.SessionRecord) bool {
		for _, h := range have {
			if h.Machine != r.Machine {
				continue
			}
			if d := h.Start.Sub(r.Start); d > -3*time.Minute && d < 3*time.Minute {
				return true
			}
		}
		return false
	}
	_ = os.MkdirAll(filepath.Dir(ledgerFile()), 0o700)
	f, err := os.OpenFile(ledgerFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	for _, r := range records {
		if r.Start.IsZero() || r.Machine == "" || known(r) {
			continue
		}
		have = append(have, r)
		if data, err := json.Marshal(r); err == nil {
			_, _ = f.Write(append(data, '\n'))
			n++
		}
	}
	return n
}
