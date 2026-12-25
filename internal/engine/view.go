package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

// Machine states, as lists and the app show them.
const (
	StateOff      = "off"
	StateStarting = "starting"
	StateRunning  = "running"
	StateStopping = "stopping"
	// StateUnreachable: the cloud says the server runs, but it does not answer.
	StateUnreachable = "unreachable"
	// StateError: the cloud could not be asked.
	StateError = "error"
)

// MachineView is everything a list or the app shows about one machine.
type MachineView struct {
	Name         string         `json:"name"`
	Config       config.Machine `json:"config"`
	ProviderKind provider.Kind  `json:"provider_kind"`
	// ProviderTitle is the cloud's name for people.
	ProviderTitle string `json:"provider_title"`
	// Existing is true for a server that Salvo did not make (`salvo add`).
	// Salvo watches it and never starts or stops it.
	Existing  bool   `json:"existing,omitempty"`
	IsDefault bool   `json:"is_default"`
	State     string `json:"state"`
	// Summary is one plain sentence about the state.
	Summary string `json:"summary"`
	// Op is set while a Salvo command changes the machine.
	Op     *Op              `json:"op,omitempty"`
	Server *provider.Server `json:"server,omitempty"`
	// Status is the agent's answer. It is set for a running machine when the
	// view was built with a deep look, or from the last look otherwise.
	Status *agentapi.Status `json:"status,omitempty"`
	// StatusAge is how old Status is, in seconds.
	StatusAge float64 `json:"status_age,omitempty"`
	// Services are the services that Salvo watches on the machine, in the
	// order of the config. Their state is "unknown" while the machine is off.
	Services []Service `json:"services,omitempty"`
	// CutOff is true for a server whose start ended before it was ready. It
	// costs money and does not stop itself until the start goes on.
	CutOff bool `json:"cut_off,omitempty"`
	// Alarm is true while a server that the user wants alerts for is down.
	// Only `salvo watch` sets it.
	Alarm bool `json:"alarm,omitempty"`
	// ViaLAN is true when the server did not answer at its usual address,
	// but does on its local network.
	ViaLAN bool `json:"via_lan,omitempty"`

	// Type, CPUs and MemGB describe the server that runs, or the one that
	// `salvo up` would pick now when the machine is off and prices are known.
	Type  string  `json:"type,omitempty"`
	CPUs  int     `json:"cpus,omitempty"`
	MemGB float64 `json:"mem_gb,omitempty"`
	// Hourly is the price per hour with the configured tax.
	Hourly   float64 `json:"hourly,omitempty"`
	Currency string  `json:"currency,omitempty"`
	// BillingUnit is hour or second.
	BillingUnit string `json:"billing_unit,omitempty"`

	TailscaleName string `json:"tailscale_name,omitempty"`
	// SSH is the command that opens a shell.
	SSH string `json:"ssh"`
	// LastSession is the most recent finished session.
	LastSession *agentapi.SessionRecord `json:"last_session,omitempty"`
	// MonthCost is what the machine's sessions cost this calendar month, with
	// tax. The running session counts with its cost so far.
	MonthCost float64 `json:"month_cost"`
	Error     string  `json:"error,omitempty"`
	Hint      string  `json:"hint,omitempty"`
}

// buildView puts a view together from what is known.
func (e *Engine) buildView(name string, m *config.Machine, acc *config.Account, srv *provider.Server, status *agentapi.Status, lookErr error) *MachineView {
	desc, _ := provider.Describe(acc.Kind)
	local := LoadState(name)
	v := &MachineView{
		Name: name, Config: *m, ProviderKind: acc.Kind, ProviderTitle: desc.Title,
		IsDefault: e.Cfg.Settings.DefaultMachine == name, Op: local.Op, Server: srv, Status: status,
		Services:      unknownServices(m.Services),
		TailscaleName: local.TailscaleName, SSH: "salvo ssh " + name, Currency: desc.Currency,
		BillingUnit: string(desc.Billing.Unit),
	}
	if len(e.Cfg.Machines) == 1 {
		v.IsDefault = true
	}
	if IsExisting(m) {
		v.Existing = true
		if srv != nil && status != nil && !status.Booted.IsZero() {
			// The server's life as Salvo can see it: since its last boot.
			s := *srv
			s.Created = status.Booted
			v.Server = &s
		}
		v.ProviderTitle = m.Existing.CloudTitle()
		v.Currency, v.BillingUnit = "", ""
	}
	if status != nil && status.Network.TailscaleName != "" {
		v.TailscaleName = status.Network.TailscaleName
	}

	// Price and shape: the running server's, else the cached pick.
	if srv != nil {
		v.Type = srv.Type
		if local.Offer != nil && local.Offer.Type == srv.Type {
			v.CPUs, v.MemGB, v.Currency = local.Offer.CPUs, local.Offer.MemGB, local.Offer.Currency
			v.Hourly = e.WithTax(price(*local.Offer, srv.Spot))
		}
		if status != nil && status.Billing.Hourly > 0 {
			v.Hourly, v.Currency = e.WithTax(status.Billing.Hourly), status.Billing.Currency
		}
		if status != nil && status.System.CPUs > 0 && v.CPUs == 0 {
			v.CPUs, v.MemGB = status.System.CPUs, float64(status.System.MemTotalMB)/1024
		}
	} else if offers := e.cachedOffers(m.Provider, m.Location, 0); len(offers) > 0 {
		if c := Candidates(acc.Kind, offers, ParseSize(m.Size), m.Arch, m.Spot); len(c) > 0 {
			v.Type, v.CPUs, v.MemGB, v.Currency = c[0].Type, c[0].CPUs, c[0].MemGB, c[0].Currency
			v.Hourly = e.WithTax(price(c[0], m.Spot))
		}
	}

	if v.Existing && v.Type == "" {
		v.Type = m.Existing.Type
	}

	// Sessions.
	month := e.Now().Format("2006-01")
	ledger := Ledger()
	for _, r := range ledger {
		if r.Machine != name {
			continue
		}
		rr := r
		v.LastSession = &rr
		if r.End.Local().Format("2006-01") == month {
			v.MonthCost += e.WithTax(r.Cost)
		}
	}
	if r, ok := runningSession(name, &LocalState{Server: srv, Status: status, StatusAt: e.Now()}, ledger); ok && r.End.Local().Format("2006-01") == month {
		v.MonthCost += e.WithTax(r.Cost)
	}

	switch {
	case lookErr != nil:
		v.State, v.Error = StateError, userMessage(lookErr)
		var ue *config.UserError
		if errors.As(lookErr, &ue) {
			v.Hint = ue.Hint
		}
		v.Summary = "Salvo could not ask " + desc.Title + "."
	case local.Op != nil && local.Op.Kind == "up":
		v.State = StateStarting
		v.Summary = orText(local.Op.Title, "Starting") + "."
	case local.Op != nil && local.Op.Kind == "down":
		v.State = StateStopping
		v.Summary = orText(local.Op.Title, "Stopping") + "."
	case srv == nil && v.Existing:
		// Its SSH port does not answer. Salvo takes that to mean it is off.
		v.State = StateOff
		v.Summary = "Off."
		if !local.StatusAt.IsZero() {
			v.Summary = "Off. Last seen " + Ago(local.StatusAt, e.Now()) + "."
		}
		if strings.TrimSpace(m.Existing.Up) == "" {
			v.Hint = "Salvo has no command to start it. Give it one: salvo set " + name + " up='<command>'"
		}
	case srv == nil:
		v.State = StateOff
		v.Summary = offSummary(v.LastSession, e.Now())
		// A machine that stopped on its own wrote its session record on the
		// volume. This computer reads it at the next start. Until then, say
		// what is known.
		if !local.LastUp.IsZero() && (v.LastSession == nil || v.LastSession.End.Before(local.LastUp)) {
			v.Summary = "Off. It stopped on its own after its start " + Ago(local.LastUp, e.Now()) + "."
		}
	case status == nil && v.Existing:
		v.State = StateUnreachable
		v.Summary = "It is on, but Salvo cannot log in."
		v.Hint = "Check that `ssh " + m.Existing.SSHHost + "` works, then connect again: salvo up " + name
	case status == nil && local.unfinished(srv):
		v.State, v.CutOff = StateUnreachable, true
		v.Summary = "Its start was cut off, so it is not ready."
		v.Hint = "Go on with it: salvo up " + name + ". Or delete the server: salvo down " + name + ". The volume stays."
	case status == nil:
		v.State = StateUnreachable
		v.Summary = "The server runs, but it does not answer."
		v.Hint = "Try `salvo up " + name + "` to connect again, or `salvo down " + name + " --force` to stop paying for it."
	default:
		v.State = StateRunning
		v.Summary = status.Idle.Summary
		if !status.Armed && !v.Existing {
			v.Summary = "The server runs, but its idle watch is off."
			v.Hint = "Run `salvo up " + name + "` to turn it on."
		}
		if len(status.Problems) > 0 {
			v.Hint = strings.Join(status.Problems, " ")
		}
	}
	return v
}

func orText(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

// Ago says how long ago t was, in words: "3 min ago", "yesterday", "on 4 Dec".
func Ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		h := int(d.Hours())
		if h == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", h)
	case d < 48*time.Hour:
		return "yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
	return "on " + t.Local().Format("2 Jan")
}

// Span says how long a duration is, in words: "42 min", "3 h 10 min".
func Span(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	if m == 0 {
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

func offSummary(last *agentapi.SessionRecord, now time.Time) string {
	if last == nil {
		return "Off. It never ran."
	}
	return fmt.Sprintf("Off. Last ran %s, for %s.", Ago(last.End, now), Span(last.End.Sub(last.Start)))
}

// Look says how much Salvo asks for a view.
type Look struct {
	// Deep also asks the agent on the server.
	Deep bool
	// Tools also runs the full tool check on the server. It needs Deep.
	Tools bool
	// known, when it is set, receives the view as Deep=false gives it, as
	// soon as the cloud has answered and while the server is still asked.
	known func(*MachineView)
}

// View looks at one machine. A deep look also asks the agent on the server.
func (e *Engine) View(ctx context.Context, name string, deep bool) (*MachineView, error) {
	return e.ViewWith(ctx, name, Look{Deep: deep})
}

// ViewWith looks at one machine.
func (e *Engine) ViewWith(ctx context.Context, name string, o Look) (*MachineView, error) {
	m, acc, p, err := e.Machine(name)
	if err != nil {
		return nil, err
	}
	began := e.Now()
	local := LoadState(name)
	// While a command changes the machine, nobody asks the server. Of a machine
	// that is new on this computer, any server belongs to somebody else.
	deep := o.Deep && !m.New && (local.Op == nil || local.Op.PID == 0)
	var srv *provider.Server
	var g glance
	var lookErr error
	if deep {
		// A server that was off and has a second address is asked at both.
		var lan chan *MachineView
		lctx, stopLAN := context.WithCancel(ctx)
		defer stopLAN()
		if IsExisting(m) && local.Server == nil {
			lan = make(chan *MachineView, 1)
			go func() { lan <- e.viewOverLAN(lctx, name, m, acc) }()
		}
		known := func(srv *provider.Server) {
			if o.known != nil {
				o.known(e.lastView(name, m, acc, srv))
			}
		}
		srv, g, lookErr, err = askServer(ctx, p, name, m, e.remembered(name, m, acc.Kind), known, func(ctx context.Context, srv *provider.Server) (glance, error) {
			return e.look(ctx, name, m, acc, srv, o.Tools)
		})
		if errors.Is(err, provider.ErrNotFound) && IsExisting(m) {
			if lan == nil {
				lan = make(chan *MachineView, 1)
				lan <- e.viewOverLAN(ctx, name, m, acc)
			}
			if v := <-lan; v != nil {
				return v, nil
			}
		} else if lan != nil {
			stopLAN()
			<-lan
		}
	} else {
		cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		srv, err = p.GetServer(cctx, provider.ServerName(name), m.Location)
		cancel()
		if err == nil && m.New {
			// A server of that name that somebody else made (see errNotYours).
			srv, err = nil, provider.ErrNotFound
		}
	}
	if errors.Is(err, provider.ErrNotFound) {
		if local.Server != nil || local.Status != nil {
			UpdateState(name, func(st *LocalState) {
				if st.Op == nil && !st.LastUp.After(began) {
					st.Server, st.Status = nil, nil
				}
			})
		}
		return e.buildView(name, m, acc, nil, nil, nil), nil
	}
	if err != nil {
		return e.buildView(name, m, acc, nil, nil, err), nil
	}
	if !deep {
		return e.lastView(name, m, acc, srv), nil
	}
	if lookErr != nil {
		if ctx.Err() == nil {
			// A look that was cut off says nothing about the server.
			UpdateState(name, func(l *LocalState) { l.Silent = e.Now() })
		}
		return e.buildView(name, m, acc, srv, nil, nil), nil
	}
	e.keepLook(name, m, srv, g, began)
	if o.Tools && g.tools == nil && !(IsExisting(m) && m.Existing.WatchOnly) {
		// The check failed. What an earlier one found is not an answer.
		g.status.Tools = nil
	}
	if e.noteSetup(name, m, g.status) && g.tools == nil {
		// The install of the tools ended since the last look, so their logins
		// are open now.
		if state := e.checkTools(ctx, e.Dial(DialSpec{Kind: acc.Kind, Machine: name, Server: srv}), m); state != nil {
			RememberTools(name, state)
			g.status.Tools = state
		}
	}
	v := e.buildView(name, m, acc, srv, g.status, nil)
	v.Services = servicesSeen(m, g.services)
	return v, nil
}

// silentFor is how long a look without an answer still counts for a view
// that does not ask again.
const silentFor = 5 * time.Minute

// lastView is the view of a running server without a question to it: with
// the answer of the last look, and how old that is.
func (e *Engine) lastView(name string, m *config.Machine, acc *config.Account, srv *provider.Server) *MachineView {
	local := LoadState(name)
	if local.Silent.After(local.StatusAt) && e.Now().Sub(local.Silent) < silentFor {
		// It did not answer a moment ago. That stands until it does.
		return e.buildView(name, m, acc, srv, nil, nil)
	}
	if local.Status == nil || local.Server == nil || local.Server.ID != srv.ID || !local.Server.Created.Equal(srv.Created) {
		v := e.buildView(name, m, acc, srv, nil, nil)
		if v.State == StateUnreachable && !v.CutOff {
			// Not asked is not the same as no answer.
			v.State, v.Summary, v.Hint = StateRunning, "Running.", ""
		}
		return v
	}
	v := e.buildView(name, m, acc, srv, local.Status, nil)
	v.StatusAge = e.Now().Sub(local.StatusAt).Seconds()
	v.Services = servicesSeen(m, local.Services)
	if v.StatusAge > 90 && v.State == StateRunning {
		// An old answer must not read like a fresh one.
		v.Summary = "Running. Salvo last looked " + Ago(local.StatusAt, e.Now()) + "."
	}
	return v
}

// servicesOf are the watched services as of the last look.
func (e *Engine) servicesOf(name string, m *config.Machine) []Service {
	return servicesSeen(m, LoadState(name).Services)
}

// servicesSeen puts what a look saw next to the watched services. One that
// was added since then is unknown.
func servicesSeen(m *config.Machine, seen []Service) []Service {
	out := unknownServices(m.Services)
	for _, s := range seen {
		for i := range out {
			if out[i].ID == s.ID {
				out[i] = s
			}
		}
	}
	return out
}

// viewOverLAN looks at a server that does not answer at its usual address on
// its local network. It returns nil when this computer is not there, or when
// the server does not answer there either. The pinned host key proves that
// it is the same server: many networks use the same addresses.
func (e *Engine) viewOverLAN(ctx context.Context, name string, m *config.Machine, acc *config.Account) *MachineView {
	x := m.Existing
	if x.LAN == "" || x.LAN == x.Address || !onNetworkOf(x.LAN, e.Networks()) || LoadState(name).Op != nil {
		return nil
	}
	if err := e.Reach(ctx, x.LAN, sshPort(m)); err != nil {
		return nil
	}
	srv := existingServer(name, m)
	srv.PublicIP = x.LAN
	began := e.Now()
	g, err := e.look(ctx, name, m, acc, srv, false)
	if err != nil {
		return nil
	}
	// The server does not count as on at its usual address, so it is not
	// remembered as the running one.
	e.keepLook(name, m, nil, g, began)
	v := e.buildView(name, m, acc, srv, g.status, nil)
	v.ViaLAN = true
	v.Services = servicesSeen(m, g.services)
	v.Hint = "It does not answer at " + x.Address + ", only on its local network (" + x.LAN + ")."
	if isTailnet(x.Address) {
		v.Hint = "It does not answer over Tailscale, only on its local network (" + x.LAN + ")."
	}
	return v
}

// List looks at every machine at the same time.
func (e *Engine) List(ctx context.Context, deep bool) []*MachineView {
	return e.ListSoon(ctx, deep, nil)
}

// soonGrace is how long ListSoon waits for the servers after the clouds have
// answered. A look over an open connection takes about that long, and then
// the full list comes at once.
const soonGrace = 120 * time.Millisecond

// ListSoon is List for somebody who waits for the first answer. soon receives
// the list as deep=false gives it once every cloud has answered, when the
// servers take longer than that. Each view says how old its status is.
func (e *Engine) ListSoon(ctx context.Context, deep bool, soon func([]*MachineView)) []*MachineView {
	names := e.Cfg.MachineNames()
	out := make([]*MachineView, len(names))
	early := make([]*MachineView, len(names))
	var wg, clouds sync.WaitGroup
	clouds.Add(len(names))
	for i, n := range names {
		wg.Go(func() {
			var once sync.Once
			known := func(v *MachineView) { once.Do(func() { early[i] = v; clouds.Done() }) }
			look := Look{Deep: deep}
			if soon != nil {
				look.known = known
			}
			v, err := e.ViewWith(ctx, n, look)
			if err != nil {
				m := *e.Cfg.Machines[n]
				v = &MachineView{Name: n, Config: m, State: StateError, Error: userMessage(err), Summary: userMessage(err), SSH: "salvo ssh " + n}
				var ue *config.UserError
				if errors.As(err, &ue) {
					v.Hint = ue.Hint
				}
			}
			out[i] = v
			known(v)
		})
	}
	if soon != nil {
		done, answered := make(chan struct{}), make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		go func() { clouds.Wait(); close(answered) }()
		select {
		case <-done:
		case <-answered:
			select {
			case <-done:
			case <-time.After(soonGrace):
				soon(sortViews(early))
			}
		}
	}
	wg.Wait()
	return sortViews(out)
}

func sortViews(out []*MachineView) []*MachineView {
	// Running machines first, then by name.
	rank := map[string]int{StateRunning: 0, StateStarting: 1, StateStopping: 2, StateUnreachable: 3, StateError: 4, StateOff: 5}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].State] != rank[out[j].State] {
			return rank[out[i].State] < rank[out[j].State]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ToolState runs the full tool check on a running machine and remembers the result.
func (e *Engine) ToolState(ctx context.Context, name string) ([]agentapi.Tool, error) {
	state, err := onRunning(ctx, e, name, func(ctx context.Context, m *config.Machine, box Box) ([]agentapi.Tool, error) {
		if IsExisting(m) && m.Existing.WatchOnly {
			return []agentapi.Tool{}, nil
		}
		return e.checkTools(ctx, box, m), nil
	})
	if err != nil {
		return nil, err
	}
	RememberTools(name, state)
	return state, nil
}
