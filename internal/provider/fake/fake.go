// Package fake is a cloud that lives in one JSON file on this computer. It
// costs nothing and needs no account. The tests use it, the macOS app uses it
// for its previews, and `salvo --demo` uses it to show Salvo without a cloud.
package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
)

func init() {
	provider.Register(provider.Descriptor{
		Kind:    provider.Fake,
		Title:   "Demo cloud",
		Tagline: "A pretend cloud on this computer. Free, for trying Salvo.",
		Fields: []provider.CredentialField{
			{Key: "token", Label: "Token", Help: "Any text works.", Secret: true, Optional: true},
		},
		SetupURL:        "https://example.com/",
		SetupSteps:      []string{"Nothing to do. The demo cloud needs no account."},
		Billing:         provider.Billing{Unit: provider.BillHour, MinSeconds: 3600, StoppedIsBilled: true},
		DefaultLocation: "demo1",
		Currency:        "EUR",
		New:             func(provider.Credentials) (provider.Provider, error) { return New(StatePath()), nil },
		Detect:          func(context.Context) (provider.Credentials, string, bool) { return nil, "", false },
	})
}

// StatePath is where the fake cloud keeps its resources.
func StatePath() string {
	if p := os.Getenv("SALVO_FAKE_STATE"); p != "" {
		return p
	}
	dir := os.Getenv("SALVO_STATE_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state", "salvo")
	}
	return filepath.Join(dir, "fake-cloud.json")
}

// Delay is how long each call pretends to work. Tests set SALVO_FAKE_DELAY=0.
func Delay() time.Duration {
	if v := os.Getenv("SALVO_FAKE_DELAY"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return 350 * time.Millisecond
}

// Trip is one round trip to the cloud or to a server for the calls that are
// free in the demo: every read. With SALVO_FAKE_TRIPS=1 each of them takes as
// long as SALVO_FAKE_DELAY, so that a benchmark (scripts/bench) sees calls
// that run one after the other, as with a real cloud.
func Trip(ctx context.Context) error {
	if os.Getenv("SALVO_FAKE_TRIPS") != "1" {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(Delay()):
		return nil
	}
}

// BoxState is what the pretend agent of a fake server remembers.
type BoxState struct {
	Armed     bool      `json:"armed"`
	Hourly    float64   `json:"hourly"`
	Currency  string    `json:"currency"`
	Type      string    `json:"type"`
	KeepUntil time.Time `json:"keep_until,omitempty"`
	// VolumeNew is true until the first status call after a volume was made.
	VolumeNew bool `json:"volume_new,omitempty"`
	// LoggedIn lists the tools whose pretend login was done.
	LoggedIn []string `json:"logged_in,omitempty"`
	// Bare is true on a server that started without a Salvo image.
	Bare bool `json:"bare,omitempty"`
	// SetupStart, SetupEnd and SetupHash describe the pretend install of the tools.
	SetupStart time.Time `json:"setup_start,omitempty"`
	SetupEnd   time.Time `json:"setup_end,omitempty"`
	SetupHash  string    `json:"setup_hash,omitempty"`
	// ToolsHash names the tools that are on the volume.
	ToolsHash string `json:"tools_hash,omitempty"`
}

// World is the content of the state file.
type World struct {
	Seq     int                         `json:"seq"`
	Servers map[string]*provider.Server `json:"servers"`
	Volumes map[string]*provider.Volume `json:"volumes"`
	Images  map[string]*provider.Image  `json:"images"`
	Boxes   map[string]*BoxState        `json:"boxes"`
	// UserData is what each server got, by its name.
	UserData map[string]string `json:"user_data,omitempty"`
	// SoldOut lists server types without stock, for tests.
	SoldOut []string `json:"sold_out,omitempty"`
	// FailCreate lists server types that the offer list shows as in stock
	// but that fail at creation with "no capacity", for tests.
	FailCreate []string `json:"fail_create,omitempty"`
	// Prepared lists the locations that Prepare ran for.
	Prepared []string `json:"prepared,omitempty"`
}

// Cloud is the fake provider.
type Cloud struct {
	path string
	mu   sync.Mutex
}

// New opens the fake cloud at path.
func New(path string) *Cloud { return &Cloud{path: path} }

// Update loads the world, lets fn change it, and saves it. It is exported
// for the engine's pretend agent and for tests.
func (c *Cloud) Update(fn func(w *World) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Other salvo processes use the same file: the app's `salvo watch` runs
	// all the time.
	return flock.With(c.path, func() error { return c.update(fn) })
}

func (c *Cloud) update(fn func(w *World) error) error {
	w := &World{}
	if data, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(data, w)
	}
	if w.Servers == nil {
		w.Servers = map[string]*provider.Server{}
	}
	if w.Volumes == nil {
		w.Volumes = map[string]*provider.Volume{}
	}
	if w.Images == nil {
		w.Images = map[string]*provider.Image{}
	}
	if w.UserData == nil {
		w.UserData = map[string]string{}
	}
	if w.Boxes == nil {
		w.Boxes = map[string]*BoxState{}
	}
	if err := fn(w); err != nil {
		return err
	}
	data, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	return flock.WriteFile(c.path, data, 0o600)
}

func (c *Cloud) work(ctx context.Context, times int) error {
	d := Delay() * time.Duration(times)
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (c *Cloud) Kind() provider.Kind { return provider.Fake }

func (c *Cloud) Check(ctx context.Context) (*provider.Account, error) {
	if err := c.work(ctx, 1); err != nil {
		return nil, err
	}
	return &provider.Account{ID: "demo", Name: "Demo cloud"}, nil
}

func (c *Cloud) Locations(ctx context.Context) ([]provider.Location, error) {
	if err := Trip(ctx); err != nil {
		return nil, err
	}
	return []provider.Location{
		{ID: "demo1", City: "Helsinki", Country: "FI", Group: "eu"},
		{ID: "demo2", City: "Frankfurt", Country: "DE", Group: "eu"},
		{ID: "demo3", City: "Ashburn", Country: "US", Group: "us"},
	}, nil
}

// Catalog is the list of server types of the fake cloud.
var Catalog = []provider.Offer{
	{Type: "demo-2", Arch: provider.ArchAMD64, CPUs: 2, MemGB: 4, DiskGB: 40, Hourly: 0.007, Family: "demo"},
	{Type: "demo-4", Arch: provider.ArchAMD64, CPUs: 4, MemGB: 8, DiskGB: 80, Hourly: 0.013, Family: "demo"},
	{Type: "demo-8", Arch: provider.ArchAMD64, CPUs: 8, MemGB: 16, DiskGB: 160, Hourly: 0.025, Family: "demo"},
	{Type: "demo-16", Arch: provider.ArchAMD64, CPUs: 16, MemGB: 32, DiskGB: 320, Hourly: 0.047, Family: "demo"},
	{Type: "demo-32", Arch: provider.ArchAMD64, CPUs: 32, MemGB: 64, DiskGB: 360, Hourly: 0.094, Family: "demo"},
	{Type: "demo-d8", Arch: provider.ArchAMD64, CPUs: 8, MemGB: 32, DiskGB: 240, Hourly: 0.094, Family: "demo-d", Dedicated: true},
	{Type: "demo-d16", Arch: provider.ArchAMD64, CPUs: 16, MemGB: 64, DiskGB: 360, Hourly: 0.177, Family: "demo-d", Dedicated: true},
	{Type: "demo-a4", Arch: provider.ArchARM64, CPUs: 4, MemGB: 8, DiskGB: 80, Hourly: 0.010, Family: "demo-a"},
	{Type: "demo-a8", Arch: provider.ArchARM64, CPUs: 8, MemGB: 16, DiskGB: 160, Hourly: 0.020, Family: "demo-a"},
}

func (c *Cloud) Offers(ctx context.Context, location string) ([]provider.Offer, error) {
	if err := c.work(ctx, 1); err != nil {
		return nil, err
	}
	sold := map[string]bool{}
	_ = c.Update(func(w *World) error {
		for _, t := range w.SoldOut {
			sold[t] = true
		}
		return nil
	})
	out := make([]provider.Offer, len(Catalog))
	for i, o := range Catalog {
		o.Currency = "EUR"
		o.Available = !sold[o.Type]
		out[i] = o
	}
	return out, nil
}

func (c *Cloud) VolumeMonthly(ctx context.Context, location string) (float64, error) {
	if err := Trip(ctx); err != nil {
		return 0, err
	}
	return 0.044, nil
}

func (c *Cloud) Prepare(ctx context.Context, location string) error {
	if err := Trip(ctx); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		for _, l := range w.Prepared {
			if l == location {
				return nil
			}
		}
		w.Prepared = append(w.Prepared, location)
		return nil
	})
}

func (c *Cloud) EnsureVolume(ctx context.Context, spec provider.VolumeSpec) (*provider.Volume, bool, error) {
	if err := c.work(ctx, 1); err != nil {
		return nil, false, err
	}
	var out provider.Volume
	created := false
	err := c.Update(func(w *World) error {
		if v, ok := w.Volumes[spec.Name]; ok {
			out = *v
			return nil
		}
		w.Seq++
		v := &provider.Volume{
			ID: fmt.Sprintf("vol-%d", w.Seq), Name: spec.Name, Location: spec.Location, SizeGB: spec.SizeGB,
			Machine: spec.Machine, Created: time.Now().UTC(), Monthly: 0.044 * float64(spec.SizeGB),
			Labels:      provider.Labels(spec.Machine, provider.RoleVolume),
			DeviceHints: []string{"/dev/disk/by-id/fake-" + spec.Name},
		}
		w.Volumes[spec.Name] = v
		w.Boxes[spec.Machine] = &BoxState{VolumeNew: true}
		out, created = *v, true
		return nil
	})
	return &out, created, err
}

func (c *Cloud) GetVolume(ctx context.Context, name, location string) (*provider.Volume, error) {
	if err := Trip(ctx); err != nil {
		return nil, err
	}
	var out *provider.Volume
	err := c.Update(func(w *World) error {
		if v, ok := w.Volumes[name]; ok {
			cp := *v
			out = &cp
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("volume %s: %w", name, provider.ErrNotFound)
	}
	return out, nil
}

func (c *Cloud) ResizeVolume(ctx context.Context, name, location string, sizeGB int) error {
	if err := Trip(ctx); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		v, ok := w.Volumes[name]
		if !ok {
			return fmt.Errorf("volume %s: %w", name, provider.ErrNotFound)
		}
		if sizeGB < v.SizeGB {
			return errors.New("a volume cannot shrink")
		}
		v.SizeGB = sizeGB
		v.Monthly = 0.044 * float64(sizeGB)
		return nil
	})
}

func (c *Cloud) DeleteVolume(ctx context.Context, name, location string) error {
	if err := Trip(ctx); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		v, ok := w.Volumes[name]
		if !ok {
			return nil
		}
		if v.Attached != "" {
			return fmt.Errorf("volume %s is attached to a server", name)
		}
		delete(w.Boxes, v.Machine)
		delete(w.Volumes, name)
		return nil
	})
}

func (c *Cloud) CreateServer(ctx context.Context, spec provider.ServerSpec) (*provider.Server, error) {
	var offer *provider.Offer
	for i := range Catalog {
		if Catalog[i].Type == spec.Type {
			offer = &Catalog[i]
		}
	}
	if offer == nil {
		return nil, fmt.Errorf("the demo cloud has no server type %q", spec.Type)
	}
	if err := c.work(ctx, 6); err != nil {
		return nil, err
	}
	var out provider.Server
	err := c.Update(func(w *World) error {
		if _, ok := w.Servers[spec.Name]; ok {
			return fmt.Errorf("a server named %s exists already", spec.Name)
		}
		for _, t := range append(append([]string{}, w.SoldOut...), w.FailCreate...) {
			if t == spec.Type {
				return fmt.Errorf("%s is sold out in %s: %w", spec.Type, spec.Location, provider.ErrNoCapacity)
			}
		}
		w.Seq++
		s := &provider.Server{
			ID: fmt.Sprintf("srv-%d", w.Seq), Name: spec.Name, Machine: spec.Machine, Role: spec.Role,
			Location: spec.Location, Type: spec.Type, Arch: offer.Arch, Status: provider.ServerRunning,
			PublicIP: fmt.Sprintf("203.0.113.%d", 10+w.Seq%200), Created: time.Now().UTC(), Spot: spec.Spot,
			Labels: provider.Labels(spec.Machine, spec.Role), SSHUser: "root",
		}
		if spec.VolumeID != "" {
			found := false
			for _, v := range w.Volumes {
				if v.ID == spec.VolumeID {
					if v.Attached != "" {
						return fmt.Errorf("volume %s is attached to another server", v.Name)
					}
					v.Attached = s.ID
					found = true
				}
			}
			if !found {
				return fmt.Errorf("volume %s: %w", spec.VolumeID, provider.ErrNotFound)
			}
		}
		if b := w.Boxes[spec.Machine]; b != nil && spec.Role == provider.RoleServer {
			b.Bare = spec.Image == nil
			b.SetupStart, b.SetupEnd, b.SetupHash = time.Time{}, time.Time{}, ""
		}
		w.Servers[spec.Name], w.UserData[spec.Name] = s, string(spec.UserData)
		out = *s
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// StockUserData lets the first machine of the demo start without an image, as
// on Hetzner.
func (c *Cloud) StockUserData(machine []byte, _ []string) []byte { return machine }

func (c *Cloud) GetServer(ctx context.Context, name, location string) (*provider.Server, error) {
	if err := Trip(ctx); err != nil {
		return nil, err
	}
	var out *provider.Server
	err := c.Update(func(w *World) error {
		if s, ok := w.Servers[name]; ok {
			cp := *s
			out = &cp
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("server %s: %w", name, provider.ErrNotFound)
	}
	return out, nil
}

func (c *Cloud) StopServer(ctx context.Context, name, location string) error {
	if err := c.work(ctx, 2); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		s, ok := w.Servers[name]
		if !ok {
			return fmt.Errorf("server %s: %w", name, provider.ErrNotFound)
		}
		s.Status = provider.ServerStopped
		return nil
	})
}

func (c *Cloud) DeleteServer(ctx context.Context, name, location string) error {
	if err := c.work(ctx, 2); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		s, ok := w.Servers[name]
		if !ok {
			return nil
		}
		for _, v := range w.Volumes {
			if v.Attached == s.ID {
				v.Attached = ""
			}
		}
		if b := w.Boxes[s.Machine]; b != nil {
			b.Armed = false
			b.KeepUntil = time.Time{}
		}
		delete(w.Servers, name)
		delete(w.UserData, name)
		return nil
	})
}

func (c *Cloud) CapturePrep() string { return "" }

func (c *Cloud) CaptureImage(ctx context.Context, serverName, location string, spec provider.ImageSpec) (*provider.Image, error) {
	if err := c.work(ctx, 5); err != nil {
		return nil, err
	}
	var out provider.Image
	err := c.Update(func(w *World) error {
		s, ok := w.Servers[serverName]
		if !ok {
			return fmt.Errorf("server %s: %w", serverName, provider.ErrNotFound)
		}
		if s.Status != provider.ServerStopped {
			return errors.New("the server must be stopped before an image is taken")
		}
		w.Seq++
		img := &provider.Image{
			ID: fmt.Sprintf("img-%d", w.Seq), Name: spec.Name, Arch: spec.Arch, Recipe: spec.Recipe,
			Created: time.Now().UTC(), SizeGB: 3.4,
			Labels: provider.Labels("", provider.RoleImage, provider.LabelArch, spec.Arch, provider.LabelRecipe, spec.Recipe),
		}
		w.Images[img.ID] = img
		out = *img
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Cloud) Images(ctx context.Context, location string) ([]provider.Image, error) {
	if err := Trip(ctx); err != nil {
		return nil, err
	}
	var out []provider.Image
	err := c.Update(func(w *World) error {
		for _, i := range w.Images {
			out = append(out, *i)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, err
}

func (c *Cloud) DeleteImage(ctx context.Context, id string) error {
	if err := Trip(ctx); err != nil {
		return err
	}
	return c.Update(func(w *World) error {
		delete(w.Images, id)
		return nil
	})
}

func (c *Cloud) SelfDestructSecrets(ctx context.Context) (map[string]string, error) {
	return map[string]string{"token": "demo"}, nil
}

func (c *Cloud) Inventory(ctx context.Context) (*provider.Inventory, error) {
	if err := Trip(ctx); err != nil {
		return nil, err
	}
	inv := &provider.Inventory{}
	err := c.Update(func(w *World) error {
		for _, s := range w.Servers {
			inv.Servers = append(inv.Servers, *s)
		}
		for _, v := range w.Volumes {
			inv.Volumes = append(inv.Volumes, *v)
		}
		for _, i := range w.Images {
			inv.Images = append(inv.Images, *i)
		}
		return nil
	})
	sort.Slice(inv.Servers, func(i, j int) bool { return inv.Servers[i].Name < inv.Servers[j].Name })
	sort.Slice(inv.Volumes, func(i, j int) bool { return inv.Volumes[i].Name < inv.Volumes[j].Name })
	return inv, err
}

// MachineOfServer returns the machine name for a server name such as salvo-dev.
func MachineOfServer(name string) string { return strings.TrimPrefix(name, "salvo-") }
