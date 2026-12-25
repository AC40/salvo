package azure

import (
	"context"
	"strconv"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/AC40/salvo/internal/provider"
)

// volumeSKU is the disk type of a home volume: Premium SSD with local
// redundancy.
//
// Why this type: a coding workload reads and writes many small files in
// short bursts (git, package installs, builds, language servers). A Premium
// SSD up to 512 GB has free "credit-based bursting": it saves credits while
// it is quiet and then gives up to 3500 operations and 170 MB per second for
// up to 30 minutes. A Standard SSD of the same size costs about half but
// stops at 500 to 600 operations per second, which makes a package install
// feel slow. Premium SSD v2 is cheaper and faster still, but it must sit in
// one availability zone, so the server could start only in that zone, and
// Salvo wants every size of the region as a choice when stock is short.
// Ultra disks have the same limit and cost far more.
//
// Every size that Offers returns supports Premium SSD (the "s" in the size
// name). The disk has no zone, so a server in any zone of the region, or in
// none, can attach it.
const volumeSKU = armcompute.DiskStorageAccountTypesPremiumLRS

// deviceHints are the stable paths of the disk at LUN 0 on Ubuntu 24.04, as
// seen on real servers (see docs/notes/azure.md).
//
// The first one comes from the package azure-vm-utils, which the Ubuntu
// image of Azure has. It exists with the SCSI and with the NVMe disk
// controller, so it is the only one that the agent needs in practice. The
// second is the older rule of the Azure Linux agent; it exists with SCSI
// only. The third is what udev itself makes with NVMe: Azure gives the data
// disk at LUN n the namespace n+2 of the NVMe controller for remote disks.
var deviceHints = []string{
	"/dev/disk/azure/data/by-lun/0",
	"/dev/disk/azure/scsi1/lun0",
	"/dev/disk/by-id/nvme-MSFT_NVMe_Accelerator_v1.0_SN:_00000_2",
}

func (p *Provider) toVolume(d *armcompute.Disk) *provider.Volume {
	labels := tagsOut(d.Tags)
	v := &provider.Volume{
		// Built from the name: Azure does not write an ID the same way in
		// every answer.
		ID:          p.diskID(deref(d.Name)),
		Name:        deref(d.Name),
		Location:    normLocation(deref(d.Location)),
		Machine:     labels[provider.LabelMachine],
		Attached:    p.attachedTo(d),
		Labels:      labels,
		DeviceHints: append([]string(nil), deviceHints...),
	}
	if pr := d.Properties; pr != nil {
		v.SizeGB = int(deref(pr.DiskSizeGB))
		if pr.TimeCreated != nil {
			v.Created = *pr.TimeCreated
		}
	}
	// The price comes from memory only. A call that works on a volume must
	// not wait for the price list.
	p.mu.Lock()
	if e, ok := p.diskPrices[v.Location]; ok {
		name, _ := diskTier(v.SizeGB)
		v.Monthly = e.tiers[name]
	}
	p.mu.Unlock()
	return v
}

// attachedTo is the ID of the server that holds the disk, or "".
func (p *Provider) attachedTo(d *armcompute.Disk) string {
	by := deref(d.ManagedBy)
	if by == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(by), strings.ToLower(p.groupID()+"/providers/Microsoft.Compute/virtualMachines/")) {
		return p.vmID(lastSegment(by))
	}
	return by
}

// getDisk returns the managed disk with that name. It returns ErrNotFound
// for a missing disk, and a plain error for a disk that Salvo did not make.
func (p *Provider) getDisk(ctx context.Context, name string) (*armcompute.Disk, error) {
	res, err := p.disks.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return nil, provider.ErrNotFound
		}
		return nil, translate(err, "read the volume "+name)
	}
	if !managed(res.Tags) {
		return nil, foreignResourceErr("disk", name)
	}
	return &res.Disk, nil
}

// GetVolume returns the volume with that name, or ErrNotFound.
func (p *Provider) GetVolume(ctx context.Context, name, location string) (*provider.Volume, error) {
	d, err := p.getDisk(ctx, name)
	if err != nil {
		return nil, err
	}
	return p.toVolume(d), nil
}

// EnsureVolume returns the volume with that name and makes it when it is
// missing. The new disk is empty and has no file system.
func (p *Provider) EnsureVolume(ctx context.Context, spec provider.VolumeSpec) (*provider.Volume, bool, error) {
	location, err := needLocation(spec.Location)
	if err != nil {
		return nil, false, err
	}
	if spec.Name == "" {
		return nil, false, userErr(nil, "Salvo cannot make a volume without a name.")
	}
	d, err := p.getDisk(ctx, spec.Name)
	if err == nil {
		v := p.toVolume(d)
		if v.Location != location {
			return nil, false, userErr(nil, "The volume "+spec.Name+" is in the region "+v.Location+", but the machine is set to "+location+". A volume cannot move to another region. Set the machine back to "+v.Location+", or remove the machine and make it again in "+location+".")
		}
		return v, false, nil
	}
	if err != provider.ErrNotFound {
		return nil, false, err
	}
	if spec.SizeGB < 1 || spec.SizeGB > 32767 {
		return nil, false, userErr(nil, "A volume on Azure must have between 1 and 32767 GB, not "+strconv.Itoa(spec.SizeGB)+".")
	}
	poller, err := p.disks.BeginCreateOrUpdate(ctx, GroupName, spec.Name, armcompute.Disk{
		Location: ptr(location),
		Tags:     tagsIn(provider.Labels(spec.Machine, provider.RoleVolume)),
		SKU:      &armcompute.DiskSKU{Name: ptr(volumeSKU)},
		Properties: &armcompute.DiskProperties{
			CreationData: &armcompute.CreationData{CreateOption: ptr(armcompute.DiskCreateOptionEmpty)},
			DiskSizeGB:   ptr(int32(spec.SizeGB)),
		},
	}, nil)
	res, err := wait(ctx, poller, err)
	if err != nil {
		return nil, false, translate(err, "make the volume "+spec.Name+" in "+location)
	}
	return p.toVolume(&res.Disk), true, nil
}

// ResizeVolume grows a volume. Azure cannot shrink a disk.
func (p *Provider) ResizeVolume(ctx context.Context, name, location string, sizeGB int) error {
	d, err := p.getDisk(ctx, name)
	if err != nil {
		if err == provider.ErrNotFound {
			return userErr(provider.ErrNotFound, "Azure has no volume named "+name+" to grow.")
		}
		return err
	}
	have := 0
	if d.Properties != nil {
		have = int(deref(d.Properties.DiskSizeGB))
	}
	switch {
	case sizeGB == have:
		return nil
	case sizeGB < have:
		return userErr(nil, "The volume "+name+" has "+strconv.Itoa(have)+" GB. Azure cannot make a disk smaller, so Salvo cannot set it to "+strconv.Itoa(sizeGB)+" GB.")
	case sizeGB > 32767:
		return userErr(nil, "A volume on Azure cannot have more than 32767 GB.")
	}
	poller, err := p.disks.BeginUpdate(ctx, GroupName, name, armcompute.DiskUpdate{
		Properties: &armcompute.DiskUpdateProperties{DiskSizeGB: ptr(int32(sizeGB))},
	}, nil)
	if _, err := wait(ctx, poller, err); err != nil {
		return translate(err, "grow the volume "+name+" to "+strconv.Itoa(sizeGB)+" GB")
	}
	return nil
}

// DeleteVolume deletes the volume and all data on it. A missing volume is
// not an error.
func (p *Provider) DeleteVolume(ctx context.Context, name, location string) error {
	d, err := p.getDisk(ctx, name)
	if err != nil {
		if err == provider.ErrNotFound {
			return nil
		}
		return err
	}
	if labels := tagsOut(d.Tags); labels[provider.LabelRole] != provider.RoleVolume {
		return userErr(nil, "The disk "+name+" is not a Salvo volume, so Salvo does not delete it.")
	}
	if by := deref(d.ManagedBy); by != "" {
		return userErr(nil, "The volume "+name+" is attached to the server "+lastSegment(by)+". Run `salvo down` for that machine first, then delete the volume.")
	}
	poller, err := p.disks.BeginDelete(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
		return translate(err, "delete the volume "+name)
	}
	return nil
}

// isVolume reports whether a disk is a home volume of Salvo.
func isVolume(d *armcompute.Disk) bool {
	if d == nil {
		return false
	}
	labels := tagsOut(d.Tags)
	return provider.IsManaged(labels) && strings.EqualFold(labels[provider.LabelRole], provider.RoleVolume)
}
