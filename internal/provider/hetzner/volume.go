package hetzner

import (
	"context"
	"strconv"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
)

// toVolume fills in the price when the price list can be read. A price list
// that cannot be read is not a reason to fail: Monthly is then 0.
func (p *Provider) toVolume(ctx context.Context, v *hcloud.Volume) *provider.Volume {
	id := strconv.FormatInt(v.ID, 10)
	out := &provider.Volume{
		ID:      id,
		Name:    v.Name,
		SizeGB:  v.Size,
		Machine: v.Labels[provider.LabelMachine],
		Created: v.Created,
		Labels:  v.Labels,
		// Hetzner shows a volume under this path on every server.
		DeviceHints: []string{"/dev/disk/by-id/scsi-0HC_Volume_" + id},
	}
	if v.LinuxDevice != "" && v.LinuxDevice != out.DeviceHints[0] {
		out.DeviceHints = append(out.DeviceHints, v.LinuxDevice)
	}
	if v.Location != nil {
		out.Location = v.Location.Name
	}
	if v.Server != nil {
		out.Attached = strconv.FormatInt(v.Server.ID, 10)
	}
	if pl, err := p.priceList(ctx); err == nil {
		out.Monthly = pl.volumeGBMon * float64(v.Size)
	}
	return out
}

// findVolume returns the volume with that name, or nil when there is none.
// Volume names are unique in a Hetzner project, in all locations together.
func (p *Provider) findVolume(ctx context.Context, name string) (*hcloud.Volume, error) {
	v, _, err := p.c.Volume.GetByName(ctx, name)
	if err != nil {
		return nil, explain(err, "look for the volume "+name)
	}
	if v == nil || v.Name != name {
		return nil, nil
	}
	return v, nil
}

// ownVolume returns the volume with that name when Salvo may change it. It
// returns provider.ErrNotFound when there is no such volume, and another
// error when the volume is not Salvo's.
func (p *Provider) ownVolume(ctx context.Context, name string) (*hcloud.Volume, error) {
	v, err := p.findVolume(ctx, name)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, &apiError{msg: "There is no volume with the name " + strconv.Quote(name) + " in this Hetzner project.", kind: provider.ErrNotFound}
	}
	if !owned(v.Name, v.Labels) {
		return nil, notOurs("volume", name)
	}
	return v, nil
}

func (p *Provider) GetVolume(ctx context.Context, name, _ string) (*provider.Volume, error) {
	v, err := p.ownVolume(ctx, name)
	if err != nil {
		return nil, err
	}
	return p.toVolume(ctx, v), nil
}

// EnsureVolume returns the volume with that name and makes it when it is
// missing. A new volume has no file system, and it is protected against a
// delete, so that a wrong click in the Hetzner console cannot destroy a home
// folder. DeleteVolume takes the protection off again.
func (p *Provider) EnsureVolume(ctx context.Context, spec provider.VolumeSpec) (*provider.Volume, bool, error) {
	doing := "create the volume " + spec.Name
	if err := checkName("volume", spec.Name); err != nil {
		return nil, false, err
	}
	for attempt := 0; ; attempt++ {
		v, err := p.findVolume(ctx, spec.Name)
		if err != nil {
			return nil, false, err
		}
		if v != nil {
			if !owned(v.Name, v.Labels) {
				return nil, false, notOurs("volume", spec.Name)
			}
			if v.Location != nil && spec.Location != "" && v.Location.Name != spec.Location {
				return nil, false, &apiError{msg: "The volume " + strconv.Quote(spec.Name) + " exists in " + v.Location.Name + ", not in " + spec.Location +
					". A volume cannot move. Use the location " + v.Location.Name + " for this machine."}
			}
			if spec.Async && !v.Protection.Delete {
				// The start that made it was cut off before Settle.
				p.mu.Lock()
				p.open = append(p.open, openVolume{volume: v})
				p.mu.Unlock()
			}
			return p.toVolume(ctx, v), false, nil
		}
		if spec.SizeGB < 10 {
			return nil, false, &apiError{msg: "Salvo could not " + doing + ": a Hetzner volume has 10 GB or more, and " + strconv.Itoa(spec.SizeGB) + " GB were asked."}
		}
		if spec.Location == "" {
			return nil, false, &apiError{msg: "Salvo could not " + doing + ": the location is missing."}
		}

		res, _, err := p.c.Volume.Create(ctx, hcloud.VolumeCreateOpts{
			Name:     spec.Name,
			Size:     spec.SizeGB,
			Location: &hcloud.Location{Name: spec.Location},
			Labels:   provider.Labels(spec.Machine, provider.RoleVolume),
			// No Format: the agent formats an empty volume at the first boot.
		})
		if hcloud.IsError(err, hcloud.ErrorCodeUniquenessError) && attempt == 0 {
			// Another Salvo made it between the two calls.
			continue
		}
		if err != nil {
			return nil, false, explain(err, doing)
		}
		made := res.Volume
		actions := append([]*hcloud.Action{res.Action}, res.NextActions...)
		if spec.Async {
			// Hetzner lets a server name a volume that it still makes, so
			// the caller does not have to wait. Settle does the rest.
			p.mu.Lock()
			p.open = append(p.open, openVolume{volume: made, actions: actions})
			p.mu.Unlock()
			return p.toVolume(ctx, made), true, nil
		}

		err = p.wait(ctx, actions...)
		if err == nil {
			err = p.protect(ctx, made, true)
		}
		if err != nil {
			// Take the new, empty volume away again, so that the next call
			// starts clean. This is the volume that this call made.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			_ = p.protect(cctx, made, false)
			_ = p.unlocked(cctx, func() error {
				_, err := p.c.Volume.Delete(cctx, made)
				return err
			})
			return nil, false, explain(err, doing)
		}

		cur, _, err := p.c.Volume.GetByID(ctx, made.ID)
		if err != nil {
			return nil, false, explain(err, doing)
		}
		if cur == nil {
			cur = made
		}
		return p.toVolume(ctx, cur), true, nil
	}
}

// openVolume is a new volume that nobody waited for yet.
type openVolume struct {
	volume  *hcloud.Volume
	actions []*hcloud.Action
}

// Settle waits for the volumes that EnsureVolume made with Async, and turns
// their delete protection on.
func (p *Provider) Settle(ctx context.Context) error {
	p.mu.Lock()
	open := p.open
	p.open = nil
	p.mu.Unlock()
	var first error
	for _, o := range open {
		err := p.wait(ctx, o.actions...)
		if err == nil {
			err = p.protect(ctx, o.volume, true)
		}
		if err != nil && first == nil {
			first = explain(err, "protect the volume "+o.volume.Name+" against a delete")
		}
	}
	return first
}

// protect turns the delete protection of a volume on or off.
func (p *Provider) protect(ctx context.Context, v *hcloud.Volume, on bool) error {
	var action *hcloud.Action
	err := p.unlocked(ctx, func() error {
		var err error
		action, _, err = p.c.Volume.ChangeProtection(ctx, v, hcloud.VolumeChangeProtectionOpts{Delete: hcloud.Ptr(on)})
		return err
	})
	if err != nil {
		return err
	}
	return p.wait(ctx, action)
}

// ResizeVolume grows a volume. The file system on it stays as it is: the
// agent grows it at the next boot.
func (p *Provider) ResizeVolume(ctx context.Context, name, _ string, sizeGB int) error {
	doing := "grow the volume " + name
	v, err := p.ownVolume(ctx, name)
	if err != nil {
		return err
	}
	switch {
	case sizeGB == v.Size:
		return nil
	case sizeGB < v.Size:
		return &apiError{msg: "The volume " + strconv.Quote(name) + " has " + strconv.Itoa(v.Size) + " GB. Hetzner cannot make a volume smaller, so " + strconv.Itoa(sizeGB) + " GB is not possible."}
	}
	var action *hcloud.Action
	err = p.unlocked(ctx, func() error {
		var err error
		action, _, err = p.c.Volume.Resize(ctx, v, sizeGB)
		return err
	})
	if err != nil {
		return explain(err, doing)
	}
	return explain(p.wait(ctx, action), doing)
}

// DeleteVolume deletes the volume and all data on it. A volume that is
// missing is not an error. A volume that is attached to a server is not
// deleted: the server goes first.
func (p *Provider) DeleteVolume(ctx context.Context, name, _ string) error {
	doing := "delete the volume " + name
	v, err := p.findVolume(ctx, name)
	if err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	if !owned(v.Name, v.Labels) {
		return notOurs("volume", name)
	}
	if v.Server != nil {
		return &apiError{msg: "The volume " + strconv.Quote(name) + " is attached to a server (ID " + strconv.FormatInt(v.Server.ID, 10) + "). Delete the server first, then delete the volume."}
	}
	if v.Protection.Delete {
		if err := p.protect(ctx, v, false); err != nil {
			return explain(err, "take the delete protection off the volume "+name)
		}
	}
	err = p.unlocked(ctx, func() error {
		_, err := p.c.Volume.Delete(ctx, v)
		return err
	})
	if err != nil && !hcloud.IsError(err, hcloud.ErrorCodeNotFound) {
		return explain(err, doing)
	}
	return nil
}
