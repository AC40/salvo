package hetzner

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
)

// imageSelector finds the snapshots that are Salvo images.
var imageSelector = managedSelector + "," + provider.LabelRole + "=" + provider.RoleImage

// toImage maps a snapshot. A snapshot has no name at Hetzner, so the
// description holds the Salvo name. A snapshot works in every location.
func toImage(i *hcloud.Image) *provider.Image {
	a := i.Labels[provider.LabelArch]
	if a == "" {
		a = arch(i.Architecture)
	}
	return &provider.Image{
		ID:      strconv.FormatInt(i.ID, 10),
		Name:    i.Description,
		Arch:    a,
		Recipe:  i.Labels[provider.LabelRecipe],
		Created: i.Created,
		SizeGB:  float64(i.ImageSize),
		DiskGB:  int(i.DiskSize),
		Labels:  i.Labels,
	}
}

// CapturePrep is empty: Hetzner needs no step on the server before a snapshot.
func (p *Provider) CapturePrep() string { return "" }

// LiveCapture is true: Hetzner makes a snapshot of a server that runs. The
// engine makes the disk read-only first, so the snapshot holds a clean disk.
func (p *Provider) LiveCapture() bool { return true }

// CaptureImage makes a snapshot of a stopped server, or of one whose disk is
// read-only (spec.Live), and waits until the snapshot can be used.
func (p *Provider) CaptureImage(ctx context.Context, serverName, _ string, spec provider.ImageSpec) (*provider.Image, error) {
	doing := "make the image " + spec.Name + " from the server " + serverName
	if err := checkName("image", spec.Name); err != nil {
		return nil, err
	}
	s, err := p.ownServer(ctx, serverName)
	if err != nil {
		return nil, err
	}
	if s.Status != hcloud.ServerStatusOff && !spec.Live {
		return nil, &apiError{msg: "The server " + strconv.Quote(serverName) + " is not off (it is " + string(s.Status) + "). Stop it first, so that the image holds a clean disk."}
	}
	a := spec.Arch
	if a == "" && s.ServerType != nil {
		a = arch(s.ServerType.Architecture)
	}

	var res hcloud.ServerCreateImageResult
	err = p.unlocked(ctx, func() error {
		var err error
		res, _, err = p.c.Server.CreateImage(ctx, s, &hcloud.ServerCreateImageOpts{
			Type:        hcloud.ImageTypeSnapshot,
			Description: hcloud.Ptr(spec.Name),
			Labels:      provider.Labels("", provider.RoleImage, provider.LabelArch, a, provider.LabelRecipe, spec.Recipe),
		})
		return err
	})
	if err != nil {
		return nil, explain(err, doing)
	}
	made := res.Image

	var ready *hcloud.Image
	err = p.wait(ctx, res.Action)
	if err == nil {
		err = p.poll(ctx, 30*time.Minute, func() (bool, error) {
			img, _, err := p.c.Image.GetByID(ctx, made.ID)
			if err != nil {
				return false, err
			}
			if img == nil {
				return false, errors.New("the snapshot is gone")
			}
			ready = img
			return img.Status == hcloud.ImageStatusAvailable, nil
		})
		if errors.Is(err, errTimeout) {
			err = errors.New("the snapshot is not ready after 30 minutes")
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			// A snapshot that failed must not stay behind and cost money.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			_ = p.DeleteImage(cctx, strconv.FormatInt(made.ID, 10))
		}
		return nil, explain(err, doing)
	}
	return toImage(ready), nil
}

// Images lists the Salvo images, the newest first. Snapshots work in every
// location, so the location does not matter.
func (p *Provider) Images(ctx context.Context, _ string) ([]provider.Image, error) {
	imgs, err := p.c.Image.AllWithOpts(ctx, hcloud.ImageListOpts{
		ListOpts: hcloud.ListOpts{LabelSelector: imageSelector},
		Type:     []hcloud.ImageType{hcloud.ImageTypeSnapshot},
		Status:   []hcloud.ImageStatus{hcloud.ImageStatusAvailable},
	})
	if err != nil {
		return nil, explain(err, "list the Salvo images")
	}
	out := make([]provider.Image, 0, len(imgs))
	for _, i := range imgs {
		if isOwnImage(i) {
			out = append(out, *toImage(i))
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Created.After(out[b].Created) })
	return out, nil
}

// isOwnImage reports whether Salvo may delete an image: it is a snapshot,
// its description is a Salvo name, and it carries the Salvo labels.
func isOwnImage(i *hcloud.Image) bool {
	return i.Type == hcloud.ImageTypeSnapshot &&
		strings.HasPrefix(i.Description, namePrefix) &&
		provider.IsManaged(i.Labels) &&
		i.Labels[provider.LabelRole] == provider.RoleImage
}

// DeleteImage deletes a Salvo image. An image that is missing is not an error.
func (p *Provider) DeleteImage(ctx context.Context, id string) error {
	doing := "delete the image " + id
	n, err := parseID("image", id)
	if err != nil {
		return err
	}
	img, _, err := p.c.Image.GetByID(ctx, n)
	if err != nil {
		return explain(err, "look for the image "+id)
	}
	if img == nil || img.IsDeleted() {
		return nil
	}
	if !isOwnImage(img) {
		return &apiError{msg: "The image " + id + " is in this Hetzner project, but Salvo did not make it: it is not a snapshot with the label " + managedSelector + " and a Salvo name. Salvo does not delete it."}
	}
	err = p.unlocked(ctx, func() error {
		_, err := p.c.Image.Delete(ctx, img)
		return err
	})
	if err != nil && !hcloud.IsError(err, hcloud.ErrorCodeNotFound) {
		return explain(err, doing)
	}
	return nil
}
