// Package conformance is the live test that every real provider must pass. It
// makes real resources that cost a few cents and deletes all of them again.
//
// A provider package calls Run from a test that has the build tag "live":
//
//	//go:build live
//	func TestLive(t *testing.T) { conformance.Run(t, newProviderFromEnv(t), conformance.Options{Location: "hel1"}) }
//
// Run it with: go test -tags live -run TestLive -timeout 40m -v ./internal/provider/<kind>/
//
// The test uses the machine name "conf-<random>", so it cannot collide with a
// machine of a user, and it deletes only what it made.
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
)

// Options tune the run.
type Options struct {
	// Location to test in. Required.
	Location string
	// Arch defaults to amd64.
	Arch string
	// SkipImage skips the capture of an image (the slowest part).
	SkipImage bool
	// ReadUserData is a shell command that prints the user data on a server,
	// as the agent reads it from the metadata service. When set, the test
	// checks that the provider passes user data through unchanged.
	ReadUserData string
}

// Run exercises the whole Provider contract.
func Run(t *testing.T, p provider.Provider, o Options) {
	t.Helper()
	if o.Location == "" {
		t.Fatal("conformance: Location is required")
	}
	if o.Arch == "" {
		o.Arch = provider.ArchAMD64
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()

	rnd := make([]byte, 3)
	_, _ = rand.Read(rnd)
	machine := "conf-" + hex.EncodeToString(rnd)
	builder := provider.BuilderName(o.Arch) + "-" + hex.EncodeToString(rnd)
	server := provider.ServerName(machine)
	volume := provider.VolumeName(machine)
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	pub, err := remote.EnsureKey(keyPath, "salvo-conformance")
	if err != nil {
		t.Fatal(err)
	}
	userData, _ := json.Marshal(map[string]any{"name": machine, "role": "server", "marker": hex.EncodeToString(rnd)})

	var imageID string
	// Clean up whatever happens. Each step is safe when the resource is gone.
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer ccancel()
		for _, name := range []string{builder, server} {
			if err := p.DeleteServer(cctx, name, o.Location); err != nil {
				t.Errorf("cleanup: delete server %s: %v", name, err)
			}
		}
		if imageID != "" {
			if err := p.DeleteImage(cctx, imageID); err != nil {
				t.Errorf("cleanup: delete image %s: %v", imageID, err)
			}
		}
		if err := p.DeleteVolume(cctx, volume, o.Location); err != nil {
			t.Errorf("cleanup: delete volume %s: %v", volume, err)
		}
		inv, err := p.Inventory(cctx)
		if err != nil {
			t.Errorf("cleanup: inventory: %v", err)
			return
		}
		for _, s := range inv.Servers {
			if s.Name == builder || s.Name == server {
				t.Errorf("cleanup: server %s is still there", s.Name)
			}
		}
		for _, v := range inv.Volumes {
			if v.Name == volume {
				t.Errorf("cleanup: volume %s is still there", v.Name)
			}
		}
	})

	step := func(name string, fn func() error) {
		t.Helper()
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Logf("ok  %-28s %s", name, time.Since(start).Round(time.Second))
	}

	step("check", func() error {
		acc, err := p.Check(ctx)
		if err != nil {
			return err
		}
		if acc.ID == "" {
			return errors.New("Account.ID is empty")
		}
		return nil
	})

	step("locations", func() error {
		locs, err := p.Locations(ctx)
		if err != nil {
			return err
		}
		for _, l := range locs {
			if l.ID == o.Location {
				return nil
			}
		}
		return fmt.Errorf("location %s is not in the list of %d", o.Location, len(locs))
	})

	var offer provider.Offer
	var offers []provider.Offer
	step("offers", func() error {
		all, err := p.Offers(ctx, o.Location)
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
			if of.Available && of.Arch == o.Arch && of.GPU == "" && of.MemGB >= 3.5 && of.CPUs >= 2 {
				offers = append(offers, of)
			}
		}
		if len(offers) == 0 {
			return errors.New("no available offer with 2 CPUs and 4 GB")
		}
		sort.Slice(offers, func(i, j int) bool { return offers[i].Hourly < offers[j].Hourly })
		t.Logf("    %d offers, %d fit; cheapest: %s (%d CPU, %.0f GB) at %.4f %s per hour",
			len(all), len(offers), offers[0].Type, offers[0].CPUs, offers[0].MemGB, offers[0].Hourly, offers[0].Currency)
		return nil
	})

	step("volume price", func() error {
		price, err := p.VolumeMonthly(ctx, o.Location)
		if err != nil {
			return err
		}
		if price <= 0 || price > 1 {
			return fmt.Errorf("price per GB and month is %v", price)
		}
		return nil
	})

	step("prepare", func() error { return p.Prepare(ctx, o.Location) })
	step("prepare again", func() error { return p.Prepare(ctx, o.Location) })

	step("get missing server", func() error {
		_, err := p.GetServer(ctx, server, o.Location)
		if !errors.Is(err, provider.ErrNotFound) {
			return fmt.Errorf("want ErrNotFound, got %v", err)
		}
		return nil
	})
	step("delete missing server", func() error { return p.DeleteServer(ctx, server, o.Location) })
	step("get missing volume", func() error {
		_, err := p.GetVolume(ctx, volume, o.Location)
		if !errors.Is(err, provider.ErrNotFound) {
			return fmt.Errorf("want ErrNotFound, got %v", err)
		}
		return nil
	})

	// create tries the offers from the cheapest up until one has stock.
	create := func(spec provider.ServerSpec) (*provider.Server, error) {
		var last error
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
			last = err
			if !errors.Is(err, provider.ErrNoCapacity) {
				return nil, err
			}
			t.Logf("    %s has no capacity, trying the next type", of.Type)
		}
		return nil, last
	}
	login := func(s *provider.Server) remote.Target {
		return remote.Target{Host: s.PublicIP, User: s.SSHUser, KeyPath: keyPath}
	}

	var img *provider.Image
	if !o.SkipImage {
		var b *provider.Server
		step("create builder (stock image)", func() error {
			var err error
			b, err = create(provider.ServerSpec{
				Name: builder, Role: provider.RoleBuilder, Location: o.Location, Arch: o.Arch,
				AuthorizedKeys: []string{pub}, UserData: []byte(`{"role":"builder"}`),
			})
			if err != nil {
				return err
			}
			if b.PublicIP == "" || b.SSHUser == "" || b.ID == "" {
				return fmt.Errorf("incomplete server: %+v", b)
			}
			return nil
		})
		step("ssh to builder", func() error { return login(b).WaitReady(ctx, 4*time.Minute) })
		step("mark builder", func() error {
			if err := login(b).Run(ctx, "cloud-init status --wait >/dev/null 2>&1 || true; echo baked > /etc/salvo-conformance; sync", remote.Opts{Root: true}); err != nil {
				return err
			}
			if prep := p.CapturePrep(); prep != "" {
				// The prep may cut the connection, so its failure is not fatal.
				if err := login(b).Run(ctx, prep, remote.Opts{Root: true}); err != nil {
					t.Logf("    capture prep ended with: %v", err)
				}
			}
			return nil
		})
		step("stop builder", func() error { return p.StopServer(ctx, builder, o.Location) })
		step("capture image", func() error {
			var err error
			img, err = p.CaptureImage(ctx, builder, o.Location, provider.ImageSpec{
				Name: provider.ImageName(o.Arch, "conf-"+hex.EncodeToString(rnd)), Arch: o.Arch, Recipe: "conformance",
			})
			if err != nil {
				return err
			}
			imageID = img.ID
			if img.ID == "" || img.Arch != o.Arch || img.Recipe != "conformance" {
				return fmt.Errorf("incomplete image: %+v", img)
			}
			return nil
		})
		step("delete builder", func() error { return p.DeleteServer(ctx, builder, o.Location) })
		step("list images", func() error {
			imgs, err := p.Images(ctx, o.Location)
			if err != nil {
				return err
			}
			for _, i := range imgs {
				if i.ID == img.ID {
					if i.Recipe != "conformance" || i.Arch != o.Arch {
						return fmt.Errorf("listed image lost its labels: %+v", i)
					}
					return nil
				}
			}
			return fmt.Errorf("image %s is not in the list of %d", img.ID, len(imgs))
		})
	}

	var vol *provider.Volume
	step("create volume", func() error {
		v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: volume, Location: o.Location, SizeGB: 10, Machine: machine})
		if err != nil {
			return err
		}
		if !created {
			return errors.New("EnsureVolume did not report that it made the volume")
		}
		if v.ID == "" || v.SizeGB != 10 || v.Machine != machine {
			return fmt.Errorf("incomplete volume: %+v", v)
		}
		vol = v
		return nil
	})
	step("ensure volume again", func() error {
		v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: volume, Location: o.Location, SizeGB: 10, Machine: machine})
		if err != nil {
			return err
		}
		if created || v.ID != vol.ID {
			return fmt.Errorf("second call: created=%v id=%s, first id=%s", created, v.ID, vol.ID)
		}
		return nil
	})

	var s *provider.Server
	step("create server with volume", func() error {
		var err error
		s, err = create(provider.ServerSpec{
			Name: server, Machine: machine, Role: provider.RoleServer, Location: o.Location, Arch: o.Arch,
			Image: img, VolumeID: vol.ID, AuthorizedKeys: []string{pub}, UserData: userData, SelfDestruct: true,
		})
		if err != nil {
			return err
		}
		if s.Machine != machine || s.Role != provider.RoleServer || s.Type != offer.Type {
			return fmt.Errorf("server lost its identity: %+v", s)
		}
		return nil
	})
	step("create same server again", func() error {
		// A second create for a name that exists must fail and must not make
		// a second server.
		if _, err := p.CreateServer(ctx, provider.ServerSpec{
			Name: server, Machine: machine, Role: provider.RoleServer, Location: o.Location, Arch: o.Arch,
			Type: offer.Type, Image: img, AuthorizedKeys: []string{pub}, UserData: userData,
		}); err == nil {
			return errors.New("want an error, got none")
		}
		return nil
	})
	step("get server", func() error {
		g, err := p.GetServer(ctx, server, o.Location)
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
	step("ssh to server", func() error { return login(s).WaitReady(ctx, 4*time.Minute) })
	if img != nil {
		step("server runs the image", func() error {
			out, err := login(s).Output(ctx, "cat /etc/salvo-conformance", remote.Opts{Root: true})
			if err != nil {
				return err
			}
			if strings.TrimSpace(out) != "baked" {
				return fmt.Errorf("marker file holds %q", out)
			}
			return nil
		})
	}
	step("volume is attached and empty", func() error {
		v, err := p.GetVolume(ctx, volume, o.Location)
		if err != nil {
			return err
		}
		if v.Attached == "" {
			return errors.New("Volume.Attached is empty while the server runs")
		}
		if len(v.DeviceHints) == 0 {
			return errors.New("Volume.DeviceHints is empty")
		}
		// One of the hints must be a block device of the right size with no file system.
		script := `for d in ` + strings.Join(quoteAll(v.DeviceHints), " ") + `; do
  for i in 1 2 3 4 5 6 7 8 9 10; do [ -b "$d" ] && break; sleep 2; done
  if [ -b "$d" ]; then
    size=$(blockdev --getsize64 "$d"); fs=$(blkid -o value -s TYPE "$d" || true)
    echo "$d $size fs=$fs"; exit 0
  fi
done
echo "none of the hints is a block device"; ls -l /dev/disk/by-id/ 2>/dev/null; lsblk; exit 1`
		out, err := login(s).Output(ctx, script, remote.Opts{Root: true})
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		t.Logf("    %s", strings.TrimSpace(out))
		if !strings.Contains(out, fmt.Sprint(int64(10)<<30)) {
			return fmt.Errorf("device is not 10 GiB: %s", out)
		}
		if !strings.HasSuffix(strings.TrimSpace(out), "fs=") {
			return fmt.Errorf("a new volume must have no file system: %s", out)
		}
		return nil
	})
	if o.ReadUserData != "" {
		step("user data passes through", func() error {
			out, err := login(s).Output(ctx, o.ReadUserData, remote.Opts{Root: true})
			if err != nil {
				return err
			}
			if strings.TrimSpace(out) != string(userData) {
				return fmt.Errorf("server sees %q, sent %q", strings.TrimSpace(out), userData)
			}
			return nil
		})
	}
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
			haveI = haveI || (img != nil && x.ID == img.ID)
		}
		if !haveS || !haveV || (img != nil && !haveI) {
			return fmt.Errorf("server=%v volume=%v image=%v", haveS, haveV, haveI)
		}
		return nil
	})
	step("delete server", func() error { return p.DeleteServer(ctx, server, o.Location) })
	step("volume is free", func() error {
		v, err := p.GetVolume(ctx, volume, o.Location)
		if err != nil {
			return err
		}
		if v.Attached != "" {
			return fmt.Errorf("volume is still attached to %s after DeleteServer returned", v.Attached)
		}
		return nil
	})
	step("grow volume", func() error {
		if err := p.ResizeVolume(ctx, volume, o.Location, 11); err != nil {
			return err
		}
		v, err := p.GetVolume(ctx, volume, o.Location)
		if err != nil {
			return err
		}
		if v.SizeGB != 11 {
			return fmt.Errorf("size is %d GB after the resize to 11", v.SizeGB)
		}
		return nil
	})
	if img != nil {
		step("delete image", func() error {
			err := p.DeleteImage(ctx, img.ID)
			if err == nil {
				imageID = ""
			}
			return err
		})
	}
	step("delete volume", func() error { return p.DeleteVolume(ctx, volume, o.Location) })
	step("delete volume again", func() error { return p.DeleteVolume(ctx, volume, o.Location) })
}

func quoteAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = remote.Quote(s)
	}
	return out
}
