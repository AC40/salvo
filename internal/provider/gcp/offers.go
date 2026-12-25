package gcp

import (
	"context"
	"sort"
	"strings"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

// family describes one machine family that Salvo offers.
type family struct {
	arch string
	// newer chooses the regional factor of the price table.
	newer bool
	// pd is true when the family takes Persistent Disk. The families with
	// false take Hyperdisk only. Salvo volumes are pd-balanced disks, so a
	// server of such a family could not attach its volume. Their types are
	// listed with Available false.
	pd bool
	// names are the names of the family in the SKU descriptions of the
	// Cloud Billing Catalog: "<name> Core running in <place>".
	names []string
	// core and ram are the table prices in tableBase: US dollars per vCPU
	// and hour, and per GB of memory and hour.
	core, ram float64
}

// families are the families for coding and build work. Left out on purpose:
// the shared-core types and N1 (old), the memory, storage and GPU families
// (m, x, z, h, a, g), and every type with local SSDs or without a hypervisor.
var families = map[string]family{
	"e2":  {arch: provider.ArchAMD64, pd: true, names: []string{"E2 Instance"}, core: 0.02181159, ram: 0.00292353},
	"n2":  {arch: provider.ArchAMD64, pd: true, names: []string{"N2 Instance"}, core: 0.031611, ram: 0.004237},
	"n2d": {arch: provider.ArchAMD64, pd: true, names: []string{"N2D AMD Instance"}, core: 0.027502, ram: 0.003686},
	"t2d": {arch: provider.ArchAMD64, pd: true, names: []string{"T2D AMD Instance"}, core: 0.027502, ram: 0.003686},
	"c2":  {arch: provider.ArchAMD64, pd: true, names: []string{"Compute optimized", "Compute optimized Instance"}, core: 0.033982, ram: 0.004555},
	"c2d": {arch: provider.ArchAMD64, pd: true, names: []string{"C2D AMD Instance"}, core: 0.029563, ram: 0.003959},

	"t2a": {arch: provider.ArchARM64, newer: true, pd: true, names: []string{"T2A Arm Instance"}, core: 0.02646, ram: 0.00301},
	"c3":  {arch: provider.ArchAMD64, newer: true, pd: true, names: []string{"C3 Instance"}, core: 0.03465, ram: 0.003938},
	"c3d": {arch: provider.ArchAMD64, newer: true, pd: true, names: []string{"C3D Instance", "C3D AMD Instance"}, core: 0.029563, ram: 0.003959},

	// Hyperdisk only.
	"n4":  {arch: provider.ArchAMD64, newer: true, names: []string{"N4 Instance"}, core: 0.03119, ram: 0.00354},
	"n4d": {arch: provider.ArchAMD64, newer: true, names: []string{"N4D Instance", "N4D AMD Instance"}, core: 0.02911, ram: 0.00331},
	"n4a": {arch: provider.ArchARM64, newer: true, names: []string{"N4A Instance", "N4A Arm Instance"}, core: 0.02646, ram: 0.00301},
	"c4":  {arch: provider.ArchAMD64, newer: true, names: []string{"C4 Instance"}, core: 0.03465, ram: 0.003938},
	"c4d": {arch: provider.ArchAMD64, newer: true, names: []string{"C4D Instance", "C4D AMD Instance"}, core: 0.0327035, ram: 0.003753348},
	"c4a": {arch: provider.ArchARM64, newer: true, names: []string{"C4A Arm Instance", "C4A Instance"}, core: 0.03086, ram: 0.00351},
}

// billedCPUs holds the shared-core types that Salvo offers. Google charges
// them for a part of their vCPUs: e2-medium shows 2 vCPUs and costs 1.
var billedCPUs = map[string]float64{
	"e2-medium": 1,
}

// familyOf returns the family of a machine type: n2 for n2-standard-8.
func familyOf(machineType string) string {
	if i := strings.Index(machineType, "-"); i > 0 {
		return machineType[:i]
	}
	return machineType
}

// archOfType returns the architecture of a machine type from its family.
func archOfType(machineType string) string {
	fam := familyOf(machineType)
	if f, ok := families[fam]; ok {
		return f.arch
	}
	// The Arm families of Compute Engine end in "a" after the generation
	// number: t2a, c4a, n4a.
	switch fam {
	case "t2a", "c4a", "n4a", "a4a":
		return provider.ArchARM64
	}
	return provider.ArchAMD64
}

// Offers lists the machine types of a zone with their prices.
//
// Hourly is what one hour of a running server costs: the vCPUs and the
// memory of the type, plus the 64 GB boot disk and the external IPv4 address
// that every Salvo server has. SpotHourly is the same for a Spot server. The
// volume is not in it, because it is charged while no server runs, too.
//
// The prices come from the Cloud Billing Catalog API when the account can
// read it, and else from the table in pricetable.go. PriceInfo says which.
func (p *Provider) Offers(ctx context.Context, location string) ([]provider.Offer, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return nil, err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	var book *priceBook
	var bookErr error
	priced := make(chan struct{})
	go func() { defer close(priced); book, bookErr = p.priceBook(ctx, regionOf(zone)) }()
	var types []*compute.MachineType
	err = svc.MachineTypes.List(p.project, zone).Pages(ctx, func(l *compute.MachineTypeList) error {
		types = append(types, l.Items...)
		return nil
	})
	<-priced
	if bookErr != nil {
		return nil, bookErr
	}
	if err != nil {
		return nil, p.fail(err, "list the machine types of "+zone)
	}
	var out []provider.Offer
	for _, mt := range types {
		if o, ok := offerOf(mt, book); ok {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hourly != out[j].Hourly {
			return out[i].Hourly < out[j].Hourly
		}
		return out[i].Type < out[j].Type
	})
	return out, nil
}

// offerOf turns a machine type into an offer. The second result is false for
// a type that Salvo does not offer.
func offerOf(mt *compute.MachineType, book *priceBook) (provider.Offer, bool) {
	fam := familyOf(mt.Name)
	f, ok := families[fam]
	if !ok || mt.GuestCpus <= 0 || mt.MemoryMb <= 0 {
		return provider.Offer{}, false
	}
	localSSD := mt.BundledLocalSsds != nil && mt.BundledLocalSsds.PartitionCount > 0
	if len(mt.Accelerators) > 0 || localSSD ||
		strings.HasSuffix(mt.Name, "-lssd") || strings.HasSuffix(mt.Name, "-metal") {
		return provider.Offer{}, false
	}
	cpus := float64(mt.GuestCpus)
	if mt.IsSharedCpu {
		billed, ok := billedCPUs[mt.Name]
		if !ok {
			return provider.Offer{}, false
		}
		cpus = billed
	}
	memGB := float64(mt.MemoryMb) / 1024
	arch := f.arch
	switch mt.Architecture {
	case "ARM64":
		arch = provider.ArchARM64
	case "X86_64":
		arch = provider.ArchAMD64
	}
	o := provider.Offer{
		Type:      mt.Name,
		Arch:      arch,
		CPUs:      int(mt.GuestCpus),
		MemGB:     round(memGB, 2),
		DiskGB:    bootDiskGB,
		Currency:  currency,
		Dedicated: !mt.IsSharedCpu,
		Family:    fam,
	}
	o.Hourly, o.SpotHourly = book.server(fam, cpus, memGB)
	deprecated := mt.Deprecated != nil && mt.Deprecated.State != "" && mt.Deprecated.State != "ACTIVE"
	o.Available = !deprecated && f.pd && o.Hourly > 0
	return o, true
}

// VolumeMonthly is the price of one GB of pd-balanced per month in the
// region of the zone.
func (p *Provider) VolumeMonthly(ctx context.Context, location string) (float64, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return 0, err
	}
	book, err := p.priceBook(ctx, regionOf(zone))
	if err != nil {
		return 0, err
	}
	return book.disk, nil
}
