package azure

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"

	"github.com/AC40/salvo/internal/provider"
)

// stockImage is Ubuntu Server 24.04 LTS from Canonical, Generation 2. The
// version "latest" gives the newest build of each day.
func stockImage(arch string) *armcompute.ImageReference {
	sku := "server"
	if arch == provider.ArchARM64 {
		sku = "server-arm64"
	}
	return &armcompute.ImageReference{
		Publisher: ptr("Canonical"),
		Offer:     ptr("ubuntu-24_04-lts"),
		SKU:       ptr(sku),
		Version:   ptr("latest"),
	}
}

// buildVM turns a ServerSpec into the request for Azure.
func (p *Provider) buildVM(spec provider.ServerSpec, location, arch string, sz size, known bool) armcompute.VirtualMachine {
	image := stockImage(arch)
	if spec.Image != nil {
		image = &armcompute.ImageReference{ID: ptr(spec.Image.ID)}
	}
	keys := make([]*armcompute.SSHPublicKey, 0, len(spec.AuthorizedKeys))
	for _, k := range spec.AuthorizedKeys {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, &armcompute.SSHPublicKey{
				Path:    ptr("/home/" + AdminUser + "/.ssh/authorized_keys"),
				KeyData: ptr(k),
			})
		}
	}
	storage := &armcompute.StorageProfile{
		ImageReference: image,
		OSDisk: &armcompute.OSDisk{
			Name:         ptr(osDiskName(spec.Name)),
			CreateOption: ptr(armcompute.DiskCreateOptionTypesFromImage),
			Caching:      ptr(armcompute.CachingTypesReadWrite),
			DeleteOption: ptr(armcompute.DiskDeleteOptionTypesDelete),
			DiskSizeGB:   ptr(int32(osDiskGB)),
			ManagedDisk:  &armcompute.ManagedDiskParameters{StorageAccountType: ptr(armcompute.StorageAccountTypesPremiumLRS)},
		},
	}
	if known && sz.NVMeOnly {
		storage.DiskControllerType = ptr(armcompute.DiskControllerTypesNVMe)
	}
	if spec.VolumeID != "" {
		storage.DataDisks = []*armcompute.DataDisk{{
			Lun:          ptr(int32(0)),
			Name:         ptr(lastSegment(spec.VolumeID)),
			CreateOption: ptr(armcompute.DiskCreateOptionTypesAttach),
			// The volume holds /home. It must outlive the server.
			DeleteOption: ptr(armcompute.DiskDeleteOptionTypesDetach),
			// No host cache: a cache on the host can lose writes that the
			// guest thinks are on the disk when the server is deleted.
			Caching:     ptr(armcompute.CachingTypesNone),
			ManagedDisk: &armcompute.ManagedDiskParameters{ID: ptr(spec.VolumeID)},
		}}
	}
	vm := armcompute.VirtualMachine{
		Location: ptr(location),
		Tags:     tagsIn(provider.Labels(spec.Machine, spec.Role, provider.LabelArch, arch)),
		Properties: &armcompute.VirtualMachineProperties{
			HardwareProfile: &armcompute.HardwareProfile{VMSize: ptr(armcompute.VirtualMachineSizeTypes(spec.Type))},
			StorageProfile:  storage,
			OSProfile: &armcompute.OSProfile{
				ComputerName:  ptr(spec.Name),
				AdminUsername: ptr(AdminUser),
				LinuxConfiguration: &armcompute.LinuxConfiguration{
					DisablePasswordAuthentication: ptr(true),
					SSH:                           &armcompute.SSHConfiguration{PublicKeys: keys},
				},
			},
			NetworkProfile: &armcompute.NetworkProfile{NetworkInterfaces: []*armcompute.NetworkInterfaceReference{{
				ID: ptr(p.groupID() + "/providers/Microsoft.Network/networkInterfaces/" + nicName(spec.Name)),
				Properties: &armcompute.NetworkInterfaceReferenceProperties{
					Primary:      ptr(true),
					DeleteOption: ptr(armcompute.DeleteOptionsDelete),
				},
			}}},
			// No securityProfile on purpose. Without one, Azure makes a
			// machine of the security type "Standard", and only such a
			// machine can become a managed image; a Trusted Launch machine
			// cannot. Asking for "Standard" by name does not work: Azure
			// then wants a preview feature on the subscription
			// (Microsoft.Compute/UseStandardSecurityType).
			// userData, not customData: the agent reads it from the metadata
			// service at every boot, and Azure hands it out unchanged.
			UserData: ptr(base64.StdEncoding.EncodeToString(spec.UserData)),
		},
	}
	if spec.Spot {
		vm.Properties.Priority = ptr(armcompute.VirtualMachinePriorityTypesSpot)
		vm.Properties.EvictionPolicy = ptr(armcompute.VirtualMachineEvictionPolicyTypesDelete)
		// -1 means: pay the current Spot price, up to the normal price.
		vm.Properties.BillingProfile = &armcompute.BillingProfile{MaxPrice: ptr(float64(-1))}
	}
	if spec.SelfDestruct {
		vm.Identity = &armcompute.VirtualMachineIdentity{
			Type:                   ptr(armcompute.ResourceIdentityTypeUserAssigned),
			UserAssignedIdentities: map[string]*armcompute.UserAssignedIdentitiesValue{p.identityID(): {}},
		}
	}
	return vm
}

// CreateServer makes a server and returns when Azure has started it.
func (p *Provider) CreateServer(ctx context.Context, spec provider.ServerSpec) (*provider.Server, error) {
	location, err := needLocation(spec.Location)
	if err != nil {
		return nil, err
	}
	switch {
	case spec.Name == "":
		return nil, userErr(nil, "Salvo cannot make a server without a name.")
	case spec.Type == "":
		return nil, userErr(nil, "Salvo cannot make the server "+spec.Name+" without a size.")
	case len(spec.AuthorizedKeys) == 0:
		return nil, userErr(nil, "Salvo cannot make the server "+spec.Name+" without an SSH key. Azure needs at least one public key, because password login is off.")
	case spec.Role == "":
		spec.Role = provider.RoleServer
	}
	what := "make the server " + spec.Name + " (" + spec.Type + " in " + location + ")"
	started := time.Now()

	if _, err := p.vms.Get(ctx, GroupName, spec.Name, nil); err == nil {
		return nil, userErr(nil, "A server named "+spec.Name+" already exists in Azure. Run `salvo down` for that machine first, or choose another name.")
	} else if !isNotFound(err) {
		return nil, translate(err, what)
	}
	sz, known := p.sizeHint(location, spec.Type)
	arch := spec.Arch
	if arch == "" {
		arch = provider.ArchAMD64
		if known {
			arch = sz.Arch
		}
	}
	if known && sz.Arch != arch {
		return nil, userErr(nil, "The size "+spec.Type+" has "+sz.Arch+" processors, but the machine asks for "+arch+". Choose a size with the right processor type.")
	}
	if spec.Image != nil && known && sz.NVMeOnly {
		return nil, nvmeImageErr(spec.Type, arch)
	}

	// From here on there is something to clean up when a step fails.
	fail := func(err error) (*provider.Server, error) {
		// The cleanup must run even when the caller gave up.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		_ = p.removeServer(cctx, spec.Name, started)
		if c, ok := readCloudError(err); ok {
			switch {
			case spec.Image != nil && strings.Contains(c.message, "Disk controller type 'NVMe' not supported"):
				return nil, nvmeImageErr(spec.Type, arch)
			case c.status == 404 || c.has("ResourceGroupNotFound", "InvalidResourceReference"):
				return nil, &Error{Code: c.code(), Message: "Azure could not " + what + ", because something that Salvo prepares for a region is missing" + cloudSays(c) + " Run the command again; Salvo then makes the resource group, the network and the identity."}
			}
		}
		return nil, translate(err, what)
	}

	// The public address and the network interface come first, one after
	// the other, because each needs the one before. Azure can also make both
	// together with the machine, but then it chooses the name of the address
	// itself, and the machine is not ready any sooner (measured).
	tags := tagsIn(provider.Labels(spec.Machine, spec.Role))
	ipPoller, err := p.ips.BeginCreateOrUpdate(ctx, GroupName, ipName(spec.Name), armnetwork.PublicIPAddress{
		Location: ptr(location),
		Tags:     tags,
		SKU:      &armnetwork.PublicIPAddressSKU{Name: ptr(armnetwork.PublicIPAddressSKUNameStandard), Tier: ptr(armnetwork.PublicIPAddressSKUTierRegional)},
		Properties: &armnetwork.PublicIPAddressPropertiesFormat{
			PublicIPAllocationMethod: ptr(armnetwork.IPAllocationMethodStatic),
			PublicIPAddressVersion:   ptr(armnetwork.IPVersionIPv4),
		},
	}, nil)
	ipRes, err := wait(ctx, ipPoller, err)
	if err != nil {
		return fail(err)
	}
	ip := ipRes.PublicIPAddress

	nicPoller, err := p.nics.BeginCreateOrUpdate(ctx, GroupName, nicName(spec.Name), armnetwork.Interface{
		Location: ptr(location),
		Tags:     tags,
		Properties: &armnetwork.InterfacePropertiesFormat{
			EnableAcceleratedNetworking: ptr(known && sz.FastNetwork),
			IPConfigurations: []*armnetwork.InterfaceIPConfiguration{{
				Name: ptr("ipconfig1"),
				Properties: &armnetwork.InterfaceIPConfigurationPropertiesFormat{
					Primary:                   ptr(true),
					PrivateIPAllocationMethod: ptr(armnetwork.IPAllocationMethodDynamic),
					Subnet:                    &armnetwork.Subnet{ID: ptr(p.subnetID(location))},
					PublicIPAddress: &armnetwork.PublicIPAddress{
						ID:         ip.ID,
						Properties: &armnetwork.PublicIPAddressPropertiesFormat{DeleteOption: ptr(armnetwork.DeleteOptionsDelete)},
					},
				},
			}},
		},
	}, nil)
	if _, err := wait(ctx, nicPoller, err); err != nil {
		return fail(err)
	}

	// If-None-Match makes Azure refuse the request when a server with this
	// name was made in the meantime. Without it, Azure would change that one.
	vmPoller, err := p.vms.BeginCreateOrUpdate(ctx, GroupName, spec.Name, p.buildVM(spec, location, arch, sz, known),
		&armcompute.VirtualMachinesClientBeginCreateOrUpdateOptions{IfNoneMatch: ptr("*")})
	if err != nil && isConflict(err) && !isCapacityErr(err) {
		if _, gerr := p.vms.Get(ctx, GroupName, spec.Name, nil); gerr == nil {
			return nil, userErr(nil, "A server named "+spec.Name+" already exists in Azure. Run `salvo down` for that machine first, or choose another name.")
		}
	}
	vmRes, err := wait(ctx, vmPoller, err)
	if err != nil {
		return fail(err)
	}

	// The system disk gets its tags now, because Azure makes that disk
	// itself and gives it none. Salvo starts the change and does not wait.
	_, _ = p.disks.BeginUpdate(ctx, GroupName, osDiskName(spec.Name), armcompute.DiskUpdate{Tags: tags}, nil)

	s := p.toServer(&vmRes.VirtualMachine, addressOf(&ip))
	// Azure has started the machine when the create call ends.
	s.Status = provider.ServerRunning
	if s.PublicIP == "" {
		if got, err := p.ips.Get(ctx, GroupName, ipName(spec.Name), nil); err == nil {
			s.PublicIP = addressOf(&got.PublicIPAddress)
		}
	}
	if s.PublicIP == "" {
		return fail(userErr(nil, "Azure made the server "+spec.Name+" but gave it no public address. Try again."))
	}
	return s, nil
}

// sizeHint says what CreateServer must know about a size, without a call to
// Azure. The list of sizes takes Azure five to six seconds, and a `salvo up`
// must not wait for it. When Offers ran before on this provider value, the
// answer comes from its list. If not, it comes from the name of the size,
// with two rules that hold for every size that Offers can return (checked
// against the full lists of six regions): the letter p means ARM, and all of
// them support accelerated networking. The disk controller is then left to
// Azure. The second result is false for a size that Salvo does not know.
func (p *Provider) sizeHint(location, name string) (size, bool) {
	p.mu.Lock()
	c := p.catalogs[location]
	p.mu.Unlock()
	if c != nil {
		if s, ok := c.sizes[strings.ToLower(name)]; ok {
			return s, true
		}
	}
	parsed, ok := parseSizeName(name)
	if !ok {
		return size{}, false
	}
	s := size{Name: name, Family: parsed.Family, Series: parsed.Series, Arch: provider.ArchAMD64, FastNetwork: true}
	if strings.Contains(parsed.Features, "p") {
		s.Arch = provider.ArchARM64
	}
	return s, true
}

func nvmeImageErr(sizeName, arch string) error {
	return userErr(nil, "The size "+sizeName+" has only the NVMe disk controller, and Azure cannot start a Salvo image with it. Choose a size of the B series or of the generation v5, for example "+scsiExample(arch)+".")
}

func scsiExample(arch string) string {
	if arch == provider.ArchARM64 {
		return "Standard_D4ps_v6"
	}
	return "Standard_D4as_v5"
}

func isCapacityErr(err error) bool {
	c, ok := readCloudError(err)
	return ok && isCapacity(c)
}

func addressOf(ip *armnetwork.PublicIPAddress) string {
	if ip == nil || ip.Properties == nil {
		return ""
	}
	return deref(ip.Properties.IPAddress)
}

// serverStatus maps the state of an Azure machine. powerCodes are the codes
// of the instance view, for example "PowerState/running".
func serverStatus(provisioningState string, powerCodes []string) provider.ServerStatus {
	if strings.EqualFold(provisioningState, "Deleting") {
		return provider.ServerStopping
	}
	for _, code := range powerCodes {
		state, ok := strings.CutPrefix(strings.ToLower(code), "powerstate/")
		if !ok {
			continue
		}
		switch state {
		case "running":
			return provider.ServerRunning
		case "starting":
			return provider.ServerStarting
		case "stopping", "deallocating":
			return provider.ServerStopping
		case "stopped", "deallocated":
			return provider.ServerStopped
		}
		return provider.ServerUnknown
	}
	if strings.EqualFold(provisioningState, "Creating") {
		return provider.ServerStarting
	}
	return provider.ServerUnknown
}

// toServer maps an Azure machine. The ID is built from the name, because
// Azure writes the same resource ID with different capitals in different
// answers ("resourceGroups/salvo" and "resourceGroups/SALVO").
func (p *Provider) toServer(vm *armcompute.VirtualMachine, publicIP string) *provider.Server {
	labels := tagsOut(vm.Tags)
	s := &provider.Server{
		ID:       p.vmID(deref(vm.Name)),
		Name:     deref(vm.Name),
		Machine:  labels[provider.LabelMachine],
		Role:     labels[provider.LabelRole],
		Location: normLocation(deref(vm.Location)),
		Arch:     labels[provider.LabelArch],
		Status:   provider.ServerUnknown,
		PublicIP: publicIP,
		Labels:   labels,
		SSHUser:  AdminUser,
	}
	if pr := vm.Properties; pr != nil {
		if pr.HardwareProfile != nil && pr.HardwareProfile.VMSize != nil {
			s.Type = string(*pr.HardwareProfile.VMSize)
		}
		if pr.TimeCreated != nil {
			s.Created = *pr.TimeCreated
		}
		s.Spot = pr.Priority != nil && *pr.Priority == armcompute.VirtualMachinePriorityTypesSpot
		var codes []string
		if pr.InstanceView != nil {
			for _, st := range pr.InstanceView.Statuses {
				if st != nil {
					codes = append(codes, deref(st.Code))
				}
			}
		}
		s.Status = serverStatus(deref(pr.ProvisioningState), codes)
	}
	return s
}

// GetServer returns the server with that name, or ErrNotFound.
func (p *Provider) GetServer(ctx context.Context, name, location string) (*provider.Server, error) {
	var (
		vm     armcompute.VirtualMachinesClientGetResponse
		ipAddr string
	)
	err := inParallel(
		func() error {
			var err error
			vm, err = p.vms.Get(ctx, GroupName, name, &armcompute.VirtualMachinesClientGetOptions{Expand: ptr(armcompute.InstanceViewTypesInstanceView)})
			if err != nil {
				if isNotFound(err) {
					return provider.ErrNotFound
				}
				return translate(err, "read the server "+name)
			}
			return nil
		},
		func() error {
			// A missing address is not an error here: the server decides.
			if ip, err := p.ips.Get(ctx, GroupName, ipName(name), nil); err == nil {
				ipAddr = addressOf(&ip.PublicIPAddress)
			}
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	if !managed(vm.Tags) {
		return nil, foreignResourceErr("virtual machine", name)
	}
	return p.toServer(&vm.VirtualMachine, ipAddr), nil
}

// StopServer switches the server off and releases its hardware
// ("deallocate"), and waits until that is done. A machine that is only
// stopped inside the guest still costs the full price on Azure.
func (p *Provider) StopServer(ctx context.Context, name, location string) error {
	vm, err := p.vms.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return userErr(provider.ErrNotFound, "Azure has no server named "+name+" to stop.")
		}
		return translate(err, "read the server "+name)
	}
	if !managed(vm.Tags) {
		return foreignResourceErr("virtual machine", name)
	}
	poller, err := p.vms.BeginDeallocate(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil {
		return translate(err, "stop the server "+name)
	}
	return nil
}

// DeleteServer deletes the server with its system disk, address and network
// interface, and returns when the volume is free for the next server.
func (p *Provider) DeleteServer(ctx context.Context, name, location string) error {
	return p.removeServer(ctx, name, time.Time{})
}

// removeServer does the work of DeleteServer. madeSince is set by a failed
// CreateServer: a system disk that is younger belongs to that call, also
// when its tag is not on it yet.
func (p *Provider) removeServer(ctx context.Context, name string, madeSince time.Time) error {
	vm, err := p.vms.Get(ctx, GroupName, name, nil)
	switch {
	case err == nil:
		if !managed(vm.Tags) {
			return foreignResourceErr("virtual machine", name)
		}
		if err := p.keepDataDisks(ctx, name, &vm.VirtualMachine); err != nil {
			return err
		}
		// Force: do not wait for the guest to shut down. Nothing of value
		// lives on the system disk, and the agent has unmounted the volume.
		poller, err := p.vms.BeginDelete(ctx, GroupName, name, &armcompute.VirtualMachinesClientBeginDeleteOptions{ForceDeletion: ptr(true)})
		if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
			return translate(err, "delete the server "+name)
		}
	case !isNotFound(err):
		return translate(err, "read the server "+name)
	}

	// What the delete of the machine left behind, if anything. That happens
	// when a create failed halfway.
	err = inParallel(
		func() error {
			if err := p.removeNIC(ctx, nicName(name)); err != nil {
				return err
			}
			return p.removeIP(ctx, ipName(name))
		},
		func() error { return p.removeOSDisk(ctx, osDiskName(name), madeSince) },
	)
	if err != nil {
		return err
	}
	return p.waitVolumesFree(ctx, name)
}

// keepDataDisks makes sure that the delete of the machine cannot delete a
// volume. Salvo attaches every volume with the delete option "Detach". If
// somebody changed that outside of Salvo, the volumes are detached first.
func (p *Provider) keepDataDisks(ctx context.Context, name string, vm *armcompute.VirtualMachine) error {
	if vm.Properties == nil || vm.Properties.StorageProfile == nil {
		return nil
	}
	risky := false
	for _, d := range vm.Properties.StorageProfile.DataDisks {
		if d != nil && (d.DeleteOption == nil || *d.DeleteOption != armcompute.DiskDeleteOptionTypesDetach) {
			risky = true
		}
	}
	if !risky {
		return nil
	}
	poller, err := p.vms.BeginUpdate(ctx, GroupName, name, armcompute.VirtualMachineUpdate{
		Properties: &armcompute.VirtualMachineProperties{StorageProfile: &armcompute.StorageProfile{DataDisks: []*armcompute.DataDisk{}}},
	}, nil)
	if _, err := wait(ctx, poller, err); err != nil {
		return translate(err, "detach the volume from the server "+name+" before the delete")
	}
	return nil
}

func (p *Provider) removeNIC(ctx context.Context, name string) error {
	nic, err := p.nics.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return translate(err, "read the network interface "+name)
	}
	if !managed(nic.Tags) {
		return nil
	}
	poller, err := p.nics.BeginDelete(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
		return translate(err, "delete the network interface "+name)
	}
	return nil
}

func (p *Provider) removeIP(ctx context.Context, name string) error {
	ip, err := p.ips.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return translate(err, "read the public address "+name)
	}
	if !managed(ip.Tags) {
		return nil
	}
	poller, err := p.ips.BeginDelete(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
		return translate(err, "delete the public address "+name)
	}
	return nil
}

func (p *Provider) removeOSDisk(ctx context.Context, name string, madeSince time.Time) error {
	disk, err := p.disks.Get(ctx, GroupName, name, nil)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return translate(err, "read the system disk "+name)
	}
	ours := managed(disk.Tags)
	if !ours && !madeSince.IsZero() && disk.Properties != nil && disk.Properties.TimeCreated != nil {
		// Made by the CreateServer call that is cleaning up right now.
		ours = disk.Properties.TimeCreated.After(madeSince.Add(-time.Minute))
	}
	if !ours || deref(disk.ManagedBy) != "" {
		return nil
	}
	poller, err := p.disks.BeginDelete(ctx, GroupName, name, nil)
	if _, err := wait(ctx, poller, err); err != nil && !isNotFound(err) {
		return translate(err, "delete the system disk "+name)
	}
	return nil
}

// waitVolumesFree returns when no disk says that it is attached to the
// server. Azure needs a moment after the delete of a machine.
func (p *Provider) waitVolumesFree(ctx context.Context, server string) error {
	vmID := p.vmID(server)
	deadline := time.Now().Add(5 * time.Minute)
	for {
		busy := ""
		pager := p.disks.NewListByResourceGroupPager(GroupName, nil)
		for pager.More() {
			page, err := pager.NextPage(ctx)
			if err != nil {
				if isNotFound(err) {
					return nil
				}
				return translate(err, "read the volumes")
			}
			for _, d := range page.Value {
				if d != nil && strings.EqualFold(deref(d.ManagedBy), vmID) {
					busy = deref(d.Name)
				}
			}
		}
		if busy == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return userErr(nil, "Azure deleted the server "+server+", but the disk "+busy+" is still attached to it after 5 minutes. Wait a few minutes and try again.")
		}
		if err := sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}
