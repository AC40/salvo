//go:build live

package hetzner

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/conformance"
)

// TestLive runs the conformance test against a real Hetzner project. It
// makes real servers, a volume and a snapshot, costs a few cents, and deletes
// all of them again.
//
//	HCLOUD_TOKEN=... go test -tags live -run TestLive -timeout 40m -v ./internal/provider/hetzner/
func TestLive(t *testing.T) {
	token := strings.TrimSpace(os.Getenv("HCLOUD_TOKEN"))
	if token == "" {
		t.Fatal("HCLOUD_TOKEN is not set. Set it to a Hetzner API token with Read & Write permission.")
	}
	p, err := New(provider.Credentials{credToken: token})
	if err != nil {
		t.Fatal(err)
	}

	// The project can hold things that Salvo did not make. The test proves
	// that they are the same after the run as before it.
	before, err := foreign(p)
	if err != nil {
		t.Fatalf("list what is in the project: %v", err)
	}
	start := time.Now().Add(-time.Minute)
	t.Cleanup(func() {
		removeTestKeys(t, p, start)
		after, err := foreign(p)
		if err != nil {
			t.Errorf("list what is in the project: %v", err)
			return
		}
		if strings.Join(before, "\n") != strings.Join(after, "\n") {
			t.Errorf("resources that Salvo did not make changed.\nbefore:\n  %s\nafter:\n  %s",
				strings.Join(before, "\n  "), strings.Join(after, "\n  "))
		} else {
			t.Logf("ok  %d resources that Salvo did not make are unchanged", len(after))
		}
	})

	conformance.Run(t, p, conformance.Options{
		Location:     "hel1",
		ReadUserData: "curl -fsS http://169.254.169.254/hetzner/v1/userdata",
	})
}

// foreign describes every resource in the project that does not carry the
// label managed-by=salvo: one line per resource, with all that Salvo could
// change by mistake.
func foreign(p *Provider) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var out []string

	servers, err := p.c.Server.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range servers {
		if !provider.IsManaged(s.Labels) {
			var vols []int64
			for _, v := range s.Volumes {
				vols = append(vols, v.ID)
			}
			out = append(out, fmt.Sprintf("server %d %s labels=%v volumes=%v", s.ID, s.Name, s.Labels, vols))
		}
	}
	volumes, err := p.c.Volume.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range volumes {
		if !provider.IsManaged(v.Labels) {
			var server int64
			if v.Server != nil {
				server = v.Server.ID
			}
			out = append(out, fmt.Sprintf("volume %d %s labels=%v size=%d server=%d protected=%v", v.ID, v.Name, v.Labels, v.Size, server, v.Protection.Delete))
		}
	}
	images, err := p.c.Image.AllWithOpts(ctx, hcloud.ImageListOpts{Type: []hcloud.ImageType{hcloud.ImageTypeSnapshot, hcloud.ImageTypeBackup}})
	if err != nil {
		return nil, err
	}
	for _, i := range images {
		if !provider.IsManaged(i.Labels) {
			out = append(out, fmt.Sprintf("image %d %q labels=%v", i.ID, i.Description, i.Labels))
		}
	}
	firewalls, err := p.c.Firewall.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range firewalls {
		if !provider.IsManaged(f.Labels) {
			out = append(out, fmt.Sprintf("firewall %d %s labels=%v rules=%q applied=%d", f.ID, f.Name, f.Labels, ruleSet(f.Rules), len(f.AppliedTo)))
		}
	}
	keys, err := p.c.SSHKey.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if !provider.IsManaged(k.Labels) {
			out = append(out, fmt.Sprintf("ssh key %d %s labels=%v %s", k.ID, k.Name, k.Labels, k.Fingerprint))
		}
	}
	sort.Strings(out)
	return out, nil
}

// removeTestKeys deletes the SSH key objects that this run stored. The
// conformance test makes a new key pair each time, and the Provider contract
// has no call that removes a key object. Only a key that Salvo made (label
// and name), that has the comment of the conformance test, and that is not
// older than this run is deleted.
func removeTestKeys(t *testing.T, p *Provider, start time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	keys, err := p.c.SSHKey.AllWithOpts(ctx, hcloud.SSHKeyListOpts{ListOpts: hcloud.ListOpts{LabelSelector: managedSelector}})
	if err != nil {
		t.Errorf("cleanup: list the SSH keys: %v", err)
		return
	}
	for _, k := range keys {
		if !owned(k.Name, k.Labels) || !strings.HasSuffix(strings.TrimSpace(k.PublicKey), " salvo-conformance") || k.Created.Before(start) {
			continue
		}
		if _, err := p.c.SSHKey.Delete(ctx, k); err != nil {
			t.Errorf("cleanup: delete the SSH key %s: %v", k.Name, err)
		}
	}
}
