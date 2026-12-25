package gcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

// sshKeysValue builds the value of the ssh-keys metadata: one line
// "salvoadmin:<key>" per public key. The guest agent on the server makes the
// user from it and writes the keys to its authorized_keys file.
func sshKeysValue(keys []string) string {
	var lines []string
	for _, k := range keys {
		// One entry may hold a whole authorized_keys file.
		for _, line := range strings.Split(k, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			lines = append(lines, SSHUser+":"+line)
		}
	}
	return strings.Join(lines, "\n")
}

// stockImage is the URL of the newest Ubuntu 24.04 LTS image of Canonical.
func stockImage(arch string) string {
	family := stockImageAMD64
	if arch == provider.ArchARM64 {
		family = stockImageARM64
	}
	return "projects/" + stockImageProject + "/global/images/family/" + family
}

// serverArch settles the architecture of a new server from the spec, the
// image and the machine type, and fails when they disagree.
func serverArch(spec provider.ServerSpec) (string, error) {
	typeArch := archOfType(spec.Type)
	arch := spec.Arch
	if arch == "" {
		arch = typeArch
	}
	if arch != provider.ArchAMD64 && arch != provider.ArchARM64 {
		return "", fmt.Errorf("The architecture %q is not known. Use amd64 or arm64.", arch)
	}
	if arch != typeArch {
		return "", fmt.Errorf("The type %s is an %s type, but the server needs %s. Choose a type of the right architecture.", spec.Type, typeArch, arch)
	}
	if spec.Image != nil && spec.Image.Arch != "" && spec.Image.Arch != arch {
		return "", fmt.Errorf("The image %s is for %s, but the type %s is an %s type.", spec.Image.Name, spec.Image.Arch, spec.Type, arch)
	}
	return arch, nil
}

// instanceFor builds the instance of a spec. network is the URL of the
// network.
func (p *Provider) instanceFor(spec provider.ServerSpec, zone, arch, network string) *compute.Instance {
	labels := provider.Labels(spec.Machine, spec.Role)
	image := stockImage(arch)
	if spec.Image != nil {
		image = p.global("images", spec.Image.ID)
	}
	disks := []*compute.AttachedDisk{{
		Boot:       true,
		AutoDelete: true,
		DeviceName: bootDevice,
		Type:       "PERSISTENT",
		Mode:       "READ_WRITE",
		InitializeParams: &compute.AttachedDiskInitializeParams{
			// The boot disk gets the name of the instance.
			SourceImage: image,
			DiskSizeGb:  bootDiskGB,
			DiskType:    p.zonal(zone, "diskTypes", diskType),
			Labels:      labels,
		},
	}}
	if spec.VolumeID != "" {
		disks = append(disks, &compute.AttachedDisk{
			Source:     p.zonal(zone, "disks", spec.VolumeID),
			DeviceName: homeDevice,
			Type:       "PERSISTENT",
			Mode:       "READ_WRITE",
			Boot:       false,
			AutoDelete: false,
			// False is the zero value and would be left out. Send it, so
			// that the volume never goes away with a server.
			ForceSendFields: []string{"AutoDelete", "Boot"},
		})
	}

	meta := []*compute.MetadataItems{
		{Key: MetadataConfig, Value: ptr(string(spec.UserData))},
		// OS Login would replace the keys below with IAM logins.
		{Key: "enable-oslogin", Value: ptr("FALSE")},
		// The keys of the whole project would open this server too, for
		// everybody who put one there.
		{Key: "block-project-ssh-keys", Value: ptr("TRUE")},
	}
	if keys := sshKeysValue(spec.AuthorizedKeys); keys != "" {
		meta = append(meta, &compute.MetadataItems{Key: "ssh-keys", Value: ptr(keys)})
	}

	inst := &compute.Instance{
		Name:        spec.Name,
		Description: "Salvo " + spec.Role,
		MachineType: p.zonal(zone, "machineTypes", spec.Type),
		Labels:      labels,
		Tags:        &compute.Tags{Items: []string{netTag}},
		Disks:       disks,
		Metadata:    &compute.Metadata{Items: meta},
		NetworkInterfaces: []*compute.NetworkInterface{{
			Network: network,
			// An access config with no address asks for an ephemeral
			// external IPv4 address. It goes away with the instance.
			AccessConfigs: []*compute.AccessConfig{{Name: "External NAT", Type: "ONE_TO_ONE_NAT"}},
		}},
	}
	if spec.Spot {
		inst.Scheduling = &compute.Scheduling{
			ProvisioningModel: "SPOT",
			// Google deletes the instance when it takes the capacity back.
			// The boot disk goes with it and the volume stays.
			InstanceTerminationAction: "DELETE",
			AutomaticRestart:          ptr(false),
			OnHostMaintenance:         "TERMINATE",
		}
	}
	if spec.SelfDestruct {
		// "default" is the default compute service account of the project.
		inst.ServiceAccounts = []*compute.ServiceAccount{{Email: "default", Scopes: []string{scopeCompute}}}
	}
	return inst
}

// CreateServer makes an instance and returns when it has a public address.
//
// With SelfDestruct the instance runs as the default compute service account
// with the compute scope. For that, the account of Salvo needs the role
// Service Account User. The delete from inside the server works only when
// the default compute service account holds compute.instances.delete, see
// docs/notes/gcp.md.
func (p *Provider) CreateServer(ctx context.Context, spec provider.ServerSpec) (*provider.Server, error) {
	zone, err := zoneOf(spec.Location)
	if err != nil {
		return nil, err
	}
	if spec.Name == "" || spec.Type == "" {
		return nil, errors.New("A server needs a name and a type.")
	}
	if spec.Role == "" {
		spec.Role = provider.RoleServer
	}
	if f, ok := families[familyOf(spec.Type)]; ok && !f.pd {
		return nil, fmt.Errorf("The type %s works with Hyperdisk disks only. Salvo uses Balanced Persistent Disks, so it cannot use this type. Choose a type of another family, for example e2, n2, n2d, c3, c3d, t2d or t2a.", spec.Type)
	}
	arch, err := serverArch(spec)
	if err != nil {
		return nil, err
	}
	if spec.Image != nil && spec.Image.ID == "" {
		return nil, errors.New("The image has no ID.")
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	what := "create the server " + spec.Name

	if _, err := svc.Instances.Get(p.project, zone, spec.Name).Fields("name").Context(ctx).Do(); err == nil {
		return nil, &userError{msg: fmt.Sprintf("A server with the name %s exists already in %s.", spec.Name, zone)}
	} else if !isNotFound(err) {
		return nil, p.fail(err, what)
	}

	if spec.VolumeID != "" {
		d, err := svc.Disks.Get(p.project, zone, spec.VolumeID).Context(ctx).Do()
		if err != nil {
			if isNotFound(err) {
				return nil, &userError{msg: fmt.Sprintf("The volume %s does not exist in %s.", spec.VolumeID, zone), kind: provider.ErrNotFound}
			}
			return nil, p.fail(err, "read the volume "+spec.VolumeID)
		}
		if !provider.IsManaged(d.Labels) {
			return nil, notOurs("disk", spec.VolumeID)
		}
		if len(d.Users) > 0 {
			return nil, &userError{msg: fmt.Sprintf("The volume %s is attached to the server %s. Delete that server first.", spec.VolumeID, last(d.Users[0]))}
		}
	}

	network, err := p.serverNetwork(ctx, svc, zone)
	if err != nil {
		return nil, err
	}

	// The request goes on when the user presses Ctrl-C now: a server that
	// nobody knows of would run and cost money.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	op, err := svc.Instances.Insert(p.project, zone, p.instanceFor(spec, zone, arch, network)).Context(ictx).Do()
	cancel()
	if err != nil {
		if isConflict(err) {
			return nil, &userError{msg: fmt.Sprintf("A server or a disk with the name %s exists already in %s.", spec.Name, zone)}
		}
		return nil, p.fail(err, what)
	}
	// The API took the request, so the name belongs to this call. Remove
	// what a failed or stopped create leaves behind.
	fail := func(err error) (*provider.Server, error) {
		p.removeFailed(ctx, svc, zone, spec.Name, op)
		return nil, err
	}
	if err := p.waitZone(ctx, svc, zone, op, what); err != nil {
		return fail(err)
	}

	// The address is there when the operation is done. Look again for a
	// short time when it is not.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		inst, err := svc.Instances.Get(p.project, zone, spec.Name).Context(ctx).Do()
		if err != nil {
			return fail(p.fail(err, "read the new server "+spec.Name))
		}
		s := p.toServer(inst)
		if s.PublicIP != "" {
			return s, nil
		}
		if time.Now().After(deadline) {
			return fail(&userError{msg: fmt.Sprintf("The server %s has no public address. Check that the project allows external addresses (organization policy compute.vmExternalIpAccess).", spec.Name)})
		}
		if err := sleep(ctx, p.poll); err != nil {
			return fail(err)
		}
	}
}

// removeFailed deletes the instance of a create that failed half way. It
// runs with its own deadline, and its own failure is not reported: the
// caller already returns the error of the create.
func (p *Provider) removeFailed(ctx context.Context, svc *compute.Service, zone, name string, create *compute.Operation) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	if ctx.Err() != nil {
		// The create still runs, and Google refuses a delete until it ends.
		_ = p.waitZone(cctx, svc, zone, create, "create the server "+name)
	}
	inst, err := svc.Instances.Get(p.project, zone, name).Fields("name", "labels").Context(cctx).Do()
	if err != nil || !provider.IsManaged(inst.Labels) {
		return
	}
	op, err := svc.Instances.Delete(p.project, zone, name).Context(cctx).Do()
	if err != nil {
		return
	}
	_ = p.waitZone(cctx, svc, zone, op, "delete the server "+name)
}

func notOurs(kind, name string) error {
	return &userError{msg: fmt.Sprintf("The project has a %s with the name %s that Salvo did not make (it lacks the label %s=%s). Salvo does not touch it. Rename or delete it, or choose another machine name.",
		kind, name, provider.LabelManaged, provider.ManagedValue)}
}

func serverStatus(s string) provider.ServerStatus {
	switch s {
	case "PROVISIONING", "STAGING", "PENDING":
		return provider.ServerStarting
	case "RUNNING":
		return provider.ServerRunning
	case "STOPPING", "SUSPENDING", "PENDING_STOP", "DEPROVISIONING":
		return provider.ServerStopping
	case "TERMINATED", "STOPPED", "SUSPENDED":
		return provider.ServerStopped
	}
	return provider.ServerUnknown
}

func (p *Provider) toServer(inst *compute.Instance) *provider.Server {
	s := &provider.Server{
		ID:       inst.Name,
		Name:     inst.Name,
		Machine:  inst.Labels[provider.LabelMachine],
		Role:     inst.Labels[provider.LabelRole],
		Location: last(inst.Zone),
		Type:     last(inst.MachineType),
		Status:   serverStatus(inst.Status),
		Created:  parseTime(inst.CreationTimestamp),
		Labels:   inst.Labels,
		SSHUser:  SSHUser,
	}
	s.Arch = archOfType(s.Type)
	for _, d := range inst.Disks {
		if !d.Boot {
			continue
		}
		switch d.Architecture {
		case "ARM64":
			s.Arch = provider.ArchARM64
		case "X86_64":
			s.Arch = provider.ArchAMD64
		}
	}
	if sch := inst.Scheduling; sch != nil {
		s.Spot = sch.ProvisioningModel == "SPOT" || sch.Preemptible
	}
	for _, nic := range inst.NetworkInterfaces {
		for _, ac := range nic.AccessConfigs {
			if ac.NatIP != "" && s.PublicIP == "" {
				s.PublicIP = ac.NatIP
			}
		}
	}
	return s
}

func (p *Provider) GetServer(ctx context.Context, name, location string) (*provider.Server, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return nil, err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	inst, err := svc.Instances.Get(p.project, zone, name).Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil, &userError{msg: fmt.Sprintf("The server %s does not exist in %s.", name, zone), kind: provider.ErrNotFound}
		}
		return nil, p.fail(err, "read the server "+name)
	}
	if !provider.IsManaged(inst.Labels) {
		// Not ErrNotFound: the name is taken, and a create would fail.
		return nil, notOurs("server", name)
	}
	return p.toServer(inst), nil
}

// StopServer switches the instance off and waits until it is TERMINATED,
// which is the name of Google for "off". A stopped instance costs nothing
// for CPU and memory.
func (p *Provider) StopServer(ctx context.Context, name, location string) error {
	zone, err := zoneOf(location)
	if err != nil {
		return err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	what := "stop the server " + name
	inst, err := svc.Instances.Get(p.project, zone, name).Fields("name", "status", "labels").Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return &userError{msg: fmt.Sprintf("The server %s does not exist in %s.", name, zone), kind: provider.ErrNotFound}
		}
		return p.fail(err, what)
	}
	if !provider.IsManaged(inst.Labels) {
		return notOurs("server", name)
	}
	if inst.Status != "TERMINATED" {
		op, err := svc.Instances.Stop(p.project, zone, name).Context(ctx).Do()
		if err != nil {
			return p.fail(err, what)
		}
		if err := p.waitZone(ctx, svc, zone, op, what); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		inst, err := svc.Instances.Get(p.project, zone, name).Fields("status").Context(ctx).Do()
		if err != nil {
			return p.fail(err, what)
		}
		if inst.Status == "TERMINATED" {
			return nil
		}
		if time.Now().After(deadline) {
			return &userError{msg: fmt.Sprintf("The server %s is not off after 5 minutes. Its status is %s.", name, inst.Status)}
		}
		if err := sleep(ctx, p.poll); err != nil {
			return err
		}
	}
}

// DeleteServer deletes the instance. The boot disk and the address go with
// it. The volume is attached with autoDelete false, so it stays, and the
// call returns when no instance uses it any more.
func (p *Provider) DeleteServer(ctx context.Context, name, location string) error {
	zone, err := zoneOf(location)
	if err != nil {
		return err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	what := "delete the server " + name
	inst, err := svc.Instances.Get(p.project, zone, name).Fields("name", "labels", "disks(source,boot,autoDelete)").Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return p.fail(err, what)
	}
	if !provider.IsManaged(inst.Labels) {
		return notOurs("server", name)
	}
	op, err := svc.Instances.Delete(p.project, zone, name).Context(ctx).Do()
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
	// The disks that stay must be free before the next server can take them.
	for _, d := range inst.Disks {
		if d.AutoDelete || d.Source == "" {
			continue
		}
		if err := p.waitDiskFree(ctx, svc, zone, last(d.Source), name); err != nil {
			return err
		}
	}
	return nil
}

// waitDiskFree waits until the disk is not in use by the instance any more.
func (p *Provider) waitDiskFree(ctx context.Context, svc *compute.Service, zone, disk, instance string) error {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		d, err := svc.Disks.Get(p.project, zone, disk).Fields("users").Context(ctx).Do()
		if err != nil {
			if isNotFound(err) {
				return nil
			}
			return p.fail(err, "read the volume "+disk)
		}
		used := false
		for _, u := range d.Users {
			used = used || last(u) == instance
		}
		if !used {
			return nil
		}
		if time.Now().After(deadline) {
			return &userError{msg: fmt.Sprintf("The volume %s is still attached to the deleted server %s after 3 minutes.", disk, instance)}
		}
		if err := sleep(ctx, p.poll); err != nil {
			return err
		}
	}
}
