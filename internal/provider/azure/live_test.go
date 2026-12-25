//go:build live

package azure

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/conformance"
	"github.com/AC40/salvo/internal/remote"
)

// readUserData prints the user data on a server as the agent reads it: from
// the metadata service, base64 decoded.
const readUserData = `curl -sf -H Metadata:true 'http://169.254.169.254/metadata/instance/compute/userData?api-version=2021-01-01&format=text' | base64 -d`

// liveProvider uses the subscription from AZURE_SUBSCRIPTION_ID and the
// login of the Azure CLI.
func liveProvider(t *testing.T) *Provider {
	t.Helper()
	sub := os.Getenv("AZURE_SUBSCRIPTION_ID")
	if sub == "" {
		t.Skip("set AZURE_SUBSCRIPTION_ID to run the live tests")
	}
	p, err := New(provider.Credentials{keySubscription: sub})
	if err != nil {
		t.Fatal(err)
	}
	p.SetProgress(func(msg string) { t.Log(msg) })
	return p
}

// liveLocation is the region of the live tests. It must have quota.
func liveLocation() string {
	if l := os.Getenv("AZURE_LOCATION"); l != "" {
		return l
	}
	return DefaultLocation
}

func TestLive(t *testing.T) {
	conformance.Run(t, liveProvider(t), conformance.Options{
		Location:     liveLocation(),
		Arch:         os.Getenv("AZURE_ARCH"),
		ReadUserData: readUserData,
	})
}

// TestReadOnlyLive runs the calls that make nothing, and prints how long
// they take. Run it with -run TestReadOnlyLive.
func TestReadOnlyLive(t *testing.T) {
	p := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	loc := liveLocation()

	start := time.Now()
	acc, err := p.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("check: %q in %s", acc.Name, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	locs, err := p.Locations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("locations: %d in %s, first %+v", len(locs), time.Since(start).Round(time.Millisecond), locs[:3])
	for _, l := range locs {
		if l.City == "" || len(l.Country) != 2 || l.Group == "" {
			t.Errorf("incomplete location: %+v", l)
		}
	}

	start = time.Now()
	offers, err := p.Offers(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	avail, spot := 0, 0
	families := map[string]int{}
	for _, o := range offers {
		families[o.Family]++
		if o.Available {
			avail++
		}
		if o.SpotHourly > 0 {
			spot++
		}
	}
	t.Logf("offers: %d (%d available, %d with a Spot price) in %s", len(offers), avail, spot, took.Round(time.Millisecond))
	t.Logf("families: %v", families)
	for i, o := range offers {
		if i < 12 {
			t.Logf("  %-22s %-5s %3d CPU %6.1f GB  %.4f  spot %.4f  available=%v", o.Type, o.Arch, o.CPUs, o.MemGB, o.Hourly, o.SpotHourly, o.Available)
		}
	}

	start = time.Now()
	if _, err := p.Offers(ctx, loc); err != nil {
		t.Fatal(err)
	}
	t.Logf("offers again: %s", time.Since(start).Round(time.Millisecond))

	start = time.Now()
	gb, err := p.VolumeMonthly(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("volume: %.4f USD per GB and month in %s", gb, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	ready, why, err := p.SelfDestructReady(ctx, loc)
	t.Logf("self-destruct ready: %v %q %v in %s", ready, why, err, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	inv, err := p.Inventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("inventory: %d servers, %d volumes, %d images in %s", len(inv.Servers), len(inv.Volumes), len(inv.Images), time.Since(start).Round(time.Millisecond))
}

// selfDestructRecipe is what the agent does to delete its own server, with
// plain HTTP calls: a token for the managed identity from the metadata
// service, the resource ID of the machine from the metadata service, and one
// DELETE to Azure Resource Manager. It prints the HTTP status of the DELETE.
// docs/notes/azure.md explains each call.
const selfDestructRecipe = `set -e
IMDS=http://169.254.169.254/metadata
TOKEN=$(curl -sf -H Metadata:true "$IMDS/identity/oauth2/token?api-version=2018-02-01&resource=https%3A%2F%2Fmanagement.azure.com%2F" | sed -E 's/.*"access_token":"([^"]+)".*/\1/')
ID=$(curl -sf -H Metadata:true "$IMDS/instance/compute/resourceId?api-version=2021-02-01&format=text")
curl -s -o /dev/null -w '%{http_code}' -X DELETE -H "Authorization: Bearer $TOKEN" "https://management.azure.com$ID?api-version=2024-07-01&forceDeletion=true"`

// TestSelfDestructLive makes a server with a volume through the provider,
// lets the server delete itself from the inside, and checks that the machine,
// its network interface, its public address and its system disk are gone and
// that the volume is free. Run it with -run TestSelfDestructLive.
func TestSelfDestructLive(t *testing.T) {
	p := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	loc := liveLocation()

	rnd := make([]byte, 3)
	_, _ = rand.Read(rnd)
	machine := "sd-" + hex.EncodeToString(rnd)
	server, volume := provider.ServerName(machine), provider.VolumeName(machine)
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	pub, err := remote.EnsureKey(keyPath, "salvo-selfdestruct-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer ccancel()
		if err := p.DeleteServer(cctx, server, loc); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		if err := p.DeleteVolume(cctx, volume, loc); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})

	if err := p.Prepare(ctx, loc); err != nil {
		t.Fatal(err)
	}
	ready, why, err := p.SelfDestructReady(ctx, loc)
	if err != nil || !ready {
		t.Fatalf("self-destruct is not ready: %s %v", why, err)
	}
	offers, err := p.Offers(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	var fit []provider.Offer
	for _, o := range offers {
		if o.Available && o.Arch == provider.ArchAMD64 && o.CPUs >= 2 && o.MemGB >= 3.5 {
			fit = append(fit, o)
		}
	}
	sort.Slice(fit, func(i, j int) bool { return fit[i].Hourly < fit[j].Hourly })
	if len(fit) == 0 {
		t.Fatal("no available offer")
	}
	vol, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: volume, Location: loc, SizeGB: 4, Machine: machine})
	if err != nil {
		t.Fatal(err)
	}
	var s *provider.Server
	for i, o := range fit {
		start := time.Now()
		s, err = p.CreateServer(ctx, provider.ServerSpec{
			Name: server, Machine: machine, Role: provider.RoleServer, Location: loc, Type: o.Type, Arch: o.Arch,
			VolumeID: vol.ID, AuthorizedKeys: []string{pub}, UserData: []byte(`{"name":"` + machine + `"}`), SelfDestruct: true,
		})
		if err == nil {
			t.Logf("created %s in %s", o.Type, time.Since(start).Round(time.Second))
			break
		}
		if !errors.Is(err, provider.ErrNoCapacity) || i >= 3 {
			t.Fatal(err)
		}
	}
	login := remote.Target{Host: s.PublicIP, User: s.SSHUser, KeyPath: keyPath}
	if err := login.WaitReady(ctx, 4*time.Minute); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	out, err := login.Output(ctx, selfDestructRecipe, remote.Opts{Root: true})
	if err != nil {
		t.Fatalf("the recipe failed: %v (output %q)", err, out)
	}
	if strings.TrimSpace(out) != "202" {
		t.Fatalf("the DELETE answered %q, want 202", out)
	}
	t.Logf("the server sent its own DELETE and Azure answered 202")

	gone := func() (string, error) {
		if _, err := p.GetServer(ctx, server, loc); !errors.Is(err, provider.ErrNotFound) {
			return "the machine", err
		}
		if _, err := p.nics.Get(ctx, GroupName, nicName(server), nil); !isNotFound(err) {
			return "the network interface", err
		}
		if _, err := p.ips.Get(ctx, GroupName, ipName(server), nil); !isNotFound(err) {
			return "the public address", err
		}
		if _, err := p.disks.Get(ctx, GroupName, osDiskName(server), nil); !isNotFound(err) {
			return "the system disk", err
		}
		v, err := p.GetVolume(ctx, volume, loc)
		if err != nil {
			return "the volume", err
		}
		if v.Attached != "" {
			return "the volume (still attached)", nil
		}
		return "", nil
	}
	for {
		left, err := gone()
		if left == "" {
			break
		}
		if time.Since(start) > 5*time.Minute {
			t.Fatalf("after 5 minutes %s is still there (%v)", left, err)
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("machine, network interface, public address and system disk are gone and the volume is free, %s after the DELETE", time.Since(start).Round(time.Second))
}
