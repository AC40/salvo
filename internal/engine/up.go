package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/image"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/tools"
)

// UpOptions change one `salvo up`.
type UpOptions struct {
	// Size overrides the size of the machine for this session only.
	Size string
	// Spot overrides the machine's spot setting for this session only.
	Spot *bool
	// ReadyOnly returns as soon as the machine can be used and leaves out
	// what the caller does not need, such as the check of the logins. It is
	// for `salvo ssh` and for ssh itself, which wait to connect.
	ReadyOnly bool
	// reinstall installs the tools again, also when they are there.
	reinstall bool
	// defaultTools is set by `salvo add` without a tool list: the first up
	// of an existing server picks the tools.
	defaultTools bool
	// noWake is set by `salvo add`: it does not run a start command that
	// Salvo made a moment ago from what the server said.
	noWake bool
}

// UpResult is what `salvo up` reports at the end.
type UpResult struct {
	View *MachineView `json:"machine"`
	// AlreadyUp is true when the machine ran before the command.
	AlreadyUp bool    `json:"already_up"`
	Seconds   float64 `json:"seconds"`
	// ReadySeconds is the time until the user could log in and work. The
	// rest of Seconds went into things that nobody waits for.
	ReadySeconds float64 `json:"ready_seconds"`
	// NewVolume is true when this command made the machine's volume.
	NewVolume bool `json:"new_volume"`
	// NeedLogin lists the tools that wait for a login, in order. While the
	// tools still install, these are the logins that will be open.
	NeedLogin []string `json:"need_login,omitempty"`
	// ToolsInstalling is true when the tools install on the server right now
	// (see agentapi.Status.Setup).
	ToolsInstalling bool `json:"tools_installing,omitempty"`
	// ImageBuilding is true when Salvo builds the system image in the
	// background, so that later starts are faster.
	ImageBuilding bool `json:"image_building,omitempty"`
	// CannotStopItself is true when the server has no right to delete itself.
	// It then costs money until `salvo down`. Warnings says why.
	CannotStopItself bool     `json:"cannot_stop_itself,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// RecipeHash identifies the image that this Salvo version builds.
func (e *Engine) RecipeHash() string {
	pkgs := append([]string(nil), e.Cfg.Settings.Packages...)
	pkgs = append(pkgs, "tools-"+tools.SystemHash())
	return image.Hash(pkgs)
}

// pickImage returns the newest image that servers of arch in location can
// start from, or nil.
func pickImage(images []provider.Image, arch, location string) *provider.Image {
	var fit []provider.Image
	for _, i := range images {
		if i.Arch == arch && (i.Location == "" || i.Location == location) {
			fit = append(fit, i)
		}
	}
	if len(fit) == 0 {
		return nil
	}
	sort.Slice(fit, func(i, j int) bool { return fit[i].Created.After(fit[j].Created) })
	return &fit[0]
}

// authorizedKeys returns Salvo's own key and the user's default public keys.
// With the user's keys on the machine, plain ssh and editors work too, also
// from a setup that does not read Salvo's SSH config.
func authorizedKeys() ([]string, error) {
	own, err := remote.EnsureKey(config.KeyPath(), "salvo")
	if err != nil {
		return nil, fmt.Errorf("cannot make Salvo's SSH key: %w", err)
	}
	keys := []string{own}
	home, _ := os.UserHomeDir()
	matches, _ := filepath.Glob(filepath.Join(home, ".ssh", "id_*.pub"))
	sort.Strings(matches)
	for _, f := range matches {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
		if (strings.HasPrefix(line, "ssh-") || strings.HasPrefix(line, "ecdsa-") || strings.HasPrefix(line, "sk-")) && len(keys) < 6 {
			keys = append(keys, line)
		}
	}
	return keys, nil
}

func (e *Engine) prepared(account, location string) bool {
	st, err := os.Stat(preparedFile(account, location))
	return err == nil && e.Now().Sub(st.ModTime()) < 24*time.Hour
}

func (e *Engine) markPrepared(account, location string) {
	f := preparedFile(account, location)
	_ = os.MkdirAll(filepath.Dir(f), 0o700)
	_ = os.WriteFile(f, nil, 0o600)
}

func describeOffer(o provider.Offer) string {
	return fmt.Sprintf("%s · %d CPUs, %s GB", o.Type, o.CPUs, trimFloat(o.MemGB))
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.1f", f)
	return strings.TrimSuffix(s, ".0")
}

// Money formats a price with its currency sign.
func Money(amount float64, currency string, digits int) string {
	sign := map[string]string{"EUR": "€ ", "USD": "$", "GBP": "£"}[currency]
	if sign == "" {
		return fmt.Sprintf("%.*f %s", digits, amount, currency)
	}
	return fmt.Sprintf("%s%.*f", sign, digits, amount)
}

// future is a result that another goroutine works on.
type future[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// async starts fn at once. The caller takes the result with get.
func async[T any](fn func() (T, error)) *future[T] {
	f := &future[T]{done: make(chan struct{})}
	go func() {
		defer close(f.done)
		f.val, f.err = fn()
	}()
	return f
}

func (f *future[T]) get() (T, error) {
	<-f.done
	return f.val, f.err
}

// Up starts a machine, or makes sure that a running one is ready.
//
// The user waits for this command, so three rules hold. Questions to the
// cloud go out at the same time. The server is ready as soon as the user can
// log in and /home is there (the event "ready"). Everything after that, such
// as the install of the tools and the build of the image, happens behind it.
func (e *Engine) Up(ctx context.Context, name string, o UpOptions) (*UpResult, error) {
	start := e.Now()
	m, acc, p, err := e.Machine(name)
	if err != nil {
		return nil, err
	}
	if IsExisting(m) {
		return e.upExisting(ctx, name, m, o)
	}
	if o.Size != "" {
		m.Size = o.Size
	}
	if o.Spot != nil {
		m.Spot = *o.Spot
	}
	done, err := e.beginOp(name, "up")
	if err != nil {
		return nil, err
	}
	defer done()
	desc, _ := provider.Describe(acc.Kind)
	res := &UpResult{}

	// These questions change nothing in the cloud, so they all go out now.
	// The steps below wait for the answers one after the other.
	qctx, stopAsking := context.WithCancel(ctx)
	defer stopAsking()
	look := async(func() (*provider.Server, error) { return p.GetServer(qctx, provider.ServerName(name), m.Location) })
	images := async(func() ([]provider.Image, error) { return p.Images(qctx, m.Location) })
	// A machine that ran before has a volume. When it is not there, this is
	// not the time to make an empty one.
	var home *future[error]
	if !m.New && !LoadState(name).LastUp.IsZero() {
		home = async(func() (error, error) {
			_, err := p.GetVolume(qctx, provider.VolumeName(name), m.Location)
			return err, nil
		})
	}
	offersF := async(func() ([]provider.Offer, error) { return e.Offers(qctx, m.Provider, m.Location, 10*time.Minute) })

	// 1. Is it up already?
	var srv *provider.Server
	if err := e.step(name, "look", "Looking at "+desc.Title+"|Looked at "+desc.Title, func(s *Step) error {
		got, err := look.get()
		if errors.Is(err, provider.ErrNotFound) {
			s.Detail("%s is off", name)
			return nil
		}
		if err != nil {
			return err
		}
		if m.New {
			return errNotYours(name)
		}
		srv = got
		s.Detail("%s runs on %s", name, got.Type)
		return nil
	}); err != nil {
		return nil, err
	}
	if srv != nil {
		res.AlreadyUp = true
		e.warnSelfDelete(name, e.selfDeleteProblem(qctx, m, p), res)
		return e.finishUp(ctx, finish{name: name, m: m, acc: acc, p: p, srv: srv, o: o, res: res, start: start, stock: LoadState(name).unfinished(srv)})
	}

	// 2. The shared things: network, firewall, identity.
	if !e.prepared(m.Provider, m.Location) {
		if err := e.step(name, "prepare", "Checking the network and the firewall|Checked the network and the firewall", func(s *Step) error {
			if err := p.Prepare(ctx, m.Location); err != nil {
				return err
			}
			e.markPrepared(m.Provider, m.Location)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	// Can the server delete itself later? If not, it costs money until
	// somebody stops it, so the user must hear it before it starts.
	problem := e.selfDeleteProblem(qctx, m, p)

	// 3. The image. Without one, the machine starts from the cloud's own
	// Ubuntu when the provider knows how, and Salvo builds the image later.
	var img *provider.Image
	stock, canStock := p.(provider.StockStarter)
	missing := false
	if err := e.step(name, "image", "Finding the image|Found the image", func(s *Step) error {
		list, err := images.get()
		if err != nil {
			return err
		}
		img = pickImage(list, m.Arch, m.Location)
		missing = img == nil
		switch {
		case missing && canStock:
			s.Skip("none yet. This start uses plain Ubuntu, and Salvo builds the image in the background")
		case missing:
			s.Skip("none yet, building one now. This happens once and takes a few minutes")
		default:
			s.Detail("from %s", img.Created.Local().Format("2 Jan"))
		}
		return nil
	}); err != nil {
		return nil, err
	}
	switch {
	case missing && !canStock:
		img, err = e.bake(ctx, bakeJob{machine: name, account: m.Provider, location: m.Location, arch: m.Arch})
		if err != nil {
			return nil, err
		}
	case !missing && img.Recipe != e.RecipeHash():
		e.note(name, "A newer system image is ready to build. Run `salvo bake` when you have a few minutes.")
	}
	e.warnSelfDelete(name, problem, res)

	// 4. The volume.
	var vol *provider.Volume
	if err := e.step(name, "volume", "Finding the volume|Found the volume", func(s *Step) error {
		if err := e.claim(ctx, name, m, p); err != nil {
			return err
		}
		if home != nil {
			if err, _ := home.get(); errors.Is(err, provider.ErrNotFound) {
				return config.Errf("Is this the right account? Connect the one it was made in: salvo provider add. If you deleted the volume, start fresh: salvo rm "+name+", then salvo new "+name,
					"%s ran before, but the account %q has no volume for it now. Salvo does not make an empty one in its place.", name, m.Provider)
			}
		}
		v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{
			Name: provider.VolumeName(name), Location: m.Location, SizeGB: m.VolumeGB, Machine: name, Async: true,
		})
		if err != nil {
			return err
		}
		vol, res.NewVolume = v, created
		if created {
			s.Done("Made a new volume")
			s.Detail("%d GB in %s. It holds /home and it stays", v.SizeGB, v.Location)
			// A new volume gets a new host key at the first boot. Forget the
			// key of an older machine with the same name.
			forgetHostKey(name)
			UpdateState(name, func(st *LocalState) { st.ToolsReady, st.Status, st.Tools = false, nil, nil })
		} else {
			s.Detail("%d GB", v.SizeGB)
			if v.Attached != "" {
				return config.Errf("If no server of this machine runs, wait a minute and try again.",
					"The volume of %s is still attached to a server (%s).", name, v.Attached)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// The cloud finishes a new volume while the server boots.
	if set, ok := p.(provider.Settler); ok {
		settled := async(func() (struct{}, error) {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			return struct{}{}, set.Settle(cctx)
		})
		defer func() {
			if _, err := settled.get(); err != nil {
				e.warn(name, "", "The volume works, but one step on it failed: %s", userMessage(err))
			}
		}()
	}

	// 5. The server.
	keys, err := authorizedKeys()
	if err != nil {
		return nil, err
	}
	machineDoc := agentapi.Machine{
		Name: name, Provider: string(acc.Kind), Location: m.Location, User: m.User,
		AuthorizedKeys: keys, VolumeDevices: vol.DeviceHints, Role: provider.RoleServer,
		Idle:     agentapi.IdlePolicy{Minutes: m.IdleMinutes, Never: m.AlwaysOn, MaxHours: m.MaxHours},
		Timezone: localZone(),
		Tools:    m.Tools,
	}
	var offer provider.Offer
	if err := e.step(name, "server", "Starting the server|Started the server", func(s *Step) error {
		offers, err := offersF.get()
		if err != nil {
			// The question went out early. On a new account the cloud may not
			// have been ready for it before the network was prepared.
			if offers, err = e.Offers(ctx, m.Provider, m.Location, 0); err != nil {
				return err
			}
		}
		need := ParseSize(m.Size)
		cands := Candidates(acc.Kind, offers, need, m.Arch, m.Spot)
		if len(cands) == 0 {
			// The cached list may be stale. Ask the cloud once more.
			if offers, err = e.Offers(ctx, m.Provider, m.Location, 0); err != nil {
				return err
			}
			if cands = Candidates(acc.Kind, offers, need, m.Arch, m.Spot); len(cands) == 0 {
				return noOfferError(m, need, offers)
			}
		}
		if fit := fitImage(cands, img); len(fit) > 0 {
			cands = fit
		} else if canStock {
			// The image comes from a server with a larger disk. The cloud's
			// own Ubuntu fits every server.
			img = nil
		} else {
			return config.Errf("Build the image again, on the smallest server type: salvo bake",
				"The system image needs a server disk of %d GB, and the server types of size %s have less.", img.DiskGB, need.Label)
		}
		machineDoc.HostProof = newHostProof(name, img == nil)
		userData, _ := json.Marshal(machineDoc)
		if img == nil {
			userData = stock.StockUserData(userData, keys)
			UpdateState(name, func(st *LocalState) { st.Bootstrap, st.BootstrapAt = bootstrapPending, e.Now() })
		}
		var last error
		best := cands[0]
		for _, c := range cands {
			s.Retitle("Starting the server on %s", c.Type)
			got, err := p.CreateServer(ctx, provider.ServerSpec{
				Name: provider.ServerName(name), Machine: name, Role: provider.RoleServer,
				Location: m.Location, Type: c.Type, Arch: c.Arch, Image: img, VolumeID: vol.ID,
				AuthorizedKeys: keys, UserData: userData, Spot: m.Spot, SelfDestruct: true,
			})
			if err == nil {
				srv, offer = got, c
				break
			}
			last = err
			if !errors.Is(err, provider.ErrNoCapacity) {
				return err
			}
			s.Log(c.Type + " is sold out right now, trying the next type")
		}
		if srv == nil {
			return config.Errf("Try again in a few minutes, or try another size: salvo up "+name+" --size l",
				"Every server type that fits is sold out in %s right now. The cloud said: %s", m.Location, trimSentinel(last.Error(), provider.ErrNoCapacity)).WithCode(config.CodeSoldOut)
		}
		hourly := price(offer, m.Spot)
		if hourly > price(best, m.Spot)*1.5 {
			e.warn(name, "It costs more per hour than usual. To wait for the cheaper type instead: salvo down "+name+", and try again later.",
				"The cheaper server types are sold out, so %s runs on %s.", name, offer.Type)
		}
		kind := ""
		if m.Spot && offer.SpotHourly > 0 {
			kind = ", spot"
		}
		s.Detail("%s in %s · %s per hour%s", describeOffer(offer), m.Location, Money(e.WithTax(hourly), offer.Currency, 3), kind)
		return nil
	}); err != nil {
		// Bootstrap stays: when only the answer of the cloud got lost, there
		// is a server, and the next `salvo up` must go on there.
		return nil, err
	}
	UpdateState(name, func(st *LocalState) {
		st.Server, st.Offer, st.LastUp, st.Status, st.Bootstrap = srv, &offer, e.Now(), nil, ""
		if img == nil {
			st.Bootstrap = srv.ID
		}
	})

	// From here on a failure must not leave a server behind that nobody
	// watches: it would cost money until somebody notices.
	res2, err := e.finishUp(ctx, finish{name: name, m: m, acc: acc, p: p, srv: srv, offer: &offer, o: o, res: res, start: start, stock: img == nil})
	if err != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		_ = e.step(name, "rollback", "Deleting the server again, so that it does not cost money|Deleted the server again, so that it does not cost money", func(s *Step) error {
			ours, derr := deleteOwn(cctx, p, srv, m.Location)
			if derr != nil {
				return config.Errf("Delete it by hand: salvo down "+name+" --force", "The server could not be deleted: %v", derr)
			}
			UpdateState(name, func(st *LocalState) { st.Server, st.Status, st.Bootstrap = nil, nil, "" })
			if !ours {
				s.Skip("another computer started %s meanwhile, and its server stays", name)
				return nil
			}
			s.Detail("the volume is safe")
			return nil
		})
		return nil, err
	}
	if missing && canStock {
		res2.ImageBuilding = e.startBake(name, m.Provider, m.Location, m.Arch)
	}
	return res2, nil
}

// deleteOwn deletes srv, unless a newer server has its name by now. This
// computer may have slept since it made srv: srv then deleted itself, and
// another computer may work on the machine. It reports whether the name was
// still srv's.
func deleteOwn(ctx context.Context, p provider.Provider, srv *provider.Server, location string) (bool, error) {
	cur, err := p.GetServer(ctx, srv.Name, location)
	if errors.Is(err, provider.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	// Azure gives a new server the ID of the old one.
	if cur.ID != srv.ID || !srv.Created.IsZero() && cur.Created.Sub(srv.Created).Abs() > time.Minute {
		return false, nil
	}
	return true, p.DeleteServer(ctx, srv.Name, location)
}

// finish is everything finishUp needs to know about a start.
type finish struct {
	name string
	m    *config.Machine
	acc  *config.Account
	p    provider.Provider
	srv  *provider.Server
	// offer is set when this command made the server.
	offer *provider.Offer
	// stock is true when the server started from the cloud's own Ubuntu and
	// has no agent yet.
	stock bool
	o     UpOptions
	res   *UpResult
	start time.Time
}

// armOf is the document that turns the idle watch on.
func (e *Engine) armOf(ctx context.Context, f finish) (*agentapi.Arm, error) {
	desc, _ := provider.Describe(f.acc.Kind)
	arm := &agentapi.Arm{
		Type: f.srv.Type, BillingUnit: string(desc.Billing.Unit), MinSeconds: desc.Billing.MinSeconds,
		Created: f.srv.Created, ServerID: f.srv.ID, Spot: f.srv.Spot, Currency: desc.Currency,
	}
	if f.offer != nil {
		arm.Hourly, arm.Currency = price(*f.offer, f.srv.Spot), f.offer.Currency
	}
	secrets, err := f.p.SelfDestructSecrets(ctx)
	if err != nil {
		return nil, err
	}
	arm.Secrets = secrets
	return arm, nil
}

// bootTimeout is how long a start waits for SSH.
const bootTimeout = 4 * time.Minute

// finishUp brings a server that exists to the ready state (SSH, volume, idle
// watch), says so, and then does what can wait: the agent, the tools.
func (e *Engine) finishUp(ctx context.Context, f finish) (*UpResult, error) {
	name, m, srv, res := f.name, f.m, f.srv, f.res
	box := e.Dial(DialSpec{Kind: f.acc.Kind, Machine: name, Server: srv})
	defer box.Close()

	var arm *agentapi.Arm
	if f.offer != nil {
		// Clouds give an address out again soon. A shared connection that is
		// left over from the last server at this address would hang.
		box.Close()
		var err error
		if arm, err = e.armOf(ctx, f); err != nil {
			return nil, err
		}
	}

	proving := LoadState(name).HostProof != ""
	var at *opened
	if err := e.step(name, "ssh", "Waiting for the server to boot|The server booted", func(s *Step) error {
		if f.stock {
			if err := e.makeMachine(ctx, f); err != nil {
				return err
			}
			// The connection is proven, and the next command goes over it.
			proving = false
		}
		first := arm
		if proving {
			first = nil
		}
		var err error
		at, err = openBox(ctx, box, bootTimeout, first)
		return err
	}); err != nil {
		return nil, err
	}

	// Nobody has proven yet that this is the server that Salvo made. The agent
	// must be up to date to answer, and nothing secret goes out before that.
	if proving {
		if e.AgentBinary != nil && e.AgentVersion != "" && at.agentVersion != e.AgentVersion {
			if err := e.step(name, "agent", "Updating the agent on the server|Updated the agent on the server", func(s *Step) error {
				bin, err := e.AgentBinary(srv.Arch)
				if err != nil {
					return err
				}
				s.Detail("%s → %s", orDash(at.agentVersion), e.AgentVersion)
				return box.InstallAgent(ctx, bin)
			}); err != nil {
				return nil, err
			}
			at.agentVersion = e.AgentVersion
		}
		if err := e.checkHostProof(ctx, name, box); err != nil {
			return nil, err
		}
	}

	status := at.status
	if err := e.step(name, "mount", "Mounting the volume|Mounted the volume", func(s *Step) error {
		deadline := e.Now().Add(150 * time.Second)
		last := at.statusErr
		for {
			if status != nil && status.VolumeMounted {
				if status.VolumeNew {
					res.NewVolume = true
				}
				s.Detail("/home, %s of %s GB used", trimFloat(status.System.HomeUsedGB), trimFloat(status.System.HomeTotalGB))
				return nil
			}
			if status != nil && len(status.Problems) > 0 {
				last = errors.New(strings.Join(status.Problems, " "))
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e.Now().After(deadline) {
				if last == nil {
					last = errors.New("the agent did not report a mounted volume")
				}
				return config.Errf("Look at the boot log: salvo ssh "+name+" --root journalctl -u salvo-prepare",
					"The volume did not mount as /home: %v", last)
			}
			time.Sleep(500 * time.Millisecond)
			st, err := box.Status(ctx)
			if err != nil {
				last = err
			}
			status = st
		}
	}); err != nil {
		return nil, err
	}

	// Arm the watchdog. From now on the server deletes itself when it is idle.
	// A server that holds an older API token gets the new one: with the old
	// one it could not delete itself any more.
	if arm == nil {
		var err error
		if arm, err = e.armOf(ctx, f); err != nil {
			return nil, err
		}
	}
	armKey := secretsKey(arm.Secrets)
	switch {
	case at.armed:
		UpdateState(name, func(st *LocalState) { st.ArmKey = armKey })
	case status.Armed && LoadState(name).ArmKey != armKey:
		status.Armed = false
		arm.Hourly, arm.Currency = status.Billing.Hourly, status.Billing.Currency
	}
	if at.armed || !status.Armed {
		if err := e.step(name, "arm", "Turning on the idle watch|Turned on the idle watch", func(s *Step) error {
			if !status.Armed {
				if f.offer == nil && arm.Hourly == 0 {
					// The server ran before this command and was never armed. Find its price.
					if offers, err := e.Offers(ctx, m.Provider, m.Location, 6*time.Hour); err == nil {
						for i := range offers {
							if offers[i].Type == srv.Type {
								f.offer = &offers[i]
								arm.Hourly, arm.Currency = price(offers[i], srv.Spot), offers[i].Currency
							}
						}
					}
				}
				if err := box.Arm(ctx, *arm); err != nil {
					return err
				}
				UpdateState(name, func(st *LocalState) { st.ArmKey = armKey })
				status.Armed = true
			}
			desc, _ := provider.Describe(f.acc.Kind)
			switch {
			case m.AlwaysOn:
				s.Detail("off for this machine: it stays up until `salvo down`")
			case res.CannotStopItself:
				s.Detail("it sees when %s is idle, but it cannot stop it", name)
			case desc.Billing.Unit == provider.BillHour:
				s.Detail("stops after %d idle minutes, at the end of a paid hour", m.IdleMinutes)
			default:
				s.Detail("stops after %d idle minutes", m.IdleMinutes)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}

	// The user can work now.
	if !f.o.reinstall {
		e.noteSetup(name, m, status)
	}
	local := LoadState(name)
	wantHash := tools.HashOf(ToolIDs(m))
	needTools := !local.ToolsReady || local.ToolsHash != wantHash || status.Bare || f.o.reinstall
	if !res.NewVolume {
		status.Tools = local.Tools
	}
	e.ready(f, status)

	// Everything below runs behind the user's back. A failure here must not
	// take the machine away: it is a warning.
	MergeLedger(at.sessions)
	if f.offer != nil {
		// The price and the stop time are there only after the arming.
		if st, err := box.Status(ctx); err == nil {
			st.Tools = status.Tools
			status = st
		}
	}
	current := at.agentVersion
	if e.AgentBinary != nil && e.AgentVersion != "" && current != e.AgentVersion && (needTools || !f.o.ReadyOnly) {
		e.updateAgent(ctx, box, name, srv.Arch, current)
	}
	if needTools {
		e.startTools(ctx, box, name, m, status, wantHash, res)
	}

	// What still waits for a login? Logins are on the volume, so when all of
	// them were done before, there is nothing to ask.
	switch {
	case res.ToolsInstalling:
		res.NeedLogin = expectedLogins(ToolIDs(m), status.Tools)
	case !f.o.ReadyOnly:
		if len(status.Tools) == 0 || len(tools.NeedLogin(status.Tools)) > 0 || res.AlreadyUp {
			status.Tools = e.checkTools(ctx, box, m)
			res.NeedLogin = tools.NeedLogin(status.Tools)
		}
	}
	UpdateState(name, func(st *LocalState) { st.Status, st.StatusAt, st.Tools = status, e.Now(), status.Tools })
	if err := WriteSSHConfig(e.Cfg); err != nil {
		e.warn(name, "", "The SSH config was not written: %v", err)
	}
	res.View = e.buildView(name, m, f.acc, srv, status, nil)
	res.View.Services = e.servicesOf(name, m)
	res.Seconds = e.Now().Sub(f.start).Seconds()
	return res, nil
}

// makeMachine turns a server that started from the cloud's own Ubuntu into the
// machine: it brings the agent, and the agent does the rest.
//
// Everything goes over one connection, because each new one costs a second,
// and more on a network that loses packets. The server proves the host key of
// this connection first (see hostproof.go). From then on the connection is as
// good as one with a pinned key: the machine's own host key comes over it, and
// so may the token. ssh shares it with the next Box by the address.
func (e *Engine) makeMachine(ctx context.Context, f finish) error {
	first := firstContact(f.name)
	forgetHostKey(first)
	defer forgetHostKey(first)
	box := e.Dial(DialSpec{Kind: f.acc.Kind, Machine: first, Server: f.srv, Builder: true, Pin: true})
	// A look by another Salvo process can have left a shared connection to this
	// address, and ssh would take it without a word about its host key. At the
	// end there is no Close: the next Box goes on with this connection.
	box.Close()

	var bin []byte
	if e.AgentBinary != nil {
		var err error
		if bin, err = e.AgentBinary(f.srv.Arch); err != nil {
			return err
		}
	}
	if err := box.BringAgent(ctx, bin, bootTimeout); err != nil {
		return config.Errf("Try again: salvo up "+f.name, "The new server did not take Salvo's agent: %v", err)
	}
	// The number stays until the machine is made: a start that is cut off in
	// between must prove its new connection again.
	if err := e.proveHost(ctx, box, f.name, LoadState(f.name).HostProof, "salvo up "+f.name); err != nil {
		return err
	}
	key, err := box.Bootstrap(ctx)
	if err != nil {
		return config.Errf("Try again: salvo up "+f.name, "The new server did not get ready: %v", err)
	}
	if key != "" {
		if err := pinHostKey(f.name, key); err != nil {
			return err
		}
	}
	UpdateState(f.name, func(st *LocalState) { st.Bootstrap, st.HostProof = "", "" })
	return nil
}

// ready tells everybody that the machine can be used: the caller through an
// event, and other Salvo processes through the local state.
func (e *Engine) ready(f finish, status *agentapi.Status) {
	secs := e.Now().Sub(f.start).Seconds()
	f.res.ReadySeconds = secs
	UpdateState(f.name, func(st *LocalState) {
		// The command is over for everybody who looks from now on.
		if st.Op != nil && st.Op.PID == os.Getpid() {
			st.Op = nil
		}
		st.Server, st.Status, st.StatusAt, st.Silent = f.srv, status, e.Now(), time.Time{}
		if f.offer != nil {
			st.Offer = f.offer
		}
		if status.Network.TailscaleName != "" {
			st.TailscaleName = status.Network.TailscaleName
		}
		st.LastUpSeconds = secs
	})
	e.emit(Event{Machine: f.name, Kind: Ready, Title: f.name + " is ready", Detail: "salvo ssh " + f.name, Seconds: secs})
}

// secretsKey is a short hash of the self-destruct secrets, or "" for none.
func secretsKey(secrets map[string]string) string {
	if len(secrets) == 0 {
		return ""
	}
	data, _ := json.Marshal(secrets) // the keys of a map come out in order
	sum := sha256.Sum256(append([]byte("salvo-arm:"), data...))
	return hex.EncodeToString(sum[:8])
}

// checkTools asks the machine which tools are installed and logged in.
func (e *Engine) checkTools(ctx context.Context, box Box, m *config.Machine) []agentapi.Tool {
	return e.checkToolIDs(ctx, box, m, ToolIDs(m))
}

// checkToolIDs asks the machine about the given tools.
func (e *Engine) checkToolIDs(ctx context.Context, box Box, m *config.Machine, ids []string) []agentapi.Tool {
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	out, err := box.Output(cctx, Script{Body: tools.CheckScript(ids), User: m.User})
	if err != nil {
		return nil
	}
	return tools.ParseCheck(out)
}

func orDash(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// forgetHostKey removes the pinned host key of a machine.
func forgetHostKey(machine string) {
	_ = flock.With(config.KnownHostsPath(), func() error {
		dropHostKey(machine)
		return nil
	})
}

func dropHostKey(machine string) {
	if _, err := os.Stat(config.KnownHostsPath()); err != nil {
		return
	}
	_ = exec.Command("ssh-keygen", "-R", HostAlias(machine), "-f", config.KnownHostsPath()).Run()
	_ = os.Remove(config.KnownHostsPath() + ".old")
}

// localZone returns the IANA name of this computer's time zone, or "".
func localZone() string {
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		if _, err := time.LoadLocation(tz); err == nil && strings.Contains(tz, "/") {
			return tz
		}
	}
	// /etc/localtime is a link into the zone database on macOS and Linux.
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(link, "zoneinfo/"); ok {
			if _, err := time.LoadLocation(name); err == nil {
				return name
			}
		}
	}
	return ""
}
