package azure

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/AC40/salvo/internal/provider"
)

// Inventory lists every Salvo resource of the subscription: what is in the
// resource group `salvo` and carries the tag managed-by=salvo.
func (p *Provider) Inventory(ctx context.Context) (*provider.Inventory, error) {
	inv := &provider.Inventory{Servers: []provider.Server{}, Volumes: []provider.Volume{}, Images: []provider.Image{}}
	if err := p.groupIsOurs(ctx); err != nil {
		if err == provider.ErrNotFound {
			return inv, nil
		}
		return nil, err
	}
	var (
		vms   []*armcompute.VirtualMachine
		disks []*armcompute.Disk
		addrs = map[string]string{}
	)
	err := inParallel(
		func() error {
			pager := p.vms.NewListPager(GroupName, nil)
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					return translate(err, "list the servers")
				}
				vms = append(vms, page.Value...)
			}
			return nil
		},
		func() error {
			pager := p.disks.NewListByResourceGroupPager(GroupName, nil)
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					return translate(err, "list the volumes")
				}
				disks = append(disks, page.Value...)
			}
			return nil
		},
		func() error {
			pager := p.ips.NewListPager(GroupName, nil)
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					return translate(err, "list the public addresses")
				}
				for _, ip := range page.Value {
					if ip != nil {
						addrs[strings.ToLower(deref(ip.Name))] = addressOf(ip)
					}
				}
			}
			return nil
		},
		func() error {
			var err error
			inv.Images, err = p.listImages(ctx)
			if inv.Images == nil {
				inv.Images = []provider.Image{}
			}
			return err
		},
	)
	if err != nil {
		return nil, err
	}

	// The list of machines has no power state. Ask for it per machine, at
	// the same time. A user has a handful of servers at most.
	servers := make([]*provider.Server, 0, len(vms))
	var fns []func() error
	for _, vm := range vms {
		if vm == nil || !managed(vm.Tags) {
			continue
		}
		s := p.toServer(vm, addrs[strings.ToLower(ipName(deref(vm.Name)))])
		servers = append(servers, s)
		fns = append(fns, func() error {
			view, err := p.vms.InstanceView(ctx, GroupName, s.Name, nil)
			if err != nil {
				return nil // the state stays unknown
			}
			var codes []string
			for _, st := range view.Statuses {
				if st != nil {
					codes = append(codes, deref(st.Code))
				}
			}
			state := ""
			if vm.Properties != nil {
				state = deref(vm.Properties.ProvisioningState)
			}
			s.Status = serverStatus(state, codes)
			return nil
		})
	}
	_ = inParallel(fns...)
	for _, s := range servers {
		inv.Servers = append(inv.Servers, *s)
	}

	// Prices for the volumes, but not at any cost: the price list is slow
	// at times, and an inventory without prices is still an inventory.
	locations := map[string]bool{}
	for _, d := range disks {
		if isVolume(d) {
			locations[normLocation(deref(d.Location))] = true
		}
	}
	if len(locations) > 0 {
		pctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		var pf []func() error
		for l := range locations {
			pf = append(pf, func() error { _, _ = p.diskTierPrices(pctx, l); return nil })
		}
		_ = inParallel(pf...)
		cancel()
	}
	for _, d := range disks {
		if isVolume(d) {
			inv.Volumes = append(inv.Volumes, *p.toVolume(d))
		}
	}
	sort.Slice(inv.Servers, func(i, j int) bool { return inv.Servers[i].Name < inv.Servers[j].Name })
	sort.Slice(inv.Volumes, func(i, j int) bool { return inv.Volumes[i].Name < inv.Volumes[j].Name })
	sort.Slice(inv.Images, func(i, j int) bool { return inv.Images[i].Created.After(inv.Images[j].Created) })
	return inv, nil
}
