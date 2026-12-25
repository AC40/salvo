package gcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

// deviceHints are the paths of the volume on a server. The first one comes
// from the udev rules of the Google guest environment, which every Ubuntu
// image of Google has. The second one is what udev makes by itself for a
// SCSI disk.
func deviceHints() []string {
	return []string{
		"/dev/disk/by-id/google-" + homeDevice,
		"/dev/disk/by-id/scsi-0Google_PersistentDisk_" + homeDevice,
	}
}

func (p *Provider) toVolume(d *compute.Disk) *provider.Volume {
	zone := last(d.Zone)
	v := &provider.Volume{
		ID:          d.Name,
		Name:        d.Name,
		Location:    zone,
		SizeGB:      int(d.SizeGb),
		Machine:     d.Labels[provider.LabelMachine],
		Created:     parseTime(d.CreationTimestamp),
		Labels:      d.Labels,
		DeviceHints: deviceHints(),
	}
	if len(d.Users) > 0 {
		v.Attached = last(d.Users[0])
	}
	// No call to the price list here: the price that is already in memory,
	// or else the price of the table.
	price, _ := p.knownDiskPrice(regionOf(zone))
	v.Monthly = round(price*float64(v.SizeGB), 4)
	return v
}

func (p *Provider) GetVolume(ctx context.Context, name, location string) (*provider.Volume, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return nil, err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	d, err := p.getDisk(ctx, svc, zone, name)
	if err != nil {
		return nil, err
	}
	if !provider.IsManaged(d.Labels) {
		// Not ErrNotFound: the name is taken, and a create would fail.
		return nil, notOurs("disk", name)
	}
	return p.toVolume(d), nil
}

// getDisk reads a disk. A missing disk gives provider.ErrNotFound.
func (p *Provider) getDisk(ctx context.Context, svc *compute.Service, zone, name string) (*compute.Disk, error) {
	d, err := svc.Disks.Get(p.project, zone, name).Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil, &userError{msg: fmt.Sprintf("The volume %s does not exist in %s.", name, zone), kind: provider.ErrNotFound}
		}
		return nil, p.fail(err, "read the volume "+name)
	}
	return d, nil
}

// EnsureVolume returns the disk with that name and makes it when it is
// missing: an empty Balanced Persistent Disk in the zone.
func (p *Provider) EnsureVolume(ctx context.Context, spec provider.VolumeSpec) (*provider.Volume, bool, error) {
	zone, err := zoneOf(spec.Location)
	if err != nil {
		return nil, false, err
	}
	if spec.Name == "" {
		return nil, false, errors.New("A volume needs a name.")
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, false, err
	}
	d, err := p.getDisk(ctx, svc, zone, spec.Name)
	if err == nil {
		if !provider.IsManaged(d.Labels) {
			// Never hand a disk of the user to the agent: it would mount
			// it as /home, or format it when it is empty.
			return nil, false, notOurs("disk", spec.Name)
		}
		return p.toVolume(d), false, nil
	}
	if !errors.Is(err, provider.ErrNotFound) {
		return nil, false, err
	}
	if spec.SizeGB <= 0 {
		return nil, false, errors.New("A volume needs a size of 1 GB or more.")
	}
	what := "create the volume " + spec.Name
	made := true
	op, err := svc.Disks.Insert(p.project, zone, &compute.Disk{
		Name:        spec.Name,
		Description: "Salvo home volume",
		SizeGb:      int64(spec.SizeGB),
		Type:        p.zonal(zone, "diskTypes", diskType),
		Labels:      provider.Labels(spec.Machine, provider.RoleVolume),
	}).Context(ctx).Do()
	switch {
	case isConflict(err):
		// Another run made it at the same moment.
		made = false
	case err != nil:
		return nil, false, p.fail(err, what)
	default:
		if err := p.waitZone(ctx, svc, zone, op, what); err != nil {
			return nil, false, err
		}
	}
	d, err = p.getDisk(ctx, svc, zone, spec.Name)
	if err != nil {
		return nil, false, err
	}
	return p.toVolume(d), made, nil
}

// ResizeVolume grows a disk. The file system on it is not touched: the agent
// grows it at the next boot.
func (p *Provider) ResizeVolume(ctx context.Context, name, location string, sizeGB int) error {
	zone, err := zoneOf(location)
	if err != nil {
		return err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	d, err := p.getDisk(ctx, svc, zone, name)
	if err != nil {
		return err
	}
	if !provider.IsManaged(d.Labels) {
		return notOurs("disk", name)
	}
	switch {
	case int64(sizeGB) == d.SizeGb:
		return nil
	case int64(sizeGB) < d.SizeGb:
		return &userError{msg: fmt.Sprintf("The volume %s has %d GB. Google Cloud cannot make a disk smaller, so it cannot go to %d GB.", name, d.SizeGb, sizeGB)}
	}
	what := fmt.Sprintf("grow the volume %s to %d GB", name, sizeGB)
	op, err := svc.Disks.Resize(p.project, zone, name, &compute.DisksResizeRequest{SizeGb: int64(sizeGB)}).Context(ctx).Do()
	if err != nil {
		return p.fail(err, what)
	}
	return p.waitZone(ctx, svc, zone, op, what)
}

// DeleteVolume deletes the disk and all data on it.
func (p *Provider) DeleteVolume(ctx context.Context, name, location string) error {
	zone, err := zoneOf(location)
	if err != nil {
		return err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	d, err := p.getDisk(ctx, svc, zone, name)
	if err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil
		}
		return err
	}
	if !provider.IsManaged(d.Labels) {
		return notOurs("disk", name)
	}
	if len(d.Users) > 0 {
		return &userError{msg: fmt.Sprintf("The volume %s is attached to the server %s. Delete that server first.", name, last(d.Users[0]))}
	}
	what := "delete the volume " + name
	op, err := svc.Disks.Delete(p.project, zone, name).Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return p.fail(err, what)
	}
	if err := p.waitZone(ctx, svc, zone, op, what); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil
		}
		return err
	}
	return nil
}
