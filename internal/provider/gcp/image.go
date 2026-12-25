package gcp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

func (p *Provider) toImage(im *compute.Image) provider.Image {
	out := provider.Image{
		ID:      im.Name,
		Name:    im.Name,
		Arch:    im.Labels[provider.LabelArch],
		Recipe:  im.Labels[provider.LabelRecipe],
		Created: parseTime(im.CreationTimestamp),
		Labels:  im.Labels,
		// A custom image is global: every zone can start servers from it.
		Location: "",
	}
	if out.Arch == "" {
		switch im.Architecture {
		case "ARM64":
			out.Arch = provider.ArchARM64
		case "X86_64":
			out.Arch = provider.ArchAMD64
		}
	}
	// What Google charges for is the size of the stored archive. Before it
	// is known, the size of the disk is the upper limit.
	if im.ArchiveSizeBytes > 0 {
		out.SizeGB = round(float64(im.ArchiveSizeBytes)/(1<<30), 2)
	} else {
		out.SizeGB = float64(im.DiskSizeGb)
	}
	return out
}

// CaptureImage saves the boot disk of a stopped instance as a custom image.
// The image data is stored in the region of the zone. The image itself is
// global.
func (p *Provider) CaptureImage(ctx context.Context, serverName, location string, spec provider.ImageSpec) (*provider.Image, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return nil, err
	}
	if spec.Name == "" {
		return nil, errors.New("An image needs a name.")
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	what := "make the image " + spec.Name
	inst, err := svc.Instances.Get(p.project, zone, serverName).Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil, &userError{msg: fmt.Sprintf("The server %s does not exist in %s.", serverName, zone), kind: provider.ErrNotFound}
		}
		return nil, p.fail(err, "read the server "+serverName)
	}
	if inst.Status != "TERMINATED" {
		return nil, &userError{msg: fmt.Sprintf("The server %s must be off before an image is made from it. Its status is %s.", serverName, inst.Status)}
	}
	var boot string
	for _, d := range inst.Disks {
		if d.Boot {
			boot = d.Source
		}
	}
	if boot == "" {
		return nil, &userError{msg: fmt.Sprintf("The server %s has no boot disk.", serverName)}
	}
	arch := spec.Arch
	if arch == "" {
		arch = p.toServer(inst).Arch
	}
	op, err := svc.Images.Insert(p.project, &compute.Image{
		Name:        spec.Name,
		Description: "Salvo image, recipe " + spec.Recipe,
		// The image takes its architecture, its licenses and its guest OS
		// features from the disk.
		SourceDisk: boot,
		Labels: provider.Labels("", provider.RoleImage,
			provider.LabelArch, arch,
			provider.LabelRecipe, spec.Recipe),
		StorageLocations: []string{regionOf(zone)},
	}).Context(ctx).Do()
	if err != nil {
		if isConflict(err) {
			return nil, &userError{msg: fmt.Sprintf("An image with the name %s exists already.", spec.Name)}
		}
		return nil, p.fail(err, what)
	}
	if err := p.waitGlobal(ctx, svc, op, what); err != nil {
		return nil, err
	}
	im, err := svc.Images.Get(p.project, spec.Name).Context(ctx).Do()
	if err != nil {
		return nil, p.fail(err, "read the new image "+spec.Name)
	}
	if im.Status == "FAILED" {
		return nil, &userError{msg: fmt.Sprintf("Google Cloud could not make the image %s. Its status is FAILED.", spec.Name)}
	}
	out := p.toImage(im)
	return &out, nil
}

// Images lists the Salvo images of the project. Custom images are global,
// so the list is the same for every location.
func (p *Provider) Images(ctx context.Context, location string) ([]provider.Image, error) {
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	return p.listImages(ctx, svc, true)
}

// listImages lists the Salvo images, newest first. With readyOnly it leaves
// out the images that cannot start a server yet.
func (p *Provider) listImages(ctx context.Context, svc *compute.Service, readyOnly bool) ([]provider.Image, error) {
	var out []provider.Image
	err := svc.Images.List(p.project).Pages(ctx, func(l *compute.ImageList) error {
		for _, im := range l.Items {
			if !provider.IsManaged(im.Labels) {
				continue
			}
			if readyOnly && im.Status != "READY" && im.Status != "" {
				continue
			}
			out = append(out, p.toImage(im))
		}
		return nil
	})
	if err != nil {
		return nil, p.fail(err, "list the images")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// DeleteImage deletes a Salvo image. The ID of an image is its name.
func (p *Provider) DeleteImage(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("The image ID is missing.")
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	what := "delete the image " + id
	im, err := svc.Images.Get(p.project, id).Fields("name", "labels").Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return p.fail(err, what)
	}
	if !provider.IsManaged(im.Labels) {
		return notOurs("image", id)
	}
	op, err := svc.Images.Delete(p.project, id).Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return p.fail(err, what)
	}
	if err := p.waitGlobal(ctx, svc, op, what); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return nil
		}
		return err
	}
	return nil
}

// Inventory lists every Salvo server, volume and image of the project, in
// all zones.
func (p *Provider) Inventory(ctx context.Context) (*provider.Inventory, error) {
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	inv := &provider.Inventory{Servers: []provider.Server{}, Volumes: []provider.Volume{}, Images: []provider.Image{}}

	// The lists ask for everything and keep what carries the label. They
	// send no label filter, see docs/notes/gcp.md.
	// The three lists are independent, so they run at the same time.
	var wg sync.WaitGroup
	var errs [3]error
	wg.Go(func() {
		err := svc.Instances.AggregatedList(p.project).Pages(ctx, func(l *compute.InstanceAggregatedList) error {
			for _, scope := range l.Items {
				for _, inst := range scope.Instances {
					if provider.IsManaged(inst.Labels) {
						inv.Servers = append(inv.Servers, *p.toServer(inst))
					}
				}
			}
			return nil
		})
		if err != nil {
			errs[0] = p.fail(err, "list the servers")
		}
	})
	wg.Go(func() {
		err := svc.Disks.AggregatedList(p.project).Pages(ctx, func(l *compute.DiskAggregatedList) error {
			for _, scope := range l.Items {
				for _, d := range scope.Disks {
					// Boot disks carry the labels too. Only the home disks
					// are volumes.
					if provider.IsManaged(d.Labels) && d.Labels[provider.LabelRole] == provider.RoleVolume {
						inv.Volumes = append(inv.Volumes, *p.toVolume(d))
					}
				}
			}
			return nil
		})
		if err != nil {
			errs[1] = p.fail(err, "list the volumes")
		}
	})
	wg.Go(func() {
		images, err := p.listImages(ctx, svc, false)
		inv.Images, errs[2] = append(inv.Images, images...), err
	})
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	sort.Slice(inv.Servers, func(i, j int) bool { return inv.Servers[i].Name < inv.Servers[j].Name })
	sort.Slice(inv.Volumes, func(i, j int) bool { return inv.Volumes[i].Name < inv.Volumes[j].Name })
	return inv, nil
}
