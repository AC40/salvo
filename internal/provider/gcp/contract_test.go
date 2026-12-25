package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
)

// TestContract drives the provider through the steps of conformance.Run, in
// the same order and with the same checks, against the fake cloud. The steps
// of conformance.Run that need SSH (the login, the marker file, the block
// device, the user data on the server) are checked here on the request that
// the provider sent.
func TestContract(t *testing.T) {
	f := newFake(t)
	var p provider.Provider = f.provider()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	const (
		location = "europe-west4-a"
		arch     = provider.ArchAMD64
		machine  = "conf-abc123"
		pub      = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeFakeFakeFakeFakeFakeFakeFakeFakeFakeFake salvo-conformance"
	)
	builder := provider.BuilderName(arch) + "-abc123"
	server := provider.ServerName(machine)
	volume := provider.VolumeName(machine)
	userData, _ := json.Marshal(map[string]any{"name": machine, "role": "server", "marker": "abc123"})

	step := func(name string, fn func() error) {
		t.Helper()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	step("check", func() error {
		acc, err := p.Check(ctx)
		if err != nil {
			return err
		}
		if acc.ID != fakeProject {
			return fmt.Errorf("Account.ID is %q", acc.ID)
		}
		return nil
	})

	step("locations", func() error {
		locs, err := p.Locations(ctx)
		if err != nil {
			return err
		}
		for _, l := range locs {
			if l.ID == location {
				return nil
			}
		}
		return fmt.Errorf("location %s is not in the list of %d", location, len(locs))
	})

	var offers []provider.Offer
	var offer provider.Offer
	step("offers", func() error {
		all, err := p.Offers(ctx, location)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return errors.New("no offers")
		}
		for _, of := range all {
			if of.Type == "" || of.CPUs <= 0 || of.MemGB <= 0 || of.Currency == "" {
				return fmt.Errorf("incomplete offer: %+v", of)
			}
			if of.Arch != provider.ArchAMD64 && of.Arch != provider.ArchARM64 {
				return fmt.Errorf("offer %s has arch %q", of.Type, of.Arch)
			}
			if of.Available && of.Hourly <= 0 {
				return fmt.Errorf("offer %s is available but has no price", of.Type)
			}
			if of.Available && of.Arch == arch && of.GPU == "" && of.MemGB >= 3.5 && of.CPUs >= 2 {
				offers = append(offers, of)
			}
		}
		if len(offers) == 0 {
			return errors.New("no available offer with 2 CPUs and 4 GB")
		}
		sort.Slice(offers, func(i, j int) bool { return offers[i].Hourly < offers[j].Hourly })
		if offers[0].Type != "e2-medium" {
			return fmt.Errorf("the cheapest offer is %s, want e2-medium", offers[0].Type)
		}
		return nil
	})

	step("volume price", func() error {
		price, err := p.VolumeMonthly(ctx, location)
		if err != nil {
			return err
		}
		if price <= 0 || price > 1 {
			return fmt.Errorf("price per GB and month is %v", price)
		}
		return nil
	})

	step("prepare", func() error { return p.Prepare(ctx, location) })
	step("prepare again", func() error { return p.Prepare(ctx, location) })
	if n := len(f.calls("POST", "/global/firewalls")); n != 1 {
		t.Fatalf("two Prepare calls made the firewall rule %d times, want 1", n)
	}

	step("get missing server", func() error {
		_, err := p.GetServer(ctx, server, location)
		if !errors.Is(err, provider.ErrNotFound) {
			return fmt.Errorf("want ErrNotFound, got %v", err)
		}
		return nil
	})
	step("delete missing server", func() error { return p.DeleteServer(ctx, server, location) })
	step("get missing volume", func() error {
		_, err := p.GetVolume(ctx, volume, location)
		if !errors.Is(err, provider.ErrNotFound) {
			return fmt.Errorf("want ErrNotFound, got %v", err)
		}
		return nil
	})

	create := func(spec provider.ServerSpec) (*provider.Server, error) {
		var lastErr error
		for i, of := range offers {
			if i >= 4 {
				break
			}
			spec.Type = of.Type
			s, err := p.CreateServer(ctx, spec)
			if err == nil {
				offer = of
				return s, nil
			}
			lastErr = err
			if !errors.Is(err, provider.ErrNoCapacity) {
				return nil, err
			}
		}
		return nil, lastErr
	}

	// The builder, the image.
	var img *provider.Image
	step("create builder (stock image)", func() error {
		b, err := create(provider.ServerSpec{
			Name: builder, Role: provider.RoleBuilder, Location: location, Arch: arch,
			AuthorizedKeys: []string{pub}, UserData: []byte(`{"role":"builder"}`),
		})
		if err != nil {
			return err
		}
		if b.PublicIP == "" || b.SSHUser == "" || b.ID == "" {
			return fmt.Errorf("incomplete server: %+v", b)
		}
		in := f.lastInsert()
		if got := in.Disks[0].InitializeParams.SourceImage; got != "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64" {
			return fmt.Errorf("stock image is %q", got)
		}
		return nil
	})
	if prep := p.CapturePrep(); prep != "" {
		t.Fatalf("CapturePrep is %q, want empty", prep)
	}
	step("capture before stop fails", func() error {
		if _, err := p.CaptureImage(ctx, builder, location, provider.ImageSpec{Name: "salvo-image-amd64-early", Arch: arch, Recipe: "conformance"}); err == nil {
			return errors.New("want an error for a running server, got none")
		}
		return nil
	})
	step("stop builder", func() error {
		if err := p.StopServer(ctx, builder, location); err != nil {
			return err
		}
		s, err := p.GetServer(ctx, builder, location)
		if err != nil {
			return err
		}
		if s.Status != provider.ServerStopped {
			return fmt.Errorf("status after stop is %s", s.Status)
		}
		// A second stop is safe.
		return p.StopServer(ctx, builder, location)
	})
	step("capture image", func() error {
		var err error
		img, err = p.CaptureImage(ctx, builder, location, provider.ImageSpec{
			Name: provider.ImageName(arch, "conf-abc123"), Arch: arch, Recipe: "conformance",
		})
		if err != nil {
			return err
		}
		if img.ID == "" || img.Arch != arch || img.Recipe != "conformance" {
			return fmt.Errorf("incomplete image: %+v", img)
		}
		if img.Location != "" {
			return fmt.Errorf("a custom image is global, Location is %q", img.Location)
		}
		if img.Created.IsZero() || img.SizeGB <= 0 {
			return fmt.Errorf("image has no time or size: %+v", img)
		}
		return nil
	})
	step("delete builder", func() error { return p.DeleteServer(ctx, builder, location) })
	step("list images", func() error {
		imgs, err := p.Images(ctx, location)
		if err != nil {
			return err
		}
		for _, i := range imgs {
			if i.ID == img.ID {
				if i.Recipe != "conformance" || i.Arch != arch {
					return fmt.Errorf("listed image lost its labels: %+v", i)
				}
				return nil
			}
		}
		return fmt.Errorf("image %s is not in the list of %d", img.ID, len(imgs))
	})

	// The volume.
	var vol *provider.Volume
	step("create volume", func() error {
		v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: volume, Location: location, SizeGB: 10, Machine: machine})
		if err != nil {
			return err
		}
		if !created {
			return errors.New("EnsureVolume did not report that it made the volume")
		}
		if v.ID == "" || v.SizeGB != 10 || v.Machine != machine {
			return fmt.Errorf("incomplete volume: %+v", v)
		}
		if v.Attached != "" {
			return fmt.Errorf("a new volume is attached to %q", v.Attached)
		}
		vol = v
		return nil
	})
	step("ensure volume again", func() error {
		// A second call with another size must not change the volume.
		v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: volume, Location: location, SizeGB: 99, Machine: machine})
		if err != nil {
			return err
		}
		if created || v.ID != vol.ID || v.SizeGB != 10 {
			return fmt.Errorf("second call: created=%v id=%s size=%d, first id=%s", created, v.ID, v.SizeGB, vol.ID)
		}
		return nil
	})

	// The server.
	var s *provider.Server
	step("create server with volume", func() error {
		var err error
		s, err = create(provider.ServerSpec{
			Name: server, Machine: machine, Role: provider.RoleServer, Location: location, Arch: arch,
			Image: img, VolumeID: vol.ID, AuthorizedKeys: []string{pub}, UserData: userData, SelfDestruct: true,
		})
		if err != nil {
			return err
		}
		if s.Machine != machine || s.Role != provider.RoleServer || s.Type != offer.Type {
			return fmt.Errorf("server lost its identity: %+v", s)
		}
		if s.SSHUser != "salvoadmin" || s.Arch != arch || s.Location != location {
			return fmt.Errorf("server has wrong user, arch or location: %+v", s)
		}
		return nil
	})
	inserts := len(f.calls("POST", "/zones/"+location+"/instances"))
	step("create same server again", func() error {
		_, err := p.CreateServer(ctx, provider.ServerSpec{
			Name: server, Machine: machine, Role: provider.RoleServer, Location: location, Arch: arch,
			Type: offer.Type, Image: img, AuthorizedKeys: []string{pub}, UserData: userData,
		})
		if err == nil {
			return errors.New("want an error, got none")
		}
		if errors.Is(err, provider.ErrNoCapacity) {
			return fmt.Errorf("a double name must not look like missing capacity: %v", err)
		}
		return nil
	})
	if n := len(f.calls("/zones/" + location + "/instances/" + server)); n == 0 {
		t.Fatal("the provider never read the server")
	}
	if got := len(f.instances[location]); got != 1 {
		t.Fatalf("%d instances after the double create, want 1", got)
	}
	_ = inserts
	step("get server", func() error {
		g, err := p.GetServer(ctx, server, location)
		if err != nil {
			return err
		}
		if g.ID != s.ID || g.PublicIP != s.PublicIP || g.Status != provider.ServerRunning {
			return fmt.Errorf("got %+v, created %+v", g, s)
		}
		if g.Created.IsZero() || time.Since(g.Created) > 20*time.Minute {
			return fmt.Errorf("Created is %v", g.Created)
		}
		return nil
	})
	step("server runs the image", func() error {
		in := f.lastInsert()
		want := "projects/" + fakeProject + "/global/images/" + img.ID
		if got := in.Disks[0].InitializeParams.SourceImage; got != want {
			return fmt.Errorf("boot disk comes from %q, want %q", got, want)
		}
		return nil
	})
	step("volume is attached and empty", func() error {
		v, err := p.GetVolume(ctx, volume, location)
		if err != nil {
			return err
		}
		if v.Attached != s.ID {
			return fmt.Errorf("Volume.Attached is %q while the server %q runs", v.Attached, s.ID)
		}
		if len(v.DeviceHints) == 0 || v.DeviceHints[0] != "/dev/disk/by-id/google-salvo-home" {
			return fmt.Errorf("DeviceHints are %v", v.DeviceHints)
		}
		// The device name on the instance is what makes the first hint true.
		in := f.lastInsert()
		if len(in.Disks) != 2 || in.Disks[1].DeviceName != "salvo-home" {
			return fmt.Errorf("the volume is not attached as salvo-home: %+v", in.Disks)
		}
		return nil
	})
	step("user data passes through", func() error {
		in := f.lastInsert()
		for _, it := range in.Metadata.Items {
			if it.Key == "salvo-config" {
				if *it.Value != string(userData) {
					return fmt.Errorf("server sees %q, sent %q", *it.Value, userData)
				}
				return nil
			}
		}
		return errors.New("no metadata key salvo-config")
	})
	step("inventory shows all", func() error {
		inv, err := p.Inventory(ctx)
		if err != nil {
			return err
		}
		var haveS, haveV, haveI bool
		for _, x := range inv.Servers {
			haveS = haveS || (x.Name == server && x.Machine == machine)
		}
		for _, x := range inv.Volumes {
			haveV = haveV || (x.Name == volume && x.Machine == machine)
		}
		for _, x := range inv.Images {
			haveI = haveI || x.ID == img.ID
		}
		if !haveS || !haveV || !haveI {
			return fmt.Errorf("server=%v volume=%v image=%v", haveS, haveV, haveI)
		}
		if len(inv.Volumes) != 1 {
			return fmt.Errorf("the boot disk must not be listed as a volume: %+v", inv.Volumes)
		}
		return nil
	})
	step("delete attached volume fails", func() error {
		if err := p.DeleteVolume(ctx, volume, location); err == nil {
			return errors.New("want an error for an attached volume, got none")
		}
		return nil
	})
	step("delete server", func() error { return p.DeleteServer(ctx, server, location) })
	step("volume is free", func() error {
		v, err := p.GetVolume(ctx, volume, location)
		if err != nil {
			return err
		}
		if v.Attached != "" {
			return fmt.Errorf("volume is still attached to %s after DeleteServer returned", v.Attached)
		}
		return nil
	})
	if _, ok := f.disks[location][server]; ok {
		t.Fatal("the boot disk is still there after the server was deleted")
	}
	step("grow volume", func() error {
		if err := p.ResizeVolume(ctx, volume, location, 11); err != nil {
			return err
		}
		v, err := p.GetVolume(ctx, volume, location)
		if err != nil {
			return err
		}
		if v.SizeGB != 11 {
			return fmt.Errorf("size is %d GB after the resize to 11", v.SizeGB)
		}
		// The same size again is fine, a smaller one is an error.
		if err := p.ResizeVolume(ctx, volume, location, 11); err != nil {
			return fmt.Errorf("resize to the same size: %w", err)
		}
		if err := p.ResizeVolume(ctx, volume, location, 5); err == nil {
			return errors.New("want an error for a smaller size, got none")
		}
		return nil
	})
	step("delete image", func() error {
		if err := p.DeleteImage(ctx, img.ID); err != nil {
			return err
		}
		return p.DeleteImage(ctx, img.ID) // again, for a missing image
	})
	step("delete volume", func() error { return p.DeleteVolume(ctx, volume, location) })
	step("delete volume again", func() error { return p.DeleteVolume(ctx, volume, location) })

	// The cleanup checks of conformance.Run.
	step("nothing is left", func() error {
		inv, err := p.Inventory(ctx)
		if err != nil {
			return err
		}
		if len(inv.Servers)+len(inv.Volumes)+len(inv.Images) != 0 {
			return fmt.Errorf("left over: %+v", inv)
		}
		if n := len(f.disks[location]); n != 0 {
			return fmt.Errorf("%d disks are left in the fake", n)
		}
		return nil
	})

	if secrets, err := p.SelfDestructSecrets(ctx); err != nil || secrets != nil {
		t.Fatalf("SelfDestructSecrets = %v, %v; want nil, nil", secrets, err)
	}
	if p.Kind() != provider.GCP {
		t.Fatalf("Kind is %s", p.Kind())
	}
}
