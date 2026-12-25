package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/secrets"
	"github.com/AC40/salvo/internal/tools"
)

// Connect checks credentials and saves the account: secret fields in the
// keychain, the others in the config.
func (e *Engine) Connect(ctx context.Context, name string, kind provider.Kind, creds provider.Credentials, location string) (*provider.Account, error) {
	if err := config.ValidName(name); err != nil {
		return nil, err
	}
	desc, err := provider.Describe(kind)
	if err != nil {
		return nil, err
	}
	for _, f := range desc.Fields {
		if !f.Optional && strings.TrimSpace(creds[f.Key]) == "" {
			return nil, config.Errf(desc.SetupURL, "%s is missing.", f.Label)
		}
	}
	p, err := desc.New(creds)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	acct, err := p.Check(cctx)
	if err != nil {
		if errors.Is(err, provider.ErrUnauthorized) {
			return nil, config.Errf("Make new credentials: "+desc.SetupURL, "%s did not accept these credentials: %s", desc.Title, trimSentinel(err.Error(), provider.ErrUnauthorized))
		}
		return nil, err
	}
	if location == "" {
		location = desc.DefaultLocation
	}
	acc := &config.Account{Kind: kind, Location: location, Fields: map[string]string{}, AccountID: acct.ID, AccountName: acct.Name}
	for _, f := range desc.Fields {
		v := strings.TrimSpace(creds[f.Key])
		key := secrets.ProviderKey(name, f.Key)
		if f.Secret {
			if v == "" {
				_ = e.Secrets.Delete(key)
				continue
			}
			if err := e.Secrets.Set(key, v); err != nil {
				return nil, fmt.Errorf("cannot save to %s: %w", e.Secrets.Where(), err)
			}
		} else if v != "" {
			acc.Fields[f.Key] = v
		}
	}
	e.Cfg.Providers[name] = acc
	e.mu.Lock()
	e.providers[name] = p
	e.mu.Unlock()
	return acct, e.Cfg.Save()
}

// ForeignResources counts what the account of the credentials holds that Salvo
// did not make. Clouds that cannot say count as empty.
func ForeignResources(ctx context.Context, desc provider.Descriptor, creds provider.Credentials) (int, error) {
	p, err := desc.New(creds)
	if err != nil {
		return 0, err
	}
	f, ok := p.(interface {
		Foreign(context.Context) (int, error)
	})
	if !ok {
		return 0, nil
	}
	return f.Foreign(ctx)
}

// Disconnect forgets an account. It refuses while machines use it.
func (e *Engine) Disconnect(name string) error {
	acc, ok := e.Cfg.Providers[name]
	if !ok {
		return config.Errf("", "No cloud account named %q is connected.", name)
	}
	var users []string
	for _, n := range e.Cfg.MachineNames() {
		if e.Cfg.Machines[n].Provider == name {
			users = append(users, n)
		}
	}
	if len(users) > 0 {
		return config.Errf("Remove them first: salvo rm "+users[0], "The machines %s use this account.", strings.Join(users, ", "))
	}
	if desc, err := provider.Describe(acc.Kind); err == nil {
		for _, f := range desc.Fields {
			if f.Secret {
				_ = e.Secrets.Delete(secrets.ProviderKey(name, f.Key))
			}
		}
	}
	delete(e.Cfg.Providers, name)
	return e.Cfg.Save()
}

// NewMachine adds a machine to the config. It makes nothing in the cloud:
// the first `salvo up` does.
func (e *Engine) NewMachine(name string, m config.Machine) error {
	if err := config.ValidNewName(name); err != nil {
		return err
	}
	if _, ok := e.Cfg.Machines[name]; ok {
		return config.Errf("Pick another name, or change it: salvo set "+name+" size=l", "A machine named %q exists already.", name)
	}
	acc, ok := e.Cfg.Providers[m.Provider]
	if !ok {
		return config.Errf("Connect a cloud first: salvo provider add", "No cloud account named %q is connected.", m.Provider)
	}
	m.Defaults()
	if m.Location == "" {
		m.Location = acc.Location
	}
	if err := validateMachine(&m); err != nil {
		return err
	}
	if err := e.checkSize(&m, m.Size); err != nil {
		return err
	}
	m.New = true
	e.Cfg.Machines[name] = &m
	if len(e.Cfg.Machines) == 1 {
		e.Cfg.Settings.DefaultMachine = name
	}
	if err := e.Cfg.Save(); err != nil {
		return err
	}
	return WriteSSHConfig(e.Cfg)
}

// errNotYours is the error for a machine that is new on this computer, while
// the cloud account holds a machine of that name already.
func errNotYours(name string) error {
	return config.Errf("To use that machine here: salvo adopt "+name+". To make your own: salvo rm "+name+", then salvo new with another name.",
		"The cloud account has a machine named %s already. Another computer or another person made it, so Salvo does not touch it.", name)
}

// claim makes sure that the name of a new machine is free in the cloud, and
// from then on what the cloud has under that name is ours. It comes before
// the volume is made: a start that is cut off in the middle of that leaves a
// volume that the next start must know as its own.
func (e *Engine) claim(ctx context.Context, name string, m *config.Machine, p provider.Provider) error {
	if !m.New {
		return nil
	}
	if _, err := p.GetVolume(ctx, provider.VolumeName(name), m.Location); err == nil {
		return errNotYours(name)
	} else if !errors.Is(err, provider.ErrNotFound) {
		return err
	}
	m.New = false
	c, ok := e.Cfg.Machines[name]
	if !ok {
		return nil
	}
	c.New = false
	return e.Cfg.Save()
}

// checkSize catches a size that cannot be right, when this computer knows
// the server types of the machine's location. Without that knowledge every
// name passes, and `salvo up` reports a wrong one.
func (e *Engine) checkSize(m *config.Machine, size string) error {
	need := ParseSize(size)
	if need.Type == "" {
		return nil
	}
	offers := e.cachedOffers(m.Provider, m.Location, 0)
	if len(offers) == 0 {
		return nil
	}
	for _, o := range offers {
		if strings.EqualFold(o.Type, need.Type) {
			return nil
		}
	}
	return config.Errf("Use xs, s, m, l, xl, CPUsxGB such as 8x32, or a server type from: salvo sizes --all",
		"%q is not a size, and %s has no server type with that name.", size, m.Location)
}

func validateMachine(m *config.Machine) error {
	if m.Existing != nil {
		return config.Errf("Add a server of your own with: salvo add <ssh host>", "This machine is a server of your own.")
	}
	if err := config.ValidUser(m.User); err != nil {
		return err
	}
	if m.VolumeGB < 10 || m.VolumeGB > 4000 {
		return config.Errf("", "The volume must have between 10 and 4000 GB, not %d.", m.VolumeGB)
	}
	if m.IdleMinutes < 5 || m.IdleMinutes > 24*60 {
		return config.Errf("For a machine that never stops itself, use always_on=true.", "The idle time must be between 5 minutes and 24 hours, not %d minutes.", m.IdleMinutes)
	}
	if m.Arch != provider.ArchAMD64 && m.Arch != provider.ArchARM64 {
		return config.Errf("", "The architecture must be amd64 or arm64, not %q.", m.Arch)
	}
	valid, unknown := tools.Normalize(m.Tools)
	if len(unknown) > 0 {
		return config.Errf("See the catalog: salvo tools", "Salvo does not know these tools: %s.", strings.Join(unknown, ", "))
	}
	m.Tools = valid
	return nil
}

// Setting is one machine field that `salvo set` changes.
type Setting struct {
	Key  string `json:"key"`
	Help string `json:"help"`
}

// SettableKeys are the machine fields that `salvo set` changes, with help.
var SettableKeys = []Setting{
	{"size", "xs, s, m, l, xl, CPUsxGB such as 8x32, or a server type. Applies at the next up."},
	{"idle", "Minutes without activity before the machine stops itself."},
	{"always_on", "true: only `salvo down` stops the machine."},
	{"max_hours", "Stop after this many hours even when busy. 0 is no limit."},
	{"spot", "true: cheaper compute that the cloud may take back."},
	{"volume_gb", "Grow the volume. It cannot shrink. The machine must be off."},
	{"location", "Only before the first up: the volume lives in one location."},
	{"arch", "amd64 or arm64. Only before the first up."},
	{"user", "The Linux account. Only before the first up."},
	{"tools", "A comma separated list, or +tool and -tool to change the list."},
	{"note", "A free line that shows in lists."},
	{"alerts", "on: Salvo tells you when the machine or a watched service goes down. See: salvo services"},
	{"up", "A server of your own: the command on this computer that starts it when it is off."},
	{"down", "A server of your own: the command that stops it. Empty: systemctl poweroff on the server."},
}

// Set changes one field of a machine.
func (e *Engine) Set(ctx context.Context, name, key, value string) (string, error) {
	orig, ok := e.Cfg.Machines[name]
	if !ok {
		return "", config.Errf("See your machines: salvo ls", "There is no machine named %q.", name)
	}
	m := *orig
	m.Defaults()
	if IsExisting(&m) {
		return e.setExisting(name, orig, key, value)
	}
	_, acc, p, err := e.Machine(name)
	if err != nil {
		return "", err
	}
	_ = acc
	hasVolume := func() bool {
		_, err := p.GetVolume(ctx, provider.VolumeName(name), m.Location)
		return err == nil
	}
	boolOf := func() (bool, error) {
		b, err := strconv.ParseBool(value)
		if err != nil {
			return false, config.Errf("", "%s must be true or false, not %q.", key, value)
		}
		return b, nil
	}
	intOf := func() (int, error) {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(value, "m"), "min"))
		if err != nil {
			return 0, config.Errf("", "%s must be a number, not %q.", key, value)
		}
		return n, nil
	}
	note := ""
	switch key {
	case "size":
		if err := e.checkSize(&m, value); err != nil {
			return "", err
		}
		m.Size = value
		note = "Applies at the next `salvo up`."
	case "idle", "idle_minutes":
		if m.IdleMinutes, err = intOf(); err != nil {
			return "", err
		}
		note = "Applies at the next `salvo up`."
	case "always_on":
		if m.AlwaysOn, err = boolOf(); err != nil {
			return "", err
		}
		note = "Applies at the next `salvo up`."
	case "max_hours":
		if m.MaxHours, err = intOf(); err != nil {
			return "", err
		}
	case "spot":
		if m.Spot, err = boolOf(); err != nil {
			return "", err
		}
		note = "Applies at the next `salvo up`."
	case "note":
		m.Note = value
	case "alerts":
		if m.Alerts, err = parseSwitch(key, value); err != nil {
			return "", err
		}
		note = alertsNote(name, m.Alerts)
	case "tools":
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
		m.Tools = list
		note = "New tools install at the next `salvo up`."
	case "volume_gb":
		n, err := intOf()
		if err != nil {
			return "", err
		}
		if n < m.VolumeGB {
			return "", config.Errf("", "A volume cannot shrink (it has %d GB).", m.VolumeGB)
		}
		if n > m.VolumeGB && hasVolume() {
			if _, err := p.GetServer(ctx, provider.ServerName(name), m.Location); err == nil {
				return "", config.Errf("Stop it first: salvo down "+name, "%s must be off while its volume grows.", name)
			}
			if err := p.ResizeVolume(ctx, provider.VolumeName(name), m.Location, n); err != nil {
				return "", err
			}
			note = "The volume has grown. The file system grows at the next `salvo up`."
		}
		m.VolumeGB = n
	case "location", "arch", "user":
		if hasVolume() {
			return "", config.Errf("Make a new machine for that: salvo new", "The %s of %s is fixed, because its volume exists already.", key, name)
		}
		switch key {
		case "location":
			m.Location = value
		case "arch":
			m.Arch = value
		case "user":
			m.User = value
		}
	default:
		var keys []string
		for _, k := range SettableKeys {
			keys = append(keys, k.Key)
		}
		return "", config.Errf("You can set: "+strings.Join(keys, ", "), "%q is not a setting of a machine.", key)
	}
	if err := validateMachine(&m); err != nil {
		return "", err
	}
	e.Cfg.Machines[name] = &m
	if err := e.Cfg.Save(); err != nil {
		return "", err
	}
	return note, WriteSSHConfig(e.Cfg)
}

// Remove deletes a machine for good: its server, its volume with all data,
// and its entry in the config.
func (e *Engine) Remove(ctx context.Context, name string) error {
	m, _, p, err := e.Machine(name)
	if err != nil {
		return err
	}
	if IsExisting(m) {
		return e.removeExisting(ctx, name, m)
	}
	if m.New {
		// This computer never made anything for it. What the cloud has under
		// that name belongs to somebody else.
		return e.forgetMachine(name)
	}
	if _, err := p.GetServer(ctx, provider.ServerName(name), m.Location); err == nil {
		if _, err := e.Down(ctx, name, DownOptions{Force: true, Reason: "salvo rm"}); err != nil {
			return err
		}
	}
	if err := e.step(name, "volume.delete", "Deleting the volume|Deleted the volume", func(s *Step) error {
		if err := p.DeleteVolume(ctx, provider.VolumeName(name), m.Location); err != nil {
			return err
		}
		s.Detail("all data on it is gone")
		return nil
	}); err != nil {
		return err
	}
	return e.forgetMachine(name)
}

// forgetMachine takes a machine out of the config and the state of this computer.
func (e *Engine) forgetMachine(name string) error {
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

// Finding is one result of `salvo doctor`.
type Finding struct {
	// Level is ok, warn or fail.
	Level string `json:"level"`
	Title string `json:"title"`
	// Detail says what is wrong, and Fix says what to do.
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Doctor checks this computer and every connected account, and looks for
// cloud resources that cost money and that no machine uses.
func (e *Engine) Doctor(ctx context.Context) []Finding {
	var out []Finding
	add := func(level, title, detail, fix string) { out = append(out, Finding{level, title, detail, fix}) }

	if _, err := exec.LookPath("ssh"); err != nil {
		add("fail", "The ssh program", "It is not installed.", "Install OpenSSH.")
	} else {
		add("ok", "The ssh program", "", "")
	}
	if _, err := os.Stat(config.KeyPath()); err != nil {
		add("ok", "Salvo's SSH key", "It is made at the first `salvo up`.", "")
	} else {
		add("ok", "Salvo's SSH key", config.KeyPath(), "")
	}
	if len(e.Cfg.Machines) > 0 {
		if SSHIncluded() {
			add("ok", "`ssh <machine>` works", "Your SSH config includes Salvo's.", "")
		} else {
			add("warn", "`ssh <machine>` is not set up", "Only `salvo ssh <machine>` works.", "Run: salvo ssh-config --install")
		}
	}
	add("ok", "Secrets", "They are in "+e.Secrets.Where()+".", "")
	if len(e.Cfg.Providers) == 0 {
		add("warn", "Cloud accounts", "None is connected.", "Run: salvo setup")
	}

	for _, b := range ImageBuilds() {
		if b.State == BuildRunning {
			add("ok", "The system image", b.Line(e.Now()), "")
		} else {
			add("warn", "The system image did not build", b.Line(e.Now())+" Until then, each start uses plain Ubuntu and installs the tools again.", orText(b.Hint, "Run it yourself and see where it stops: salvo bake"))
		}
	}

	// Every account at the same time: each one is some waits for its cloud.
	names := e.Cfg.AccountNames()
	found := make([][]Finding, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { found[i] = e.doctorAccount(ctx, name) })
	}
	wg.Wait()
	for _, f := range found {
		out = append(out, f...)
	}
	return out
}

// doctorAccount checks one connected account.
func (e *Engine) doctorAccount(ctx context.Context, name string) []Finding {
	var out []Finding
	add := func(level, title, detail, fix string) { out = append(out, Finding{level, title, detail, fix}) }
	acc, p, err := e.Account(name)
	if err != nil {
		add("fail", "Account "+name, userMessage(err), hintOf(err))
		return out
	}
	desc, _ := provider.Describe(acc.Kind)
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()

	// All questions at once. When the credentials do not work, the answers
	// to the others do not count.
	var (
		wg                    sync.WaitGroup
		checkErr, readyErr    error
		inv                   *provider.Inventory
		invErr                error
		ready, canSelfDestroy = true, false
		why                   string
	)
	wg.Go(func() {
		if _, checkErr = p.Check(cctx); checkErr != nil {
			cancel()
		}
	})
	wg.Go(func() { inv, invErr = p.Inventory(cctx) })
	if sd, ok := p.(selfDeleteChecker); ok {
		canSelfDestroy = true
		wg.Go(func() { ready, why, readyErr = sd.SelfDestructReady(cctx, acc.Location) })
	}
	wg.Wait()

	if checkErr != nil {
		add("fail", desc.Title+" ("+name+")", userMessage(checkErr), "Connect it again: salvo provider add "+string(acc.Kind))
		return out
	}
	add("ok", desc.Title+" ("+name+")", "The credentials work.", "")
	if canSelfDestroy && readyErr == nil && !ready {
		add("warn", desc.Title+": servers cannot delete themselves", why, "Until this is fixed, an idle machine keeps running. Stop machines with `salvo down`.")
	}
	if invErr != nil {
		add("warn", desc.Title+": inventory", userMessage(invErr), "")
		return out
	}
	for _, s := range inv.Servers {
		age := Span(e.Now().Sub(s.Created))
		switch {
		case s.Role == provider.RoleBuilder && e.Now().Sub(s.Created) > 30*time.Minute:
			add("fail", "A build server was left behind", fmt.Sprintf("%s runs since %s and costs money.", s.Name, age), "Run: salvo doctor --fix")
		case s.Role == provider.RoleServer && e.machineOf(name, s.Machine) == "":
			add("warn", "A server without a machine", fmt.Sprintf("%s (%s) runs since %s, but this computer has no machine %q.", s.Name, s.Type, age, s.Machine),
				"It may belong to another computer of yours. To take it over: salvo adopt "+s.Machine+". To delete it, use the console of "+desc.Title+".")
		}
	}
	for _, v := range inv.Volumes {
		if v.Machine == "" {
			add("warn", "A volume that belongs to no machine", fmt.Sprintf("%s (%d GB) carries Salvo's label but names no machine. It costs money every month.", v.Name, v.SizeGB),
				"If you do not know it, delete it in the console of "+desc.Title+".")
			continue
		}
		if e.machineOf(name, v.Machine) == "" {
			add("warn", "A volume without a machine", fmt.Sprintf("%s (%d GB) holds the data of a machine %q that this computer does not know.", v.Name, v.SizeGB, v.Machine),
				"To use it here: salvo adopt "+v.Machine)
		}
	}
	if len(inv.Images) > 2 {
		add("warn", desc.Title+": old images", fmt.Sprintf("%d images are stored. One per architecture is enough.", len(inv.Images)), "Run: salvo doctor --fix")
	}
	return out
}

func hintOf(err error) string {
	var ue *config.UserError
	if errors.As(err, &ue) {
		return ue.Hint
	}
	return ""
}

// machineOf returns the config name of the machine that an account's
// resource belongs to, or "" when this computer has no such machine.
func (e *Engine) machineOf(account, machine string) string {
	if m, ok := e.Cfg.Machines[machine]; ok && m.Provider == account && !m.New {
		return machine
	}
	return ""
}

// Fix deletes what Doctor found and what is safe to delete: builders that
// were left behind and images that are not the newest of their architecture.
// It never deletes a volume or a server of a machine.
func (e *Engine) Fix(ctx context.Context) []string {
	var done []string
	for _, name := range e.Cfg.AccountNames() {
		_, p, err := e.Account(name)
		if err != nil {
			continue
		}
		inv, err := p.Inventory(ctx)
		if err != nil {
			continue
		}
		for _, s := range inv.Servers {
			if s.Role == provider.RoleBuilder && e.Now().Sub(s.Created) > 30*time.Minute {
				if p.DeleteServer(ctx, s.Name, s.Location) == nil {
					done = append(done, "Deleted the build server "+s.Name+".")
				}
			}
		}
		newest := map[string]provider.Image{}
		for _, i := range inv.Images {
			k := i.Arch + "|" + i.Location
			if n, ok := newest[k]; !ok || i.Created.After(n.Created) {
				newest[k] = i
			}
		}
		for _, i := range inv.Images {
			if newest[i.Arch+"|"+i.Location].ID != i.ID {
				if p.DeleteImage(ctx, i.ID) == nil {
					done = append(done, "Deleted the old image "+i.Name+".")
				}
			}
		}
	}
	return done
}

// Orphan is a machine that exists in a connected account but not in the
// config of this computer. It was made on another computer.
type Orphan struct {
	Account  string `json:"account"`
	Machine  string `json:"machine"`
	Location string `json:"location"`
	VolumeGB int    `json:"volume_gb"`
	Running  bool   `json:"running"`
}

// Adoptable lists the machines that `salvo adopt` can add to this computer.
func (e *Engine) Adoptable(ctx context.Context) []Orphan {
	var out []Orphan
	for _, name := range e.Cfg.AccountNames() {
		_, p, err := e.Account(name)
		if err != nil {
			continue
		}
		inv, err := p.Inventory(ctx)
		if err != nil {
			continue
		}
		running := map[string]bool{}
		for _, s := range inv.Servers {
			running[s.Machine] = true
		}
		for _, v := range inv.Volumes {
			if v.Machine == "" || e.machineOf(name, v.Machine) != "" || config.ValidName(v.Machine) != nil {
				continue
			}
			out = append(out, Orphan{Account: name, Machine: v.Machine, Location: v.Location, VolumeGB: v.SizeGB, Running: running[v.Machine]})
		}
	}
	return out
}

// Adopt adds a machine that exists in the cloud to this computer's config.
// user is the Linux account that the machine was made with; empty means the
// default of this computer.
func (e *Engine) Adopt(ctx context.Context, account, machine, user string) error {
	acc, p, err := e.Account(account)
	if err != nil {
		return err
	}
	// The name comes from a label in the cloud, and it becomes a file name
	// and a part of the SSH config.
	if err := config.ValidName(machine); err != nil {
		return err
	}
	if m, ok := e.Cfg.Machines[machine]; ok && !m.New {
		return config.Errf("", "This computer knows %q already.", machine)
	}
	inv, err := p.Inventory(ctx)
	if err != nil {
		return err
	}
	for _, v := range inv.Volumes {
		if v.Machine != machine {
			continue
		}
		m := config.Machine{Provider: account, Location: v.Location, VolumeGB: v.SizeGB, Tools: tools.Defaults(), User: user}
		m.Defaults()
		if err := validateMachine(&m); err != nil {
			return err
		}
		e.Cfg.Machines[machine] = &m
		if len(e.Cfg.Machines) == 1 {
			e.Cfg.Settings.DefaultMachine = machine
		}
		if err := e.Cfg.Save(); err != nil {
			return err
		}
		// The tools are on the volume already.
		UpdateState(machine, func(st *LocalState) { st.ToolsReady, st.ToolsHash = true, tools.Hash(m.Tools) })
		return WriteSSHConfig(e.Cfg)
	}
	_ = acc
	return config.Errf("See what is there: salvo doctor", "The account %s has no volume of a machine named %q.", account, machine)
}

// CostSummary is spending over a time span.
type CostSummary struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Currency string    `json:"currency"`
	// Total is what the sessions cost, with tax. A running session counts
	// with its cost so far, as of Salvo's last look at the machine.
	Total float64 `json:"total"`
	// AlwaysOn is what the same machines would have cost if they had run the whole time.
	AlwaysOn float64 `json:"always_on"`
	// Saved is AlwaysOn minus Total.
	Saved    float64        `json:"saved"`
	Hours    float64        `json:"hours"`
	Sessions int            `json:"sessions"`
	Machines []MachineCost  `json:"machines"`
	Days     []DayCost      `json:"days"`
	Recent   []SessionEntry `json:"recent"`
	// Month is the same for the current calendar month, whatever the span
	// of the summary is.
	Month MonthCost `json:"month"`
}

// MonthCost is the spending of the current calendar month.
type MonthCost struct {
	// Name is the month in words, for example "December".
	Name     string  `json:"name"`
	Total    float64 `json:"total"`
	AlwaysOn float64 `json:"always_on"`
	Saved    float64 `json:"saved"`
	Hours    float64 `json:"hours"`
	Sessions int     `json:"sessions"`
}

// MachineCost is the spending of one machine.
type MachineCost struct {
	Name     string  `json:"name"`
	Total    float64 `json:"total"`
	Hours    float64 `json:"hours"`
	Sessions int     `json:"sessions"`
	Currency string  `json:"currency"`
}

// DayCost is the spending of one day.
type DayCost struct {
	Day   string  `json:"day"` // 2006-01-02
	Total float64 `json:"total"`
	Hours float64 `json:"hours"`
}

// RunningReason is the reason of a session record for a machine that still runs.
const RunningReason = "running now"

// runningSessions returns a record for each machine that runs now, with its
// cost so far as of the last look at it. The agent writes the true record
// when the session ends; until then the ledger has nothing, and the totals
// would leave out the session that costs money right now. A machine whose
// session the ledger has already is left out.
func (e *Engine) runningSessions(ledger []agentapi.SessionRecord) []agentapi.SessionRecord {
	var out []agentapi.SessionRecord
	for name := range e.Cfg.Machines {
		st := LoadState(name)
		if r, ok := runningSession(name, st, ledger); ok {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// runningSession is the record of the session that runs now, from the
// local state.
func runningSession(name string, st *LocalState, ledger []agentapi.SessionRecord) (agentapi.SessionRecord, bool) {
	if st == nil || st.Server == nil || st.Status == nil || st.Status.Billing.Cost <= 0 || st.Status.Created.IsZero() {
		return agentapi.SessionRecord{}, false
	}
	b := st.Status.Billing
	start := st.Status.Created.UTC()
	for _, h := range ledger {
		if d := h.Start.Sub(start); h.Machine == name && d > -3*time.Minute && d < 3*time.Minute {
			return agentapi.SessionRecord{}, false
		}
	}
	end := st.StatusAt
	if end.IsZero() || end.Before(start) {
		end = st.Status.Now
	}
	billed := 0
	if b.Hourly > 0 {
		billed = int(b.Cost / b.Hourly * 3600)
	}
	return agentapi.SessionRecord{
		Machine: name, Provider: st.Status.Provider, Type: st.Status.Type,
		Start: start, End: end.UTC(),
		BilledSeconds: billed, Hourly: b.Hourly, Cost: b.Cost, Currency: b.Currency,
		Reason: RunningReason, Spot: st.Server.Spot,
	}, true
}

// SessionEntry is one session for the list of recent sessions.
type SessionEntry struct {
	agentapi.SessionRecord
	// CostWithTax is Cost with the configured tax.
	CostWithTax float64 `json:"cost_with_tax"`
}

// Cost sums the ledger and the running sessions over the last days days.
// Sessions in different currencies are not converted: the summary uses the
// currency of most sessions and leaves the others out of the total.
func (e *Engine) Cost(days int) *CostSummary {
	now := e.Now()
	from := now.AddDate(0, 0, -days)
	sum := &CostSummary{From: from, To: now}
	recs := Ledger()
	recs = append(recs, e.runningSessions(recs)...)
	count := map[string]int{}
	for _, r := range recs {
		if r.End.After(from) {
			count[r.Currency]++
		}
	}
	for c, n := range count {
		if n > count[sum.Currency] || sum.Currency == "" {
			sum.Currency = c
		}
	}
	perMachine := map[string]*MachineCost{}
	perDay := map[string]*DayCost{}
	for _, r := range recs {
		if !r.End.After(from) {
			continue
		}
		cost := e.WithTax(r.Cost)
		hours := float64(r.BilledSeconds) / 3600
		mc := perMachine[r.Machine]
		if mc == nil {
			mc = &MachineCost{Name: r.Machine, Currency: r.Currency}
			perMachine[r.Machine] = mc
		}
		mc.Total += cost
		mc.Hours += hours
		mc.Sessions++
		sum.Recent = append(sum.Recent, SessionEntry{SessionRecord: r, CostWithTax: cost})
		if r.Currency != sum.Currency {
			continue
		}
		sum.Total += cost
		sum.Hours += hours
		sum.Sessions++
		// What would this machine have cost if it had never stopped? Its
		// hourly price for every hour of the span since its first session.
		day := r.End.Local().Format("2006-01-02")
		dc := perDay[day]
		if dc == nil {
			dc = &DayCost{Day: day}
			perDay[day] = dc
		}
		dc.Total += cost
		dc.Hours += hours
	}
	// Always-on cost: for each machine, the span from its first session in
	// the window to now, at the price of its most recent session.
	first := map[string]time.Time{}
	rate := map[string]float64{}
	for _, r := range recs {
		if !r.End.After(from) || r.Currency != sum.Currency {
			continue
		}
		start := r.Start
		if start.Before(from) {
			start = from
		}
		if t, ok := first[r.Machine]; !ok || start.Before(t) {
			first[r.Machine] = start
		}
		rate[r.Machine] = e.WithTax(r.Hourly)
	}
	for m, t := range first {
		sum.AlwaysOn += now.Sub(t).Hours() * rate[m]
	}
	if sum.AlwaysOn > sum.Total {
		sum.Saved = sum.AlwaysOn - sum.Total
	}
	for _, mc := range perMachine {
		sum.Machines = append(sum.Machines, *mc)
	}
	sort.Slice(sum.Machines, func(i, j int) bool { return sum.Machines[i].Total > sum.Machines[j].Total })
	for d := 0; d < days && d < 62; d++ {
		day := now.AddDate(0, 0, -d).Format("2006-01-02")
		if dc := perDay[day]; dc != nil {
			sum.Days = append(sum.Days, *dc)
		} else {
			sum.Days = append(sum.Days, DayCost{Day: day})
		}
	}
	sort.Slice(sum.Days, func(i, j int) bool { return sum.Days[i].Day < sum.Days[j].Day })
	sort.Slice(sum.Recent, func(i, j int) bool { return sum.Recent[i].End.After(sum.Recent[j].End) })
	if len(sum.Recent) > 30 {
		sum.Recent = sum.Recent[:30]
	}

	// The calendar month, counted the same way.
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	sum.Month.Name = now.Month().String()
	mFirst := map[string]time.Time{}
	mRate := map[string]float64{}
	for _, r := range recs {
		if r.End.Before(monthStart) || r.Currency != sum.Currency {
			continue
		}
		sum.Month.Total += e.WithTax(r.Cost)
		sum.Month.Hours += float64(r.BilledSeconds) / 3600
		sum.Month.Sessions++
		start := r.Start
		if start.Before(monthStart) {
			start = monthStart
		}
		if t, ok := mFirst[r.Machine]; !ok || start.Before(t) {
			mFirst[r.Machine] = start
		}
		mRate[r.Machine] = e.WithTax(r.Hourly)
	}
	for m, t := range mFirst {
		sum.Month.AlwaysOn += now.Sub(t).Hours() * mRate[m]
	}
	if sum.Month.AlwaysOn > sum.Month.Total {
		sum.Month.Saved = sum.Month.AlwaysOn - sum.Month.Total
	}
	return sum
}
