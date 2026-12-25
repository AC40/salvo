package hetzner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"golang.org/x/crypto/ssh"

	"github.com/AC40/salvo/internal/provider"
)

var ctx = context.Background()

// newKey makes a public key line in authorized_keys format.
func newKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment
}

func fingerprintOf(t *testing.T, line string) string {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatalf("the provider sent a public key that does not parse: %v", err)
	}
	return ssh.FingerprintLegacyMD5(pub)
}

func salvoLabels(machine, role string) map[string]string { return provider.Labels(machine, role) }

// addServer puts a server into the fake project, as if somebody made it before.
func (f *fakeAPI) addServer(name string, labels map[string]string, volumes ...int64) *schema.Server {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &schema.Server{ID: f.id(), Name: name, Status: "running", Labels: labels, Created: time.Now(), Volumes: volumes,
		Location: schema.Location{Name: "hel1"}, ServerType: f.types[0]}
	s.PublicNet.IPv4.IP = "203.0.113.20"
	f.servers[s.ID] = s
	for _, vid := range volumes {
		f.volumes[vid].Server = hcloud.Ptr(s.ID)
	}
	return s
}

func (f *fakeAPI) addVolume(name string, labels map[string]string, protected bool) *schema.Volume {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := &schema.Volume{ID: f.id(), Name: name, Size: 10, Status: "available", Labels: labels, Created: time.Now(),
		Location: schema.Location{Name: "hel1"}, Protection: schema.VolumeProtection{Delete: protected}}
	f.volumes[v.ID] = v
	return v
}

func (f *fakeAPI) addSnapshot(description string, labels map[string]string) *schema.Image {
	f.mu.Lock()
	defer f.mu.Unlock()
	img := &schema.Image{ID: f.id(), Type: "snapshot", Status: "available", Description: description, Labels: labels,
		Architecture: "x86", Created: hcloud.Ptr(time.Now())}
	f.images[img.ID] = img
	return img
}

func wantWrites(t *testing.T, f *fakeAPI, want ...string) {
	t.Helper()
	got := f.writes()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests that change something:\n got  %v\n want %v", got, want)
	}
}

func TestDescriptor(t *testing.T) {
	d, err := provider.Describe(provider.Hetzner)
	if err != nil {
		t.Fatalf("the package did not register itself: %v", err)
	}
	if d.Title != "Hetzner Cloud" || d.DefaultLocation != "hel1" || d.Currency != "EUR" || d.SetupURL != "https://console.hetzner.cloud/" {
		t.Errorf("descriptor: %+v", d)
	}
	if want := (provider.Billing{Unit: provider.BillHour, MinSeconds: 3600, StoppedIsBilled: true}); d.Billing != want {
		t.Errorf("billing: %+v", d.Billing)
	}
	if len(d.Fields) != 1 || d.Fields[0].Key != "token" || !d.Fields[0].Secret {
		t.Errorf("fields: %+v", d.Fields)
	}
	if _, err := d.New(provider.Credentials{}); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("New without a token: want ErrUnauthorized, got %v", err)
	}
	p, err := d.New(provider.Credentials{"token": " abc\n"})
	if err != nil || p.Kind() != provider.Hetzner {
		t.Fatalf("New: %v", err)
	}
	secrets, _ := p.SelfDestructSecrets(ctx)
	if !reflect.DeepEqual(secrets, map[string]string{"token": "abc"}) {
		t.Errorf("SelfDestructSecrets: %v", secrets)
	}
	if p.CapturePrep() != "" {
		t.Errorf("CapturePrep: %q", p.CapturePrep())
	}
}

func TestDetect(t *testing.T) {
	home := t.TempDir()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if _, _, ok := detect(env(nil), home); ok {
		t.Error("found credentials on an empty computer")
	}

	creds, src, ok := detect(env(map[string]string{"HCLOUD_TOKEN": "from-env"}), home)
	if !ok || creds["token"] != "from-env" || src != "the environment variable HCLOUD_TOKEN" {
		t.Errorf("env: %v %q %v", creds, src, ok)
	}

	dir := filepath.Join(home, ".config", "hcloud")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "active_context = \"work\"\n\n[[contexts]]\n  name = \"old\"\n  token = \"old-token\"\n\n[[contexts]]\n  name = \"work\"\n  token = \"work-token\"\n"
	if err := os.WriteFile(filepath.Join(dir, "cli.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, src, ok = detect(env(nil), home)
	if !ok || creds["token"] != "work-token" || src != "the hcloud CLI context 'work'" {
		t.Errorf("cli config: %v %q %v", creds, src, ok)
	}
	// The environment variable wins over the file.
	if creds, _, _ = detect(env(map[string]string{"HCLOUD_TOKEN": "from-env"}), home); creds["token"] != "from-env" {
		t.Errorf("the environment variable must win: %v", creds)
	}
	// HCLOUD_CONTEXT chooses another context, as it does for the hcloud tool.
	if creds, src, _ = detect(env(map[string]string{"HCLOUD_CONTEXT": "old"}), home); creds["token"] != "old-token" || !strings.Contains(src, "'old'") {
		t.Errorf("HCLOUD_CONTEXT: %v %q", creds, src)
	}
	if _, src, ok = detect(env(map[string]string{"HCLOUD_CONTEXT": "none"}), home); ok || strings.Contains(src, "token") {
		t.Errorf("a context that is missing: %q %v", src, ok)
	}
}

func TestCheckAndLocations(t *testing.T) {
	_, p := newFake(t)
	acc, err := p.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if acc.ID == "" || strings.Contains(acc.ID, testToken) {
		t.Errorf("account ID: %q", acc.ID)
	}
	again, _ := p.Check(ctx)
	if again.ID != acc.ID {
		t.Errorf("the account ID is not stable: %q then %q", acc.ID, again.ID)
	}

	locs, err := p.Locations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range locs {
		ids = append(ids, l.ID+":"+l.Group)
	}
	if want := []string{"fsn1:eu", "hel1:eu", "ash:us", "sin:asia"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("locations: got %v, want %v", ids, want)
	}
	if locs[1].City != "Helsinki" || locs[1].Country != "FI" {
		t.Errorf("hel1: %+v", locs[1])
	}
}

func TestOffers(t *testing.T) {
	_, p := newFake(t)
	offers, err := p.Offers(ctx, "hel1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]provider.Offer{}
	var order []string
	for _, o := range offers {
		got[o.Type] = o
		order = append(order, o.Type)
	}
	// cpx11 is deprecated in hel1 and cpx32 is not sold there.
	if want := []string{"cpx42", "cx23", "cax11", "cpx22", "ccx13"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("offers, cheapest first: got %v, want %v", order, want)
	}
	want := provider.Offer{Type: "cpx22", Arch: "amd64", CPUs: 2, MemGB: 4, DiskGB: 80, Hourly: 0.0264, Currency: "EUR", Available: true, Family: "cpx"}
	if got["cpx22"] != want {
		t.Errorf("cpx22:\n got  %+v\n want %+v", got["cpx22"], want)
	}
	if o := got["cx23"]; o.Available || o.Hourly != 0.0088 || o.Family != "cx" {
		t.Errorf("cx23 has no stock in hel1: %+v", o)
	}
	if o := got["cax11"]; o.Arch != "arm64" || !o.Available || o.Dedicated || o.Family != "cax" {
		t.Errorf("cax11: %+v", o)
	}
	if o := got["ccx13"]; !o.Dedicated || o.MemGB != 8 || o.Family != "ccx" {
		t.Errorf("ccx13: %+v", o)
	}
	if o := got["cpx42"]; o.Available || o.Hourly != 0 {
		t.Errorf("a type without a price in the location must not be available: %+v", o)
	}
	for _, o := range offers {
		if o.SpotHourly != 0 {
			t.Errorf("Hetzner has no spot servers: %+v", o)
		}
	}

	// The price is the one of the asked location.
	fsn, err := p.Offers(ctx, "fsn1")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range fsn {
		if o.Type == "cpx22" && o.Hourly != 0.02 {
			t.Errorf("cpx22 in fsn1: %+v", o)
		}
		if o.Type == "cpx11" && !o.Available {
			t.Errorf("cpx11 is deprecated only in hel1: %+v", o)
		}
	}
	if _, err := p.Offers(ctx, "nowhere"); err == nil {
		t.Error("a location without server types must be an error")
	}

	price, err := p.VolumeMonthly(ctx, "hel1")
	if err != nil || price != 0.044 {
		t.Errorf("volume price: %v %v", price, err)
	}
}

func TestErrorMapping(t *testing.T) {
	t.Run("wrong token", func(t *testing.T) {
		f, _ := newFake(t)
		p, err := newProvider("another-token", hcloud.WithEndpoint(f.srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Check(ctx)
		if !errors.Is(err, provider.ErrUnauthorized) {
			t.Fatalf("want ErrUnauthorized, got %v", err)
		}
		if !strings.Contains(err.Error(), "unable to authenticate") || !strings.Contains(err.Error(), "Security > API tokens") {
			t.Errorf("the message must say what happened and what to do: %s", err)
		}
		if strings.Contains(err.Error(), "another-token") {
			t.Errorf("the token is in the message: %s", err)
		}
	})

	t.Run("read-only token", func(t *testing.T) {
		f, p := newFake(t)
		f.override["POST /firewalls"] = func(w http.ResponseWriter, _ *http.Request) {
			failWith(w, http.StatusForbidden, "forbidden", "token is read-only")
		}
		err := p.Prepare(ctx, "hel1")
		if !errors.Is(err, provider.ErrUnauthorized) {
			t.Fatalf("want ErrUnauthorized, got %v", err)
		}
		if !strings.Contains(err.Error(), "Read & Write") || !strings.Contains(err.Error(), "token is read-only") {
			t.Errorf("message: %s", err)
		}
	})

	t.Run("status without a JSON body", func(t *testing.T) {
		for status, want := range map[int]error{401: provider.ErrUnauthorized, 403: provider.ErrUnauthorized, 500: nil} {
			f, p := newFake(t)
			f.override["GET /locations"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
			_, err := p.Check(ctx)
			if err == nil {
				t.Fatalf("status %d: want an error", status)
			}
			if got := errors.Is(err, provider.ErrUnauthorized); got != (want != nil) {
				t.Errorf("status %d: ErrUnauthorized=%v, error: %v", status, got, err)
			}
		}
	})

	t.Run("the API cannot be reached", func(t *testing.T) {
		f, p := newFake(t)
		f.srv.Close()
		_, err := p.Check(ctx)
		if err == nil || errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "could not reach the Hetzner API") {
			t.Errorf("got %v", err)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		_, p := newFake(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := p.Check(cctx)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("want context.Canceled in the chain, got %v", err)
		}
	})

	capacity := []struct {
		name          string
		status        int
		code, message string
		want          bool
	}{
		{"resource_unavailable", 412, "resource_unavailable", "server type cpx22 is currently unavailable", true},
		{"placement_error", 412, "placement_error", "error during placement", true},
		{"type not sold in the location", 422, "invalid_input", "unsupported location for server type", true},
		{"limit", 403, "resource_limit_exceeded", "server limit exceeded", false},
		{"bad input", 422, "invalid_input", "invalid input in field 'name'", false},
	}
	for _, tc := range capacity {
		t.Run("create: "+tc.name, func(t *testing.T) {
			f, p := newFake(t)
			f.override["POST /servers"] = func(w http.ResponseWriter, _ *http.Request) { failWith(w, tc.status, tc.code, tc.message) }
			_, err := p.CreateServer(ctx, provider.ServerSpec{
				Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64",
				AuthorizedKeys: []string{newKey(t, "me")},
			})
			if err == nil {
				t.Fatal("want an error")
			}
			if got := errors.Is(err, provider.ErrNoCapacity); got != tc.want {
				t.Errorf("ErrNoCapacity=%v, want %v: %v", got, tc.want, err)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("the message of the cloud is lost: %s", err)
			}
			// A limit comes with the status 403, but the token is fine.
			if errors.Is(err, provider.ErrUnauthorized) {
				t.Errorf("this is not a problem with the token: %v", err)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("the token is in the message: %s", err)
			}
		})
	}

	t.Run("create: the action fails with a placement error", func(t *testing.T) {
		f, p := newFake(t)
		vol := f.addVolume("salvo-ci-home", salvoLabels("ci", provider.RoleVolume), true)
		f.createActionError = &schema.ActionError{Code: "placement_error", Message: "no host with enough capacity"}
		_, err := p.CreateServer(ctx, provider.ServerSpec{
			Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64",
			VolumeID: strconv.FormatInt(vol.ID, 10), AuthorizedKeys: []string{newKey(t, "me")},
		})
		if !errors.Is(err, provider.ErrNoCapacity) || !strings.Contains(err.Error(), "no host with enough capacity") {
			t.Fatalf("want ErrNoCapacity with the message of the cloud, got %v", err)
		}
		// The server that failed is gone and the volume is free, so that the
		// engine can try the next type with the same name.
		if len(f.servers) != 0 {
			t.Errorf("the failed server is still there: %v", f.servers)
		}
		if f.volumes[vol.ID] == nil || f.volumes[vol.ID].Server != nil {
			t.Errorf("the volume must be there and free: %+v", f.volumes[vol.ID])
		}
		if _, err := p.GetServer(ctx, "salvo-ci", "hel1"); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("want ErrNotFound after the failed create, got %v", err)
		}
	})
}

func TestCreateServer(t *testing.T) {
	f, p := newFake(t)
	vol, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "hel1", SizeGB: 20, Machine: "ci"})
	if err != nil || !created {
		t.Fatalf("EnsureVolume: %v, created=%v", err, created)
	}
	userData := []byte(`{"name":"ci","marker":"a\"b\\n ü","n":1}`)
	key := newKey(t, "me@laptop")
	f.reset()

	s, err := p.CreateServer(ctx, provider.ServerSpec{
		Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64",
		VolumeID: vol.ID, AuthorizedKeys: []string{key}, UserData: userData, SelfDestruct: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "salvo-ci" || s.Machine != "ci" || s.Role != provider.RoleServer || s.Type != "cpx22" || s.Arch != "amd64" ||
		s.Location != "hel1" || s.PublicIP != "203.0.113.10" || s.SSHUser != "root" || s.Status != provider.ServerRunning || s.ID == "" {
		t.Errorf("server: %+v", s)
	}

	posts := f.recorded(http.MethodPost, "/servers")
	if len(posts) != 1 {
		t.Fatalf("want one create request, got %v", posts)
	}
	var req schema.ServerCreateRequest
	if err := json.Unmarshal([]byte(posts[0].Body), &req); err != nil {
		t.Fatal(err)
	}
	if req.UserData != string(userData) {
		t.Errorf("user data changed:\n got  %q\n want %q", req.UserData, userData)
	}
	if req.Labels == nil || !reflect.DeepEqual(*req.Labels, map[string]string{"managed-by": "salvo", "salvo-role": "server", "salvo-machine": "ci"}) {
		t.Errorf("labels: %v", req.Labels)
	}
	if req.Name != "salvo-ci" || req.ServerType.Name != "cpx22" || req.Location != "hel1" {
		t.Errorf("request: %+v", req)
	}
	if req.Image.ID != 100 {
		t.Errorf("want the x86 image of ubuntu-24.04 (ID 100), got %+v", req.Image)
	}
	if req.Automount == nil || *req.Automount {
		t.Errorf("automount must be off: %v", req.Automount)
	}
	if len(req.Volumes) != 1 || strconv.FormatInt(req.Volumes[0], 10) != vol.ID {
		t.Errorf("volumes: %v", req.Volumes)
	}
	if len(req.SSHKeys) != 1 || len(req.Firewalls) != 1 {
		t.Fatalf("keys %v, firewalls %v", req.SSHKeys, req.Firewalls)
	}
	fw := f.firewalls[req.Firewalls[0].Firewall]
	if fw == nil || fw.Name != "salvo" || fw.Labels["managed-by"] != "salvo" {
		t.Errorf("firewall: %+v", fw)
	}
	if req.StartAfterCreate != nil && !*req.StartAfterCreate {
		t.Error("the server must start")
	}

	// A second create with the same name fails and makes nothing.
	f.reset()
	_, err = p.CreateServer(ctx, provider.ServerSpec{
		Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64", AuthorizedKeys: []string{key},
	})
	if err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("want an \"exists already\" error, got %v", err)
	}
	wantWrites(t, f)
	if len(f.servers) != 1 {
		t.Errorf("want one server, got %d", len(f.servers))
	}

	// The volume shows where it is attached.
	v, err := p.GetVolume(ctx, "salvo-ci-home", "hel1")
	if err != nil || v.Attached != s.ID {
		t.Errorf("volume after create: %+v, %v", v, err)
	}
}

func TestCreateServerChecks(t *testing.T) {
	key := newKey(t, "me")
	base := provider.ServerSpec{Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64", AuthorizedKeys: []string{key}}

	t.Run("a name that is not Salvo's", func(t *testing.T) {
		f, p := newFake(t)
		spec := base
		spec.Name = "legacy"
		if _, err := p.CreateServer(ctx, spec); err == nil {
			t.Error("want an error")
		}
		if len(f.calls) != 0 {
			t.Errorf("no request must go out: %v", f.calls)
		}
	})
	t.Run("a server of the user has the name", func(t *testing.T) {
		f, p := newFake(t)
		f.addServer("salvo-ci", nil)
		_, err := p.CreateServer(ctx, base)
		if err == nil || !strings.Contains(err.Error(), "Salvo did not make it") {
			t.Errorf("got %v", err)
		}
		wantWrites(t, f)
	})
	t.Run("no key", func(t *testing.T) {
		f, p := newFake(t)
		spec := base
		spec.AuthorizedKeys = nil
		if _, err := p.CreateServer(ctx, spec); err == nil {
			t.Error("want an error: without a key Hetzner sends a root password by mail")
		}
		if len(f.servers) != 0 {
			t.Error("a server was made")
		}
	})
	t.Run("a key that does not parse is not shown", func(t *testing.T) {
		_, p := newFake(t)
		spec := base
		spec.AuthorizedKeys = []string{"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA"}
		_, err := p.CreateServer(ctx, spec)
		if err == nil || strings.Contains(err.Error(), "b3Blbn") || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("spot", func(t *testing.T) {
		_, p := newFake(t)
		spec := base
		spec.Spot = true
		if _, err := p.CreateServer(ctx, spec); err == nil {
			t.Error("want an error: Hetzner has no spot servers")
		}
	})
	t.Run("a volume of the user", func(t *testing.T) {
		f, p := newFake(t)
		vol := f.addVolume("legacy-home", map[string]string{"legacy": "home"}, false)
		spec := base
		spec.VolumeID = strconv.FormatInt(vol.ID, 10)
		_, err := p.CreateServer(ctx, spec)
		if err == nil || !strings.Contains(err.Error(), "Salvo did not make it") {
			t.Errorf("got %v", err)
		}
		if len(f.servers) != 0 || f.volumes[vol.ID].Server != nil {
			t.Error("the volume of the user was used")
		}
	})
	t.Run("arm and a Salvo image", func(t *testing.T) {
		f, p := newFake(t)
		spec := base
		spec.Type, spec.Arch = "cax11", "arm64"
		if _, err := p.CreateServer(ctx, spec); err != nil {
			t.Fatal(err)
		}
		var req schema.ServerCreateRequest
		_ = json.Unmarshal([]byte(f.recorded(http.MethodPost, "/servers")[0].Body), &req)
		if req.Image.ID != 101 {
			t.Errorf("want the arm image (ID 101), got %+v", req.Image)
		}

		spec.Name, spec.Image = "salvo-two", &provider.Image{ID: "4711"}
		if _, err := p.CreateServer(ctx, spec); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(f.recorded(http.MethodPost, "/servers")[1].Body), &req)
		if req.Image.ID != 4711 {
			t.Errorf("want the Salvo image 4711, got %+v", req.Image)
		}
	})
	t.Run("no arch in the spec", func(t *testing.T) {
		f, p := newFake(t)
		spec := base
		spec.Type, spec.Arch = "cax11", ""
		if _, err := p.CreateServer(ctx, spec); err != nil {
			t.Fatal(err)
		}
		var req schema.ServerCreateRequest
		_ = json.Unmarshal([]byte(f.recorded(http.MethodPost, "/servers")[0].Body), &req)
		if req.Image.ID != 101 {
			t.Errorf("the server type decides the image: want 101, got %+v", req.Image)
		}
	})
}

func TestSSHKeys(t *testing.T) {
	f, p := newFake(t)
	mine := newKey(t, "me@laptop")
	other := newKey(t, "other")

	// The user uploaded this key before, under a name of their own and
	// without labels.
	f.keys[7] = &schema.SSHKey{ID: 7, Name: "old-laptop", PublicKey: mine, Fingerprint: fingerprintOf(t, mine)}

	keys, err := p.ensureKeys(ctx, []string{mine + "\n", other, mine})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0].ID != 7 {
		t.Fatalf("want the old key and one new key, got %+v", keys)
	}
	// The fake fails the test for every PUT or DELETE on /ssh_keys.
	posts := f.recorded(http.MethodPost, "/ssh_keys")
	if len(posts) != 1 {
		t.Fatalf("want one new key, got %v", posts)
	}
	var req schema.SSHKeyCreateRequest
	_ = json.Unmarshal([]byte(posts[0].Body), &req)
	hexFP := strings.ReplaceAll(fingerprintOf(t, other), ":", "")
	if req.Name != "salvo-"+hexFP[:8] {
		t.Errorf("name: got %q, want salvo-%s", req.Name, hexFP[:8])
	}
	if req.Labels == nil || (*req.Labels)["managed-by"] != "salvo" {
		t.Errorf("labels: %v", req.Labels)
	}
	if req.PublicKey != other {
		t.Errorf("public key:\n got  %q\n want %q", req.PublicKey, other)
	}
	if k := f.keys[7]; k.Name != "old-laptop" || k.Labels != nil {
		t.Errorf("the key of the user changed: %+v", k)
	}

	// The second time both keys are found. Nothing is made.
	f.reset()
	again, err := p.ensureKeys(ctx, []string{other, mine})
	if err != nil || len(again) != 2 || again[0].ID != keys[1].ID || again[1].ID != 7 {
		t.Fatalf("second call: %+v, %v", again, err)
	}
	wantWrites(t, f)

	// Options in front of a key are not sent to Hetzner.
	withOpts := newKey(t, "opts")
	if _, err := p.ensureKeys(ctx, []string{`no-pty,command="true" ` + withOpts}); err != nil {
		t.Fatal(err)
	}
	posts = f.recorded(http.MethodPost, "/ssh_keys")
	_ = json.Unmarshal([]byte(posts[len(posts)-1].Body), &req)
	if req.PublicKey != withOpts {
		t.Errorf("public key with options: %q", req.PublicKey)
	}
}

func TestSSHKeyNameIsTaken(t *testing.T) {
	f, p := newFake(t)
	key := newKey(t, "me")
	hexFP := strings.ReplaceAll(fingerprintOf(t, key), ":", "")
	// Another key has the short name already.
	squatter := newKey(t, "squatter")
	f.keys[9] = &schema.SSHKey{ID: 9, Name: "salvo-" + hexFP[:8], PublicKey: squatter, Fingerprint: fingerprintOf(t, squatter)}

	keys, err := p.ensureKeys(ctx, []string{key})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Name != "salvo-"+hexFP[:16] {
		t.Errorf("want the longer name, got %+v", keys)
	}
}

func TestFirewall(t *testing.T) {
	f, p := newFake(t)
	if err := p.Prepare(ctx, "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "POST /firewalls")
	var fw *schema.Firewall
	for _, x := range f.firewalls {
		fw = x
	}
	if fw.Name != "salvo" || !reflect.DeepEqual(fw.Labels, map[string]string{"managed-by": "salvo"}) {
		t.Errorf("firewall: %+v", fw)
	}
	var rules []string
	for _, r := range fw.Rules {
		port := ""
		if r.Port != nil {
			port = *r.Port
		}
		rules = append(rules, r.Direction+" "+r.Protocol+" "+port+" "+strings.Join(r.SourceIPs, ","))
	}
	want := []string{"in tcp 22 0.0.0.0/0,::/0", "in udp 41641 0.0.0.0/0,::/0", "in icmp  0.0.0.0/0,::/0"}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("rules:\n got  %q\n want %q", rules, want)
	}

	// The second call changes nothing.
	f.reset()
	if err := p.Prepare(ctx, "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f)

	// Somebody opened a port: Prepare puts the rules right.
	fw.Rules = append(fw.Rules, schema.FirewallRule{Direction: "in", Protocol: "tcp", Port: hcloud.Ptr("80"), SourceIPs: []string{"0.0.0.0/0"}})
	if err := p.Prepare(ctx, "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "POST /firewalls/"+strconv.FormatInt(fw.ID, 10)+"/actions/set_rules")
	if len(fw.Rules) != 3 {
		t.Errorf("rules after the repair: %+v", fw.Rules)
	}

	// A firewall "salvo" that the user made is not touched.
	f2, p2 := newFake(t)
	f2.firewalls[5] = &schema.Firewall{ID: 5, Name: "salvo"}
	err := p2.Prepare(ctx, "hel1")
	if err == nil || !strings.Contains(err.Error(), "Salvo did not make it") {
		t.Errorf("got %v", err)
	}
	wantWrites(t, f2)
}

func TestVolumes(t *testing.T) {
	f, p := newFake(t)

	if _, err := p.GetVolume(ctx, "salvo-ci-home", "hel1"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "hel1"); err != nil {
		t.Errorf("delete of a missing volume: %v", err)
	}

	v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "hel1", SizeGB: 10, Machine: "ci"})
	if err != nil || !created {
		t.Fatalf("EnsureVolume: %v, created=%v", err, created)
	}
	if v.Name != "salvo-ci-home" || v.SizeGB != 10 || v.Machine != "ci" || v.Location != "hel1" || v.Attached != "" {
		t.Errorf("volume: %+v", v)
	}
	if want := "/dev/disk/by-id/scsi-0HC_Volume_" + v.ID; len(v.DeviceHints) != 1 || v.DeviceHints[0] != want {
		t.Errorf("device hints: %v, want %s", v.DeviceHints, want)
	}
	if v.Monthly < 0.4399 || v.Monthly > 0.4401 {
		t.Errorf("monthly price of 10 GB: %v", v.Monthly)
	}
	wantWrites(t, f, "POST /volumes", "POST /volumes/"+v.ID+"/actions/change_protection")
	var req schema.VolumeCreateRequest
	_ = json.Unmarshal([]byte(f.recorded(http.MethodPost, "/volumes")[0].Body), &req)
	if req.Format != nil || req.Server != nil || req.Automount != nil {
		t.Errorf("a new volume must have no file system and no server: %+v", req)
	}
	if req.Labels == nil || !reflect.DeepEqual(*req.Labels, map[string]string{"managed-by": "salvo", "salvo-role": "volume", "salvo-machine": "ci"}) {
		t.Errorf("labels: %v", req.Labels)
	}
	id, _ := strconv.ParseInt(v.ID, 10, 64)
	if !f.volumes[id].Protection.Delete {
		t.Error("a new volume must be protected against a delete")
	}

	// The second call finds it and changes nothing, also with another size.
	f.reset()
	again, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "hel1", SizeGB: 50, Machine: "ci"})
	if err != nil || created || again.ID != v.ID || again.SizeGB != 10 {
		t.Errorf("second call: %+v created=%v err=%v", again, created, err)
	}
	wantWrites(t, f)
	if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "fsn1", SizeGB: 10, Machine: "ci"}); err == nil {
		t.Error("a volume in another location must be an error")
	}

	// Grow, and refuse to shrink.
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "hel1", 11); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.GetVolume(ctx, "salvo-ci-home", "hel1"); got.SizeGB != 11 {
		t.Errorf("size after the resize: %d", got.SizeGB)
	}
	f.reset()
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "hel1", 5); err == nil {
		t.Error("a smaller size must be an error")
	}
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "hel1", 11); err != nil {
		t.Errorf("the same size: %v", err)
	}
	wantWrites(t, f)

	// Delete: the protection goes off first.
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "POST /volumes/"+v.ID+"/actions/change_protection", "DELETE /volumes/"+v.ID)
	if len(f.volumes) != 0 {
		t.Errorf("the volume is still there")
	}
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "hel1"); err != nil {
		t.Errorf("second delete: %v", err)
	}
}

func TestVolumeSafety(t *testing.T) {
	f, p := newFake(t)
	// Things of the user. Two of them even have a Salvo name.
	f.addVolume("legacy-home", map[string]string{"legacy": "home"}, false)
	f.addVolume("salvo-old-home", nil, false)
	f.addVolume("salvo-x-home", map[string]string{"managed-by": "somebody-else"}, false)
	// A volume with the label but without the name.
	f.addVolume("data", salvoLabels("x", provider.RoleVolume), false)

	for _, name := range []string{"legacy-home", "salvo-old-home", "salvo-x-home", "data"} {
		if err := p.DeleteVolume(ctx, name, "hel1"); err == nil {
			t.Errorf("DeleteVolume(%s): want an error", name)
		}
		if err := p.ResizeVolume(ctx, name, "hel1", 100); err == nil {
			t.Errorf("ResizeVolume(%s): want an error", name)
		}
		if _, err := p.GetVolume(ctx, name, "hel1"); err == nil || errors.Is(err, provider.ErrNotFound) {
			t.Errorf("GetVolume(%s): want an error that is not ErrNotFound, got %v", name, err)
		}
		if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: name, Location: "hel1", SizeGB: 10}); err == nil {
			t.Errorf("EnsureVolume(%s): want an error", name)
		}
	}
	wantWrites(t, f)
	if len(f.volumes) != 4 {
		t.Errorf("a volume is gone: %d left", len(f.volumes))
	}

	// A Salvo volume that is attached is not deleted.
	vol := f.addVolume("salvo-ci-home", salvoLabels("ci", provider.RoleVolume), true)
	f.addServer("salvo-ci", salvoLabels("ci", provider.RoleServer), vol.ID)
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "hel1"); err == nil || !strings.Contains(err.Error(), "attached") {
		t.Errorf("got %v", err)
	}
	wantWrites(t, f)
}

func TestDeleteServer(t *testing.T) {
	f, p := newFake(t)
	if err := p.DeleteServer(ctx, "salvo-ci", "hel1"); err != nil {
		t.Errorf("delete of a missing server: %v", err)
	}
	if _, err := p.GetServer(ctx, "salvo-ci", "hel1"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}

	vol := f.addVolume("salvo-ci-home", salvoLabels("ci", provider.RoleVolume), true)
	s := f.addServer("salvo-ci", salvoLabels("ci", provider.RoleServer), vol.ID)
	vid, sid := strconv.FormatInt(vol.ID, 10), strconv.FormatInt(s.ID, 10)

	if err := p.DeleteServer(ctx, "salvo-ci", "hel1"); err != nil {
		t.Fatal(err)
	}
	// The volume is detached before the server is deleted.
	wantWrites(t, f, "POST /volumes/"+vid+"/actions/detach", "DELETE /servers/"+sid)
	if len(f.servers) != 0 {
		t.Error("the server is still there")
	}
	if v := f.volumes[vol.ID]; v == nil || v.Server != nil || !v.Protection.Delete {
		t.Errorf("the volume must be there, free and protected: %+v", v)
	}
}

func TestServerSafety(t *testing.T) {
	f, p := newFake(t)
	f.addServer("legacy", nil)
	f.addServer("salvo-mine", nil)
	f.addServer("salvo-other", map[string]string{"managed-by": "terraform"})
	f.addServer("web", salvoLabels("web", provider.RoleServer))

	for _, name := range []string{"legacy", "salvo-mine", "salvo-other", "web"} {
		if err := p.DeleteServer(ctx, name, "hel1"); err == nil {
			t.Errorf("DeleteServer(%s): want an error", name)
		}
		if err := p.StopServer(ctx, name, "hel1"); err == nil {
			t.Errorf("StopServer(%s): want an error", name)
		}
		if _, err := p.CaptureImage(ctx, name, "hel1", provider.ImageSpec{Name: "salvo-image-amd64-x", Arch: "amd64"}); err == nil {
			t.Errorf("CaptureImage(%s): want an error", name)
		}
		if _, err := p.GetServer(ctx, name, "hel1"); err == nil || errors.Is(err, provider.ErrNotFound) {
			t.Errorf("GetServer(%s): want an error that is not ErrNotFound, got %v", name, err)
		}
	}
	wantWrites(t, f)
	if len(f.servers) != 4 {
		t.Errorf("a server is gone: %d left", len(f.servers))
	}

	// A Salvo server with a volume of the user: the delete would detach that
	// volume, so nothing happens.
	userVol := f.addVolume("legacy-home", map[string]string{"legacy": "home"}, false)
	f.addServer("salvo-ci", salvoLabels("ci", provider.RoleServer), userVol.ID)
	err := p.DeleteServer(ctx, "salvo-ci", "hel1")
	if err == nil || !strings.Contains(err.Error(), "legacy-home") {
		t.Errorf("got %v", err)
	}
	wantWrites(t, f)
	if f.volumes[userVol.ID].Server == nil {
		t.Error("the volume of the user was detached")
	}
}

func TestStopServer(t *testing.T) {
	f, p := newFake(t)
	s := f.addServer("salvo-builder-amd64", salvoLabels("", provider.RoleBuilder))
	sid := strconv.FormatInt(s.ID, 10)

	if err := p.StopServer(ctx, "salvo-builder-amd64", "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "POST /servers/"+sid+"/actions/shutdown")
	if g, _ := p.GetServer(ctx, "salvo-builder-amd64", "hel1"); g.Status != provider.ServerStopped {
		t.Errorf("status: %s", g.Status)
	}

	// A server that is off needs no call.
	f.reset()
	if err := p.StopServer(ctx, "salvo-builder-amd64", "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f)

	// A system that does not react to the shutdown gets its power cut.
	s.Status = "running"
	f.ignoreShutdown = true
	if err := p.StopServer(ctx, "salvo-builder-amd64", "hel1"); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "POST /servers/"+sid+"/actions/shutdown", "POST /servers/"+sid+"/actions/poweroff")
	if s.Status != "off" {
		t.Errorf("status: %s", s.Status)
	}

	if err := p.StopServer(ctx, "salvo-none", "hel1"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

func TestImages(t *testing.T) {
	f, p := newFake(t)
	s := f.addServer("salvo-builder-amd64", salvoLabels("", provider.RoleBuilder))

	spec := provider.ImageSpec{Name: "salvo-image-amd64-20261216", Arch: "amd64", Recipe: "abc123"}
	if _, err := p.CaptureImage(ctx, s.Name, "hel1", spec); err == nil || !strings.Contains(err.Error(), "not off") {
		t.Errorf("a running server must be refused, got %v", err)
	}
	s.Status = "off"
	if _, err := p.CaptureImage(ctx, s.Name, "hel1", provider.ImageSpec{Name: "my-image"}); err == nil {
		t.Error("an image name that is not Salvo's must be refused")
	}
	f.reset()

	img, err := p.CaptureImage(ctx, s.Name, "hel1", spec)
	if err != nil {
		t.Fatal(err)
	}
	if img.ID == "" || img.Name != spec.Name || img.Arch != "amd64" || img.Recipe != "abc123" || img.Location != "" || img.SizeGB != 1.5 || img.Created.IsZero() {
		t.Errorf("image: %+v", img)
	}
	var req schema.ServerActionCreateImageRequest
	_ = json.Unmarshal([]byte(f.recorded(http.MethodPost, "/servers/")[0].Body), &req)
	wantLabels := map[string]string{"managed-by": "salvo", "salvo-role": "image", "salvo-arch": "amd64", "salvo-recipe": "abc123"}
	if req.Type == nil || *req.Type != "snapshot" || req.Description == nil || *req.Description != spec.Name || req.Labels == nil || !reflect.DeepEqual(*req.Labels, wantLabels) {
		t.Errorf("request: type=%v description=%v labels=%v", req.Type, req.Description, req.Labels)
	}

	// Things of the user: a snapshot without labels, one with a Salvo
	// description but without labels, and one with labels of another tool.
	u1 := f.addSnapshot("legacy 2026-12-08 ubuntu-24.04", map[string]string{"legacy": "image"})
	u2 := f.addSnapshot("salvo-image-amd64-old", nil)
	u3 := f.addSnapshot("backup", map[string]string{"managed-by": "salvo"})

	list, err := p.Images(ctx, "hel1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != img.ID || list[0].Recipe != "abc123" || list[0].Arch != "amd64" {
		t.Errorf("images: %+v", list)
	}
	if q := f.recorded(http.MethodGet, "/images"); !strings.Contains(q[len(q)-1].Query, "label_selector=managed-by%3Dsalvo%2Csalvo-role%3Dimage") {
		t.Errorf("the list must use a label selector: %s", q[len(q)-1].Query)
	}

	f.reset()
	for _, u := range []*schema.Image{u1, u2, u3, f.images[100]} {
		if err := p.DeleteImage(ctx, strconv.FormatInt(u.ID, 10)); err == nil {
			t.Errorf("DeleteImage(%q): want an error", u.Description)
		}
	}
	wantWrites(t, f)

	if err := p.DeleteImage(ctx, img.ID); err != nil {
		t.Fatal(err)
	}
	wantWrites(t, f, "DELETE /images/"+img.ID)
	if err := p.DeleteImage(ctx, img.ID); err != nil {
		t.Errorf("second delete: %v", err)
	}
	if err := p.DeleteImage(ctx, "not-a-number"); err == nil {
		t.Error("want an error for an ID that is not a number")
	}
}

func TestInventory(t *testing.T) {
	f, p := newFake(t)
	f.addServer("legacy", nil)
	f.addVolume("legacy-home", map[string]string{"legacy": "home"}, false)
	f.addSnapshot("legacy image", map[string]string{"legacy": "image"})
	vol := f.addVolume("salvo-ci-home", salvoLabels("ci", provider.RoleVolume), true)
	f.addServer("salvo-ci", salvoLabels("ci", provider.RoleServer), vol.ID)
	f.addSnapshot("salvo-image-amd64-1", provider.Labels("", provider.RoleImage, provider.LabelArch, "amd64", provider.LabelRecipe, "r1"))

	inv, err := p.Inventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Servers) != 1 || inv.Servers[0].Name != "salvo-ci" || inv.Servers[0].Machine != "ci" {
		t.Errorf("servers: %+v", inv.Servers)
	}
	if len(inv.Volumes) != 1 || inv.Volumes[0].Name != "salvo-ci-home" || inv.Volumes[0].Attached != inv.Servers[0].ID {
		t.Errorf("volumes: %+v", inv.Volumes)
	}
	if len(inv.Images) != 1 || inv.Images[0].Recipe != "r1" {
		t.Errorf("images: %+v", inv.Images)
	}
	for _, path := range []string{"/servers", "/volumes", "/images"} {
		for _, c := range f.recorded(http.MethodGet, path) {
			if !strings.Contains(c.Query, "label_selector=managed-by%3Dsalvo") {
				t.Errorf("GET %s must use the label selector: %s", path, c.Query)
			}
		}
	}
	wantWrites(t, f)
}

// Ctrl-C while Hetzner makes the server must not leave it behind: nobody
// would know of it, it is not armed, and it would cost money for good.
func TestCreateStoppedByTheUserLeavesNothing(t *testing.T) {
	f, p := newFake(t)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/servers" {
			cancel() // the user stops while the request is on its way
			time.Sleep(20 * time.Millisecond)
		}
		f.serve(w, r)
	})
	_, err := p.CreateServer(cctx, provider.ServerSpec{
		Name: "salvo-dev", Machine: "dev", Role: provider.RoleServer, Location: "hel1", Type: "cpx22", Arch: "amd64",
		AuthorizedKeys: []string{newKey(t, "me")},
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err: %v", err)
	}
	if len(f.recorded("POST", "/servers")) == 0 {
		t.Fatal("the create never reached the cloud")
	}
	if len(f.servers) != 0 {
		t.Errorf("%d servers are left", len(f.servers))
	}
}

func TestForeignCountsWhatIsNotSalvos(t *testing.T) {
	f, p := newFake(t)
	if n, err := p.Foreign(ctx); err != nil || n != 0 {
		t.Errorf("an empty project: %d %v", n, err)
	}
	f.addServer("salvo-dev", salvoLabels("dev", provider.RoleServer))
	f.addServer("shop", nil)
	if n, err := p.Foreign(ctx); err != nil || n != 1 {
		t.Errorf("one server of somebody else: %d %v", n, err)
	}
}
