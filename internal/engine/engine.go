// Package engine does the work behind the commands: it brings machines up and
// down, builds images and reports state. It knows no cloud; it talks to
// provider.Provider. It knows no terminal; it reports through events.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/secrets"
)

// Event kinds.
const (
	StepStart = "step_start"
	StepDone  = "step_done"
	StepFail  = "step_fail"
	StepSkip  = "step_skip"
	// LogLine is one line of output of a long step, for example a package install.
	LogLine = "log"
	// Note is a message for the user that is not tied to a step.
	Note = "note"
	// Warn is a note that needs attention.
	Warn = "warn"
	// Ready says that the user can log in to the machine and work. The
	// command goes on with things that nobody has to wait for.
	Ready = "ready"
)

// Event is one thing that happened during a command. The terminal shows
// events as lines with a spinner; with --json they are printed as JSON lines.
type Event struct {
	Time    time.Time `json:"time"`
	Machine string    `json:"machine,omitempty"`
	Kind    string    `json:"kind"`
	// Step is a stable ID such as "server" or "image.packages".
	Step string `json:"step,omitempty"`
	// Title is what the step does, in the present tense: "Starting the server".
	Title string `json:"title,omitempty"`
	// Detail adds facts: "cpx42 in hel1, € 0.112 per hour".
	Detail  string  `json:"detail,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	// Hint is the next step for the user after a failure or a warning.
	Hint string `json:"hint,omitempty"`
}

// Reporter receives events. It must be safe for calls from several goroutines.
type Reporter func(Event)

// Engine is the state of one command.
type Engine struct {
	Cfg     *config.Config
	Secrets secrets.Store
	Report  Reporter
	// Version is the version of the CLI.
	Version string
	// AgentVersion is the version of the agent that AgentBinary returns. The
	// agent on a server is replaced when its version differs.
	AgentVersion string
	Now          func() time.Time
	// AgentBinary returns the agent program for an architecture, gzip
	// compressed.
	AgentBinary func(arch string) ([]byte, error)
	// Dial connects to a server. Tests and the fake cloud replace it.
	Dial func(d DialSpec) Box
	// Reach reports whether something answers on a TCP port. A server of the
	// user's own that does not answer counts as off. Tests replace it.
	Reach func(ctx context.Context, host string, port int) error
	// Shell runs a command of the user's on this computer: the start and
	// stop commands of a server of their own. Tests replace it.
	Shell func(ctx context.Context, command string, env map[string]string, onLine func(string)) error

	// Detach starts another Salvo process that goes on when this one ends,
	// for example `salvo bake --auto`. Nil does nothing: the tests, and
	// every program that is not the salvo command, must not start themselves.
	Detach func(args ...string) error

	// Networks are the IPv4 networks of this computer. Tests replace it.
	Networks func() []*net.IPNet
	// Online reports whether this computer can reach the given address at
	// all: a computer without a network must not report every server as
	// down. Tests replace it.
	Online func(ctx context.Context, address string) bool

	mu        sync.Mutex
	providers map[string]provider.Provider
	// offers are the price lists on disk, by file.
	offers map[string]*parsed[provider.Offer]
}

// New makes an engine with the real connections.
func New(cfg *config.Config, store secrets.Store, version string) *Engine {
	e := &Engine{Cfg: cfg, Secrets: store, Version: version, Now: time.Now, providers: map[string]provider.Provider{}}
	e.Report = func(Event) {}
	e.Dial = e.dialDefault
	e.Reach = reachTCP
	e.Shell = runLocal
	e.Networks = localNetworks
	e.Online = canReach
	return e
}

// Reload takes a config that was read again. The accounts are opened again
// too: another process may have given one of them a new token.
func (e *Engine) Reload(cfg *config.Config) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.Cfg = cfg
	e.providers = map[string]provider.Provider{}
}

func (e *Engine) emit(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = e.Now()
	}
	e.Report(ev)
}

// Step is a running step. Its methods add to what the user sees.
type Step struct {
	e       *Engine
	machine string
	id      string
	title   string
	detail  string
	skipped bool
	// doneTitle replaces title when the step ends well.
	doneTitle string
}

// Detail sets the facts that show next to the title when the step is done.
func (s *Step) Detail(format string, a ...any) { s.detail = fmt.Sprintf(format, a...) }

// Done sets the title that shows when the step ends well.
func (s *Step) Done(format string, a ...any) { s.doneTitle = fmt.Sprintf(format, a...) }

// Retitle changes the title while the step runs, for a step with phases.
func (s *Step) Retitle(format string, a ...any) {
	s.title = fmt.Sprintf(format, a...)
	s.e.emit(Event{Machine: s.machine, Kind: StepStart, Step: s.id, Title: s.title})
	s.e.setOp(s.machine, s.id, s.title)
}

// Log shows one line of output under the step.
func (s *Step) Log(line string) {
	s.e.emit(Event{Machine: s.machine, Kind: LogLine, Step: s.id, Detail: line})
}

// Skip marks the step as not needed. The step function then returns nil.
func (s *Step) Skip(format string, a ...any) {
	s.skipped = true
	s.detail = fmt.Sprintf(format, a...)
}

// step runs fn as a named step and reports its start, end and time. A title
// of the form "Starting the server|Started the server" gives the words for
// the running step and for the finished one.
func (e *Engine) step(machine, id, title string, fn func(s *Step) error) error {
	title, doneTitle, _ := strings.Cut(title, "|")
	s := &Step{e: e, machine: machine, id: id, title: title, doneTitle: doneTitle}
	start := e.Now()
	e.emit(Event{Machine: machine, Kind: StepStart, Step: id, Title: title})
	e.setOp(machine, id, title)
	err := fn(s)
	secs := e.Now().Sub(start).Seconds()
	switch {
	case err != nil:
		ev := Event{Machine: machine, Kind: StepFail, Step: id, Title: s.title, Detail: userMessage(err), Seconds: secs}
		var ue *config.UserError
		if errors.As(err, &ue) {
			ev.Hint = ue.Hint
		}
		e.emit(ev)
		return &stepError{step: id, err: err}
	case s.skipped:
		e.emit(Event{Machine: machine, Kind: StepSkip, Step: id, Title: s.title, Detail: s.detail, Seconds: secs})
	default:
		if s.doneTitle != "" {
			s.title = s.doneTitle
		}
		e.emit(Event{Machine: machine, Kind: StepDone, Step: id, Title: s.title, Detail: s.detail, Seconds: secs})
	}
	return nil
}

// stepError marks an error that a step already showed to the user, so that
// the CLI does not print it twice.
type stepError struct {
	step string
	err  error
}

func (s *stepError) Error() string { return s.err.Error() }
func (s *stepError) Unwrap() error { return s.err }

// Reported reports whether err was already shown as a failed step.
func Reported(err error) bool {
	var se *stepError
	return errors.As(err, &se)
}

func (e *Engine) note(machine, format string, a ...any) {
	e.emit(Event{Machine: machine, Kind: Note, Detail: fmt.Sprintf(format, a...)})
}

func (e *Engine) warn(machine, hint, format string, a ...any) {
	e.emit(Event{Machine: machine, Kind: Warn, Detail: fmt.Sprintf(format, a...), Hint: hint})
}

// userMessage turns an error into words for the user.
func userMessage(err error) string {
	var ue *config.UserError
	if errors.As(err, &ue) {
		return ue.Message
	}
	msg := err.Error()
	switch {
	case errors.Is(err, provider.ErrUnauthorized):
		return "The cloud refused the credentials: " + trimSentinel(msg, provider.ErrUnauthorized)
	case errors.Is(err, context.DeadlineExceeded):
		return "This took too long and was stopped: " + msg
	case errors.Is(err, context.Canceled):
		return "Stopped."
	}
	return msg
}

func trimSentinel(msg string, sentinel error) string {
	msg = strings.TrimSuffix(msg, ": "+sentinel.Error())
	msg = strings.TrimPrefix(msg, sentinel.Error()+": ")
	return msg
}

// Account returns a connected account and its provider.
func (e *Engine) Account(name string) (*config.Account, provider.Provider, error) {
	acc, ok := e.Cfg.Providers[name]
	if !ok {
		hint := "Connect one with: salvo provider add"
		if n := e.Cfg.AccountNames(); len(n) > 0 {
			hint = "Connected: " + strings.Join(n, ", ")
		}
		return nil, nil, config.Errf(hint, "No cloud account named %q is connected.", name)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if p, ok := e.providers[name]; ok {
		return acc, p, nil
	}
	desc, err := provider.Describe(acc.Kind)
	if err != nil {
		return nil, nil, config.Errf("This Salvo version does not know that cloud. Update Salvo, or remove the account: salvo provider rm "+name,
			"The account %q is of the kind %q.", name, acc.Kind)
	}
	creds := provider.Credentials{}
	for k, v := range acc.Fields {
		creds[k] = v
	}
	for _, f := range desc.Fields {
		if !f.Secret {
			continue
		}
		v, err := e.Secrets.Get(secrets.ProviderKey(name, f.Key))
		if errors.Is(err, secrets.ErrMissing) {
			if f.Optional {
				continue
			}
			return nil, nil, config.Errf("Connect it again: salvo provider add "+string(acc.Kind),
				"The %s of the account %q is not in %s.", strings.ToLower(f.Label), name, e.Secrets.Where())
		}
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read %s: %w", e.Secrets.Where(), err)
		}
		creds[f.Key] = v
	}
	p, err := desc.New(creds)
	if err != nil {
		return nil, nil, err
	}
	e.providers[name] = p
	return acc, p, nil
}

// Machine returns a machine from the config with its account and provider.
func (e *Engine) Machine(name string) (*config.Machine, *config.Account, provider.Provider, error) {
	m, ok := e.Cfg.Machines[name]
	if !ok {
		return nil, nil, nil, config.Errf("See your machines: salvo ls", "There is no machine named %q.", name)
	}
	mm := *m
	mm.Defaults()
	if IsExisting(&mm) {
		x := *mm.Existing
		mm.Existing = &x
		return &mm, &config.Account{Kind: provider.Existing, Location: x.Zone}, existingProvider{name: name, m: &mm, reach: e.Reach}, nil
	}
	acc, p, err := e.Account(mm.Provider)
	if err != nil {
		return nil, nil, nil, err
	}
	if mm.Location == "" {
		mm.Location = acc.Location
	}
	return &mm, acc, p, nil
}

func offersFile(account, location string) string {
	return filepath.Join(config.StateDir(), "offers", account+"-"+location+".json")
}

// cachedOffers reads the offers that an earlier call stored. maxAge 0 takes
// a list of any age. It never calls the cloud.
func (e *Engine) cachedOffers(account, location string, maxAge time.Duration) []provider.Offer {
	file := offersFile(account, location)
	st, err := os.Stat(file)
	if err != nil || (maxAge > 0 && e.Now().Sub(st.ModTime()) > maxAge) {
		return nil
	}
	e.mu.Lock()
	c := e.offers[file]
	if c == nil {
		if e.offers == nil {
			e.offers = map[string]*parsed[provider.Offer]{}
		}
		c = &parsed[provider.Offer]{}
		e.offers[file] = c
	}
	e.mu.Unlock()
	return c.read(file, func(data []byte) []provider.Offer {
		var list []provider.Offer
		if json.Unmarshal(data, &list) != nil {
			return nil
		}
		return list
	})
}

// OffersAge is how old the stored offers of an account in a location are.
func (e *Engine) OffersAge(account, location string) time.Duration {
	st, err := os.Stat(offersFile(account, location))
	if err != nil {
		return 0
	}
	return max(0, e.Now().Sub(st.ModTime()))
}

// Offers returns the offers of an account in a location. The result is kept
// on disk, because some clouds need seconds to list prices. maxAge 0 always
// asks the cloud.
func (e *Engine) Offers(ctx context.Context, account, location string, maxAge time.Duration) ([]provider.Offer, error) {
	if maxAge > 0 {
		if cached := e.cachedOffers(account, location, maxAge); len(cached) > 0 {
			return cached, nil
		}
	}
	_, p, err := e.Account(account)
	if err != nil {
		return nil, err
	}
	offers, err := p.Offers(ctx, location)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(offers, func(i, j int) bool { return offers[i].Hourly < offers[j].Hourly })
	if data, err := json.Marshal(offers); err == nil {
		file := offersFile(account, location)
		_ = os.MkdirAll(filepath.Dir(file), 0o700)
		_ = flock.WriteFile(file, data, 0o600)
	}
	return offers, nil
}

// WithTax adds the configured tax to a price, for display.
func (e *Engine) WithTax(price float64) float64 {
	return price * (1 + e.Cfg.Settings.TaxPercent/100)
}
