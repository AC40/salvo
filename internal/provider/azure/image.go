package azure

import (
	"context"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources"

	"github.com/AC40/salvo/internal/provider"
)

// capturePrep makes a machine ready to become an image: the Azure Linux
// agent removes the SSH host keys, the admin user with its home folder, the
// root password and the DHCP leases. cloud-init forgets that it ran, so the
// next machine from the image sets itself up again (new host keys, the admin
// user, the authorized keys). Verified on Ubuntu 24.04, see
// docs/notes/azure.md.
const capturePrep = "cloud-init clean --logs; waagent -deprovision+user -force; sync"

// CapturePrep is the command that the engine runs as root on a builder
// before StopServer and CaptureImage.
func (p *Provider) CapturePrep() string { return capturePrep }

func (p *Provider) toImage(img *armcompute.Image, created time.Time) provider.Image {
	labels := tagsOut(img.Tags)
	out := provider.Image{
		// Built from the name: Azure does not write an ID the same way in
		// every answer.
		ID:   p.imageID(deref(img.Name)),
		Name: deref(img.Name),
		Arch: labels[provider.LabelArch],
		// A managed image works only in its own region.
		Location: normLocation(deref(img.Location)),
		Recipe:   labels[provider.LabelRecipe],
		Created:  created,
		Labels:   labels,
	}
	if pr := img.Properties; pr != nil && pr.StorageProfile != nil && pr.StorageProfile.OSDisk != nil {
		out.SizeGB = float64(deref(pr.StorageProfile.OSDisk.DiskSizeGB))
	}
	return out
}

// CaptureImage saves the system disk of a stopped server as a managed image.
// The server cannot start again afterwards; the engine deletes it.
func (p *Provider) CaptureImage(ctx context.Context, serverName, location string, spec provider.ImageSpec) (*provider.Image, error) {
	if spec.Name == "" {
		return nil, userErr(nil, "Salvo cannot make an image without a name.")
	}
	vm, err := p.vms.Get(ctx, GroupName, serverName, &armcompute.VirtualMachinesClientGetOptions{Expand: ptr(armcompute.InstanceViewTypesInstanceView)})
	if err != nil {
		if isNotFound(err) {
			return nil, userErr(provider.ErrNotFound, "Azure has no server named "+serverName+" to make an image from.")
		}
		return nil, translate(err, "read the server "+serverName)
	}
	if !managed(vm.Tags) {
		return nil, foreignResourceErr("virtual machine", serverName)
	}
	src := p.toServer(&vm.VirtualMachine, "")
	// Azure captures only a machine that is switched off and released.
	deallocated := false
	if vm.Properties != nil && vm.Properties.InstanceView != nil {
		for _, st := range vm.Properties.InstanceView.Statuses {
			if st != nil && strings.EqualFold(deref(st.Code), "PowerState/deallocated") {
				deallocated = true
			}
		}
	}
	if !deallocated {
		if err := p.StopServer(ctx, serverName, location); err != nil {
			return nil, err
		}
	}
	// "Generalize" tells Azure that the disk has no machine identity left.
	if _, err := p.vms.Generalize(ctx, GroupName, serverName, nil); err != nil {
		return nil, translate(err, "mark the server "+serverName+" as ready for an image")
	}
	arch := spec.Arch
	if arch == "" {
		arch = src.Arch
	}
	// The image is made from the system disk alone, not from the whole
	// machine. An image of the whole machine would also hold a copy of every
	// attached data disk, and a server from such an image could not attach
	// its home volume at LUN 0.
	var osDisk *string
	if vm.Properties != nil && vm.Properties.StorageProfile != nil && vm.Properties.StorageProfile.OSDisk != nil && vm.Properties.StorageProfile.OSDisk.ManagedDisk != nil {
		osDisk = vm.Properties.StorageProfile.OSDisk.ManagedDisk.ID
	}
	if osDisk == nil {
		return nil, userErr(nil, "The server "+serverName+" has no managed system disk, so Salvo cannot make an image from it.")
	}
	poller, err := p.images.BeginCreateOrUpdate(ctx, GroupName, spec.Name, armcompute.Image{
		Location: vm.Location,
		Tags:     tagsIn(provider.Labels("", provider.RoleImage, provider.LabelArch, arch, provider.LabelRecipe, spec.Recipe)),
		Properties: &armcompute.ImageProperties{
			HyperVGeneration: ptr(armcompute.HyperVGenerationTypesV2),
			StorageProfile: &armcompute.ImageStorageProfile{
				OSDisk: &armcompute.ImageOSDisk{
					OSType:      ptr(armcompute.OperatingSystemTypesLinux),
					OSState:     ptr(armcompute.OperatingSystemStateTypesGeneralized),
					ManagedDisk: &armcompute.SubResource{ID: osDisk},
					Caching:     ptr(armcompute.CachingTypesReadWrite),
					// The image is stored once and read at each server
					// start. Standard storage is enough for that and costs
					// the least.
					StorageAccountType: ptr(armcompute.StorageAccountTypesStandardLRS),
				},
			},
		},
	}, nil)
	res, err := wait(ctx, poller, err)
	if err != nil {
		return nil, translate(err, "make the image "+spec.Name)
	}
	img := p.toImage(&res.Image, time.Now().UTC())
	return &img, nil
}

// listImages returns the Salvo images of the resource group. Azure keeps the
// creation time of an image only in the general resource list, so the two
// lists are joined.
func (p *Provider) listImages(ctx context.Context) ([]provider.Image, error) {
	var (
		images  []*armcompute.Image
		created = map[string]time.Time{}
	)
	err := inParallel(
		func() error {
			pager := p.images.NewListByResourceGroupPager(GroupName, nil)
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					if isNotFound(err) {
						return nil
					}
					return translate(err, "list the images")
				}
				images = append(images, page.Value...)
			}
			return nil
		},
		func() error {
			pager := p.resources.NewListByResourceGroupPager(GroupName, &armresources.ClientListByResourceGroupOptions{
				Filter: ptr("resourceType eq 'Microsoft.Compute/images'"),
				Expand: ptr("createdTime"),
			})
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					// The creation time is nice to have. The list of images
					// works without it.
					return nil
				}
				for _, r := range page.Value {
					if r != nil && r.CreatedTime != nil {
						created[strings.ToLower(deref(r.Name))] = *r.CreatedTime
					}
				}
			}
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	var out []provider.Image
	for _, img := range images {
		if img == nil || !managed(img.Tags) || tagsOut(img.Tags)[provider.LabelRole] != provider.RoleImage {
			continue
		}
		if img.Properties != nil && !strings.EqualFold(deref(img.Properties.ProvisioningState), "Succeeded") {
			continue
		}
		out = append(out, p.toImage(img, created[strings.ToLower(deref(img.Name))]))
	}
	return out, nil
}

// Images lists the Salvo images that servers in the region can use.
func (p *Provider) Images(ctx context.Context, location string) ([]provider.Image, error) {
	location, err := needLocation(location)
	if err != nil {
		return nil, err
	}
	all, err := p.listImages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Image, 0, len(all))
	for _, img := range all {
		if img.Location == location {
			out = append(out, img)
		}
	}
	return out, nil
}

// DeleteImage deletes a Salvo image. A missing image is not an error.
func (p *Provider) DeleteImage(ctx context.Context, id string) error {
	name, ok := p.imageNameFromID(id)
	if !ok {
		return userErr(nil, "`"+id+"` is not an image in the resource group `"+GroupName+"` of this subscription, so Salvo does not delete it.")
	}
	img, err := p.images.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return translate(err, "read the image "+name)
	}
	if !managed(img.Tags) {
		return foreignResourceErr("image", name)
	}
	poller, err := p.images.BeginDelete(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
		return translate(err, "delete the image "+name)
	}
	return nil
}

// imageNameFromID takes the image name out of a resource ID and checks that
// the ID points into Salvo's resource group. A bare name is accepted too.
func (p *Provider) imageNameFromID(id string) (string, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", false
	}
	if !strings.Contains(id, "/") {
		return id, true
	}
	prefix := strings.ToLower(p.groupID() + "/providers/Microsoft.Compute/images/")
	if !strings.HasPrefix(strings.ToLower(id), prefix) {
		return "", false
	}
	name := id[len(prefix):]
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}
