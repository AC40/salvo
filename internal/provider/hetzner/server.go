package hetzner

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
)

// sshUser is the account that the keys open on a Hetzner image.
const sshUser = "root"

func toServer(s *hcloud.Server) *provider.Server {
	out := &provider.Server{
		ID:      strconv.FormatInt(s.ID, 10),
		Name:    s.Name,
		Machine: s.Labels[provider.LabelMachine],
		Role:    s.Labels[provider.LabelRole],
		Status:  serverStatus(s.Status),
		Created: s.Created,
		Labels:  s.Labels,
		SSHUser: sshUser,
	}
	if s.Location != nil {
		out.Location = s.Location.Name
	}
	if s.ServerType != nil {
		out.Type = s.ServerType.Name
		out.Arch = arch(s.ServerType.Architecture)
	}
	if !s.PublicNet.IPv4.IsUnspecified() {
		out.PublicIP = s.PublicNet.IPv4.IP.String()
	}
	return out
}

func serverStatus(s hcloud.ServerStatus) provider.ServerStatus {
	switch s {
	case hcloud.ServerStatusInitializing, hcloud.ServerStatusStarting:
		return provider.ServerStarting
	case hcloud.ServerStatusRunning:
		return provider.ServerRunning
	case hcloud.ServerStatusStopping, hcloud.ServerStatusDeleting:
		return provider.ServerStopping
	case hcloud.ServerStatusOff:
		return provider.ServerStopped
	}
	return provider.ServerUnknown
}

func arch(a hcloud.Architecture) string {
	switch a {
	case hcloud.ArchitectureX86:
		return provider.ArchAMD64
	case hcloud.ArchitectureARM:
		return provider.ArchARM64
	}
	return ""
}

func hcloudArch(a string) (hcloud.Architecture, bool) {
	switch a {
	case provider.ArchAMD64:
		return hcloud.ArchitectureX86, true
	case provider.ArchARM64:
		return hcloud.ArchitectureARM, true
	}
	return "", false
}

// findServer returns the server with that name, or nil when there is none.
// Server names are unique in a Hetzner project, in all locations together.
func (p *Provider) findServer(ctx context.Context, name string) (*hcloud.Server, error) {
	s, _, err := p.c.Server.GetByName(ctx, name)
	if err != nil {
		return nil, explain(err, "look for the server "+name)
	}
	if s == nil || s.Name != name {
		return nil, nil
	}
	return s, nil
}

// ownServer returns the server with that name when Salvo may change it. It
// returns provider.ErrNotFound when there is no such server, and another
// error when the server is not Salvo's.
func (p *Provider) ownServer(ctx context.Context, name string) (*hcloud.Server, error) {
	s, err := p.findServer(ctx, name)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, &apiError{msg: "There is no server with the name " + strconv.Quote(name) + " in this Hetzner project.", kind: provider.ErrNotFound}
	}
	if !owned(s.Name, s.Labels) {
		return nil, notOurs("server", name)
	}
	return s, nil
}

// GetServer returns the server with that name. The location is not needed:
// a name exists only once in a Hetzner project.
func (p *Provider) GetServer(ctx context.Context, name, _ string) (*provider.Server, error) {
	s, err := p.ownServer(ctx, name)
	if err != nil {
		return nil, err
	}
	return toServer(s), nil
}

// CreateServer makes a server and returns when it runs and has a public
// IPv4 address.
func (p *Provider) CreateServer(ctx context.Context, spec provider.ServerSpec) (*provider.Server, error) {
	doing := "create the server " + spec.Name
	if err := checkName("server", spec.Name); err != nil {
		return nil, err
	}
	if spec.Type == "" || spec.Location == "" {
		return nil, &apiError{msg: "Salvo could not " + doing + ": the server type or the location is missing."}
	}
	if spec.Spot {
		return nil, &apiError{msg: "Hetzner has no spot servers. Turn spot off for this machine, or use another provider."}
	}

	opts := hcloud.ServerCreateOpts{
		Name:       spec.Name,
		ServerType: &hcloud.ServerType{Name: spec.Type},
		Location:   &hcloud.Location{Name: spec.Location},
		UserData:   string(spec.UserData),
		Labels:     provider.Labels(spec.Machine, spec.Role),
		// The agent mounts the volume. Hetzner must not format or mount it.
		Automount: hcloud.Ptr(false),
	}

	// Each call to the API takes about 0.1 seconds and the user waits, so the
	// lookups run side by side. Nothing is written before all of them agree.
	if err := together(
		func() error {
			existing, err := p.findServer(ctx, spec.Name)
			if err != nil || existing == nil {
				return err
			}
			if !owned(existing.Name, existing.Labels) {
				return notOurs("server", spec.Name)
			}
			return &apiError{msg: "A server with the name " + strconv.Quote(spec.Name) + " exists already (ID " + strconv.FormatInt(existing.ID, 10) + "). Delete it first, or use it."}
		},
		func() (err error) {
			if spec.Image == nil {
				opts.Image, err = p.stockImage(ctx, spec)
				return err
			}
			id, err := parseID("image", spec.Image.ID)
			opts.Image = &hcloud.Image{ID: id}
			return err
		},
		func() error {
			if spec.VolumeID == "" {
				return nil
			}
			vol, err := p.volumeForServer(ctx, spec)
			opts.Volumes = []*hcloud.Volume{vol}
			return err
		},
	); err != nil {
		return nil, err
	}
	var fw *hcloud.Firewall
	if err := together(
		func() (err error) {
			opts.SSHKeys, err = p.ensureKeys(ctx, spec.AuthorizedKeys)
			if err == nil && len(opts.SSHKeys) == 0 {
				// Without a key Hetzner makes a root password and sends it by mail.
				err = &apiError{msg: "Salvo could not " + doing + ": it has no SSH public key to put on the server."}
			}
			return err
		},
		func() (err error) {
			fw, err = p.ensureFirewall(ctx)
			return err
		},
	); err != nil {
		return nil, err
	}
	opts.Firewalls = []*hcloud.ServerCreateFirewall{{Firewall: *fw}}

	// The request goes on when the user presses Ctrl-C now: a server whose
	// ID nobody read would run and cost money, and nobody would know it.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	res, _, err := p.c.Server.Create(cctx, opts)
	cancel()
	if err != nil {
		switch {
		case isNoCapacity(err):
			return nil, noCapacity(err, spec.Type, spec.Location)
		case hcloud.IsError(err, hcloud.ErrorCodeUniquenessError):
			return nil, &apiError{msg: "A server with the name " + strconv.Quote(spec.Name) + " exists already. Delete it first, or use it.", cause: err}
		}
		return nil, explain(err, doing)
	}
	made := res.Server

	// The server exists from here on. When a later step fails, it must not
	// stay behind: the engine tries the next server type with the same name.
	fail := func(err error) (*provider.Server, error) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		if derr := p.removeServer(cctx, made); derr != nil {
			return nil, &apiError{msg: explain(err, doing).Error() + " The server that failed is still there: " + derr.Error() + " Delete it in the Hetzner console.", cause: err}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if isNoCapacity(err) {
			return nil, noCapacity(err, spec.Type, spec.Location)
		}
		return nil, explain(err, doing)
	}

	if err := p.wait(ctx, append([]*hcloud.Action{res.Action}, res.NextActions...)...); err != nil {
		return fail(err)
	}

	var ready *hcloud.Server
	err = p.poll(ctx, 5*time.Minute, func() (bool, error) {
		s, _, err := p.c.Server.GetByID(ctx, made.ID)
		if err != nil {
			return false, err
		}
		if s == nil {
			return false, errors.New("the server is gone")
		}
		ready = s
		return !s.PublicNet.IPv4.IsUnspecified() && s.Status == hcloud.ServerStatusRunning, nil
	})
	if errors.Is(err, errTimeout) {
		err = errors.New("the server did not start and get a public IPv4 address in 5 minutes")
	}
	if err != nil {
		return fail(err)
	}
	return toServer(ready), nil
}

// together runs the functions at the same time, waits for all of them and
// returns the first error in the order of the list.
func together(work ...func() error) error {
	errs := make([]error, len(work))
	var wg sync.WaitGroup
	for i, fn := range work {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// stockImage finds Ubuntu 24.04 for the architecture of the spec. When the
// spec names no architecture, the server type decides.
func (p *Provider) stockImage(ctx context.Context, spec provider.ServerSpec) (*hcloud.Image, error) {
	doing := "find the image " + stockImage
	a, ok := hcloudArch(spec.Arch)
	if !ok {
		if spec.Arch != "" {
			return nil, &apiError{msg: "Hetzner has no servers with the architecture " + strconv.Quote(spec.Arch) + ". Use amd64 or arm64."}
		}
		st, _, err := p.c.ServerType.GetByName(ctx, spec.Type)
		if err != nil {
			return nil, explain(err, "look for the server type "+spec.Type)
		}
		if st == nil {
			return nil, &apiError{msg: "Hetzner has no server type with the name " + strconv.Quote(spec.Type) + "."}
		}
		a = st.Architecture
	}
	img, _, err := p.c.Image.GetByNameAndArchitecture(ctx, stockImage, a)
	if err != nil {
		return nil, explain(err, doing)
	}
	if img == nil {
		return nil, &apiError{msg: "Hetzner has no image " + stockImage + " for " + string(a) + " servers."}
	}
	return img, nil
}

// volumeForServer checks that the volume of the spec is Salvo's, is free and
// is in the same location as the new server.
func (p *Provider) volumeForServer(ctx context.Context, spec provider.ServerSpec) (*hcloud.Volume, error) {
	id, err := parseID("volume", spec.VolumeID)
	if err != nil {
		return nil, err
	}
	vol, _, err := p.c.Volume.GetByID(ctx, id)
	if err != nil {
		return nil, explain(err, "look for the volume "+spec.VolumeID)
	}
	if vol == nil {
		return nil, &apiError{msg: "The volume with the ID " + spec.VolumeID + " is not in this Hetzner project.", kind: provider.ErrNotFound}
	}
	if !owned(vol.Name, vol.Labels) {
		return nil, notOurs("volume", vol.Name)
	}
	if vol.Server != nil {
		return nil, &apiError{msg: "The volume " + strconv.Quote(vol.Name) + " is attached to another server (ID " + strconv.FormatInt(vol.Server.ID, 10) + "). Delete that server first."}
	}
	if vol.Location != nil && vol.Location.Name != spec.Location {
		return nil, &apiError{msg: "The volume " + strconv.Quote(vol.Name) + " is in " + vol.Location.Name + ", and the server is asked for in " + spec.Location + ". A server and its volume must be in the same location."}
	}
	return vol, nil
}

// StopServer asks the system to shut down. When the server is not off after
// the grace time, it cuts the power.
func (p *Provider) StopServer(ctx context.Context, name, _ string) error {
	doing := "stop the server " + name
	s, err := p.ownServer(ctx, name)
	if err != nil {
		return err
	}
	if s.Status == hcloud.ServerStatusOff {
		return nil
	}

	isOff := func() (bool, error) {
		cur, _, err := p.c.Server.GetByID(ctx, s.ID)
		if err != nil {
			return false, err
		}
		if cur == nil {
			return false, errors.New("the server is gone")
		}
		return cur.Status == hcloud.ServerStatusOff, nil
	}

	var action *hcloud.Action
	err = p.unlocked(ctx, func() error {
		var err error
		action, _, err = p.c.Server.Shutdown(ctx, s)
		return err
	})
	if err == nil {
		// The action ends when the signal is sent, not when the server is off.
		err = p.wait(ctx, action)
	}
	if err == nil {
		err = p.poll(ctx, p.shutdownGrace, isOff)
		if err == nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return explain(ctx.Err(), doing)
	}

	// The clean way did not work or took too long.
	err = p.unlocked(ctx, func() error {
		var err error
		action, _, err = p.c.Server.Poweroff(ctx, s)
		return err
	})
	if err != nil {
		return explain(err, doing)
	}
	if err := p.wait(ctx, action); err != nil {
		return explain(err, doing)
	}
	if err := p.poll(ctx, 2*time.Minute, isOff); err != nil {
		if errors.Is(err, errTimeout) {
			return &apiError{msg: "Salvo could not " + doing + ": the server is not off 2 minutes after the power was cut. Look at it in the Hetzner console."}
		}
		return explain(err, doing)
	}
	return nil
}

// DeleteServer detaches the volume, deletes the server and returns when both
// are done. A server that is missing is not an error.
func (p *Provider) DeleteServer(ctx context.Context, name, _ string) error {
	s, err := p.findServer(ctx, name)
	if err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	return p.removeServer(ctx, s)
}

// removeServer is the only place that deletes a server.
func (p *Provider) removeServer(ctx context.Context, s *hcloud.Server) error {
	doing := "delete the server " + s.Name
	if !owned(s.Name, s.Labels) {
		return notOurs("server", s.Name)
	}

	// Look at every attached volume before anything changes. A volume that
	// is not Salvo's stops the delete, because the delete would detach it.
	var attached []*hcloud.Volume
	for _, ref := range s.Volumes {
		vol, _, err := p.c.Volume.GetByID(ctx, ref.ID)
		if err != nil {
			return explain(err, doing)
		}
		if vol == nil || vol.Server == nil || vol.Server.ID != s.ID {
			continue
		}
		if !owned(vol.Name, vol.Labels) {
			return &apiError{msg: "Salvo did not delete the server " + strconv.Quote(s.Name) + ": the volume " + strconv.Quote(vol.Name) +
				" is attached to it, and Salvo did not make that volume. Detach the volume in the Hetzner console and try again."}
		}
		attached = append(attached, vol)
	}

	for _, vol := range attached {
		var action *hcloud.Action
		err := p.unlocked(ctx, func() error {
			var err error
			action, _, err = p.c.Volume.Detach(ctx, vol)
			return err
		})
		if err != nil {
			// Somebody else detached it in the meantime: that is the goal.
			if cur, _, gerr := p.c.Volume.GetByID(ctx, vol.ID); gerr == nil && (cur == nil || cur.Server == nil) {
				continue
			}
			return explain(err, "detach the volume "+vol.Name+" from the server "+s.Name)
		}
		if err := p.wait(ctx, action); err != nil {
			return explain(err, "detach the volume "+vol.Name+" from the server "+s.Name)
		}
	}

	var res *hcloud.ServerDeleteResult
	err := p.unlocked(ctx, func() error {
		var err error
		res, _, err = p.c.Server.DeleteWithResult(ctx, s)
		return err
	})
	if hcloud.IsError(err, hcloud.ErrorCodeNotFound) {
		return nil
	}
	if err != nil {
		return explain(err, doing)
	}
	if err := p.wait(ctx, res.Action); err != nil {
		return explain(err, doing)
	}
	// The name is free again when the server is gone from the list.
	err = p.poll(ctx, 2*time.Minute, func() (bool, error) {
		cur, _, err := p.c.Server.GetByID(ctx, s.ID)
		return cur == nil, err
	})
	if err != nil && !errors.Is(err, errTimeout) {
		return explain(err, doing)
	}
	return nil
}
