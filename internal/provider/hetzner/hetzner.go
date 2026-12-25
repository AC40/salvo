// Package hetzner is the Hetzner Cloud provider.
//
// A Hetzner API token belongs to one project. The project can hold things
// that Salvo did not make, so every call that changes or deletes a resource
// checks two things first: the name starts with "salvo-" and the resource
// carries the label managed-by=salvo.
package hetzner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/AC40/salvo/internal/provider"
)

const (
	// credToken is the key of the API token in provider.Credentials.
	credToken = "token"
	// namePrefix starts the name of every resource that Salvo makes.
	namePrefix = "salvo-"
	// stockImage is the image for a server when the spec names none.
	stockImage = "ubuntu-24.04"
	currency   = "EUR"
)

var (
	// firewallName is the one firewall that all Salvo servers share.
	firewallName = provider.ScopedName("salvo")
	// managedSelector finds everything that Salvo made.
	managedSelector = provider.LabelManaged + "=" + provider.ManagedValue
)

func init() { provider.Register(descriptor()) }

func descriptor() provider.Descriptor {
	return provider.Descriptor{
		Kind:    provider.Hetzner,
		Title:   "Hetzner Cloud",
		Tagline: "Low prices, in Germany, Finland, the USA and Singapore. Charged by the hour.",
		Fields: []provider.CredentialField{{
			Key:    credToken,
			Label:  "API token",
			Help:   "A token with Read & Write permission, from a project that is only for Salvo.",
			Secret: true,
		}},
		SetupURL: "https://console.hetzner.cloud/",
		SetupSteps: []string{
			"Make a new project that is only for Salvo.",
			"Open the project and go to Security > API tokens.",
			"Select Generate API token and choose Read & Write.",
			"Copy the token. Hetzner shows it only once.",
		},
		Billing:         provider.Billing{Unit: provider.BillHour, MinSeconds: 3600, StoppedIsBilled: true},
		DefaultLocation: "hel1",
		Currency:        currency,
		New:             func(creds provider.Credentials) (provider.Provider, error) { return New(creds) },
		Detect: func(context.Context) (provider.Credentials, string, bool) {
			home, _ := os.UserHomeDir()
			return detect(os.Getenv, home)
		},
	}
}

// Provider is one Hetzner Cloud project, reached with one API token.
type Provider struct {
	token string
	c     *hcloud.Client

	// pollEvery is the pause between two looks at a resource that changes.
	pollEvery time.Duration
	// shutdownGrace is how long StopServer waits for a clean shutdown before
	// it cuts the power.
	shutdownGrace time.Duration

	// The price list changes a few times per year at most, so one copy per
	// Provider value is enough.
	mu     sync.Mutex
	prices *priceList
	// open are the new volumes that EnsureVolume did not wait for.
	open []openVolume
}

type priceList struct {
	currency    string
	volumeGBMon float64
}

// New makes a provider from credentials. It does not call the network.
func New(creds provider.Credentials) (*Provider, error) {
	return newProvider(creds[credToken])
}

func newProvider(token string, opts ...hcloud.ClientOption) (*Provider, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, &apiError{
			msg:  "The Hetzner API token is missing. Make one in the Hetzner console under Security > API tokens, with Read & Write permission, and connect Hetzner again.",
			kind: provider.ErrUnauthorized,
		}
	}
	all := append([]hcloud.ClientOption{
		hcloud.WithToken(token),
		// The default client waits without an end for an answer.
		hcloud.WithHTTPClient(&http.Client{Timeout: 60 * time.Second}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: hcloud.ConstantBackoff(400 * time.Millisecond)}),
	}, opts...)
	return &Provider{
		token:         token,
		c:             hcloud.NewClient(all...),
		pollEvery:     time.Second,
		shutdownGrace: 60 * time.Second,
	}, nil
}

var _ provider.Provider = (*Provider)(nil)

func (p *Provider) Kind() provider.Kind { return provider.Hetzner }

// Check verifies the token with one small call.
//
// The Hetzner API does not tell which project a token belongs to. The account
// ID is therefore a short fingerprint of the token. It is stable as long as
// the token is the same, and the token cannot be found from it.
func (p *Provider) Check(ctx context.Context) (*provider.Account, error) {
	if _, _, err := p.c.Location.List(ctx, hcloud.LocationListOpts{ListOpts: hcloud.ListOpts{PerPage: 1}}); err != nil {
		return nil, explain(err, "check the Hetzner API token")
	}
	sum := sha256.Sum256([]byte("salvo-hetzner-account:" + p.token))
	return &provider.Account{
		ID:   "token-" + hex.EncodeToString(sum[:6]),
		Name: "Hetzner Cloud project",
	}, nil
}

// Locations lists the Hetzner locations: Europe first, then the USA, then Asia.
func (p *Provider) Locations(ctx context.Context) ([]provider.Location, error) {
	locs, err := p.c.Location.All(ctx)
	if err != nil {
		return nil, explain(err, "read the list of Hetzner locations")
	}
	out := make([]provider.Location, 0, len(locs))
	for _, l := range locs {
		out = append(out, provider.Location{
			ID:      l.Name,
			City:    l.City,
			Country: l.Country,
			Group:   locationGroup(l.NetworkZone),
		})
	}
	rank := map[string]int{"eu": 0, "us": 1, "asia": 2}
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].Group]
		rj, jok := rank[out[j].Group]
		if !iok {
			ri = 9
		}
		if !jok {
			rj = 9
		}
		return ri < rj
	})
	return out, nil
}

func locationGroup(zone hcloud.NetworkZone) string {
	z := string(zone)
	switch {
	case strings.HasPrefix(z, "eu-"):
		return "eu"
	case strings.HasPrefix(z, "us-"):
		return "us"
	case strings.HasPrefix(z, "ap-"):
		return "asia"
	}
	return ""
}

// Offers lists the server types that the location sells, with the price of
// that location and the stock that Hetzner reports for it.
func (p *Provider) Offers(ctx context.Context, location string) ([]provider.Offer, error) {
	// The price list says the currency. Ask for it at the same time; the call
	// below then finds it in the memory.
	prices := make(chan struct{})
	go func() { defer close(prices); _, _ = p.priceList(ctx) }()
	types, err := p.c.ServerType.All(ctx)
	<-prices
	if err != nil {
		return nil, explain(err, "read the Hetzner server types")
	}
	cur := currency
	if pl, err := p.priceList(ctx); err == nil && pl.currency != "" {
		cur = pl.currency
	} else if ctx.Err() != nil {
		return nil, explain(ctx.Err(), "read the Hetzner price list")
	}
	out := offersFor(types, location, cur)
	if len(out) == 0 {
		return nil, &apiError{msg: "Hetzner sells no server types in the location " + strconv.Quote(location) + ". Choose another location, for example " + descriptor().DefaultLocation + "."}
	}
	return out, nil
}

// offersFor turns Hetzner's server types into offers for one location.
//
// Stock is in server_types[].locations[].available. A type that the location
// does not list, or that is deprecated there, is not an offer.
func offersFor(types []*hcloud.ServerType, location, cur string) []provider.Offer {
	var out []provider.Offer
	for _, st := range types {
		if st == nil || st.IsDeprecated() {
			continue
		}
		var loc *hcloud.ServerTypeLocation
		for i := range st.Locations {
			if st.Locations[i].Location != nil && st.Locations[i].Location.Name == location {
				loc = &st.Locations[i]
				break
			}
		}
		if loc == nil || loc.IsDeprecated() {
			continue
		}
		var arch string
		switch st.Architecture {
		case hcloud.ArchitectureX86:
			arch = provider.ArchAMD64
		case hcloud.ArchitectureARM:
			arch = provider.ArchARM64
		default:
			continue
		}
		var hourly float64
		for _, pr := range st.Pricings {
			if pr.Location != nil && pr.Location.Name == location {
				hourly, _ = strconv.ParseFloat(pr.Hourly.Net, 64)
				break
			}
		}
		out = append(out, provider.Offer{
			Type:     st.Name,
			Arch:     arch,
			CPUs:     st.Cores,
			MemGB:    float64(st.Memory),
			DiskGB:   st.Disk,
			Hourly:   hourly,
			Currency: cur,
			// A type without a price cannot be ordered.
			Available: loc.Available && hourly > 0,
			Dedicated: st.CPUType == hcloud.CPUTypeDedicated,
			Family:    family(st.Name),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Hourly < out[j].Hourly })
	return out
}

// family is the letters at the start of a type name: "cpx" for "cpx22".
func family(name string) string {
	for i, r := range name {
		if r < 'a' || r > 'z' {
			return name[:i]
		}
	}
	return name
}

// VolumeMonthly is the price of one GB of volume per month, without tax.
// Hetzner has one volume price for all locations.
func (p *Provider) VolumeMonthly(ctx context.Context, _ string) (float64, error) {
	pl, err := p.priceList(ctx)
	if err != nil {
		return 0, explain(err, "read the Hetzner price list")
	}
	return pl.volumeGBMon, nil
}

func (p *Provider) priceList(ctx context.Context) (*priceList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.prices != nil {
		return p.prices, nil
	}
	pr, _, err := p.c.Pricing.Get(ctx)
	if err != nil {
		return nil, err
	}
	perGB, err := strconv.ParseFloat(pr.Volume.PerGBMonthly.Net, 64)
	if err != nil {
		return nil, errors.New("the price list holds no volume price")
	}
	p.prices = &priceList{currency: pr.Currency, volumeGBMon: perGB}
	return p.prices, nil
}

// SelfDestructSecrets returns the API token. Hetzner has no identity for a
// server, so the agent deletes its own server with the token:
//
//	DELETE https://api.hetzner.cloud/v1/servers/<id>
//
// where <id> comes from http://169.254.169.254/hetzner/v1/metadata/instance-id.
func (p *Provider) SelfDestructSecrets(context.Context) (map[string]string, error) {
	return map[string]string{credToken: p.token}, nil
}

// Foreign counts the servers and volumes of the project that Salvo did not
// make. Setup warns when there are any, because the token goes to each server.
func (p *Provider) Foreign(ctx context.Context) (int, error) {
	servers, err := p.c.Server.All(ctx)
	if err != nil {
		return 0, explain(err, "list the servers of the project")
	}
	volumes, err := p.c.Volume.All(ctx)
	if err != nil {
		return 0, explain(err, "list the volumes of the project")
	}
	n := 0
	for _, s := range servers {
		if !provider.IsManaged(s.Labels) {
			n++
		}
	}
	for _, v := range volumes {
		if !provider.IsManaged(v.Labels) {
			n++
		}
	}
	return n, nil
}

// Inventory lists every server, volume and image with the label managed-by=salvo.
func (p *Provider) Inventory(ctx context.Context) (*provider.Inventory, error) {
	sel := hcloud.ListOpts{LabelSelector: managedSelector}
	inv := &provider.Inventory{Servers: []provider.Server{}, Volumes: []provider.Volume{}, Images: []provider.Image{}}

	var (
		wg      sync.WaitGroup
		servers []*hcloud.Server
		volumes []*hcloud.Volume
		images  []*hcloud.Image
		errs    [3]error
	)
	wg.Go(func() {
		servers, errs[0] = p.c.Server.AllWithOpts(ctx, hcloud.ServerListOpts{ListOpts: sel})
	})
	wg.Go(func() {
		volumes, errs[1] = p.c.Volume.AllWithOpts(ctx, hcloud.VolumeListOpts{ListOpts: sel})
	})
	wg.Go(func() {
		images, errs[2] = p.c.Image.AllWithOpts(ctx, hcloud.ImageListOpts{ListOpts: sel, Type: []hcloud.ImageType{hcloud.ImageTypeSnapshot}})
	})
	wg.Wait()
	for i, what := range []string{"servers", "volumes", "images"} {
		if errs[i] != nil {
			return nil, explain(errs[i], "list the Salvo "+what)
		}
	}

	for _, s := range servers {
		if provider.IsManaged(s.Labels) {
			inv.Servers = append(inv.Servers, *toServer(s))
		}
	}
	for _, v := range volumes {
		if provider.IsManaged(v.Labels) {
			inv.Volumes = append(inv.Volumes, *p.toVolume(ctx, v))
		}
	}
	for _, i := range images {
		if provider.IsManaged(i.Labels) {
			inv.Images = append(inv.Images, *toImage(i))
		}
	}
	return inv, nil
}

// detect looks for a token that is already on this computer: first the
// environment variable HCLOUD_TOKEN, then the active context of the hcloud
// command line tool.
func detect(getenv func(string) string, home string) (provider.Credentials, string, bool) {
	if t := strings.TrimSpace(getenv("HCLOUD_TOKEN")); t != "" {
		return provider.Credentials{credToken: t}, "the environment variable HCLOUD_TOKEN", true
	}
	path := getenv("HCLOUD_CONFIG")
	if path == "" {
		if home == "" {
			return nil, "", false
		}
		path = filepath.Join(home, ".config", "hcloud", "cli.toml")
	}
	var cfg struct {
		ActiveContext string `toml:"active_context"`
		Contexts      []struct {
			Name  string `toml:"name"`
			Token string `toml:"token"`
		} `toml:"contexts"`
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return nil, "", false
	}
	active := cfg.ActiveContext
	if c := getenv("HCLOUD_CONTEXT"); c != "" {
		active = c
	}
	if active == "" {
		return nil, "", false
	}
	for _, c := range cfg.Contexts {
		if t := strings.TrimSpace(c.Token); c.Name == active && t != "" {
			return provider.Credentials{credToken: t}, "the hcloud CLI context '" + c.Name + "'", true
		}
	}
	return nil, "", false
}

// owned reports whether Salvo may change or delete a resource: its name
// starts with "salvo-" and it carries the label managed-by=salvo. Every call
// that changes something goes through this check.
func owned(name string, labels map[string]string) bool {
	return strings.HasPrefix(name, namePrefix) && provider.IsManaged(labels)
}

// notOurs is the error for a resource that has a Salvo name but that Salvo
// must not touch.
func notOurs(kind, name string) error {
	return &apiError{msg: "The " + kind + " " + strconv.Quote(name) + " is in this Hetzner project, but Salvo did not make it: it does not have the label " +
		managedSelector + " and a name that starts with " + strconv.Quote(namePrefix) + ". Salvo does not change it. Rename or delete it in the Hetzner console, or use another machine name."}
}

// checkName refuses to make a resource that Salvo could not delete later.
func checkName(kind, name string) error {
	if !strings.HasPrefix(name, namePrefix) || len(name) == len(namePrefix) {
		return &apiError{msg: "The " + kind + " name " + strconv.Quote(name) + " is not a Salvo name. Salvo makes only resources with a name that starts with " + strconv.Quote(namePrefix) + "."}
	}
	return nil
}

var errTimeout = errors.New("timed out")

// poll calls fn every pollEvery until fn returns true, fn fails, the timeout
// is over (errTimeout) or the context ends.
func (p *Provider) poll(ctx context.Context, timeout time.Duration, fn func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, err := fn()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return errTimeout
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.pollEvery):
		}
	}
}

// unlocked runs fn again while Hetzner answers "locked", which means that
// another action on the same resource still runs.
func (p *Provider) unlocked(ctx context.Context, fn func() error) error {
	var last error
	err := p.poll(ctx, 3*time.Minute, func() (bool, error) {
		last = fn()
		if hcloud.IsError(last, hcloud.ErrorCodeLocked) {
			return false, nil
		}
		return true, last
	})
	if errors.Is(err, errTimeout) {
		return last
	}
	return err
}

// wait blocks until the actions are done. A failed action is an error.
func (p *Provider) wait(ctx context.Context, actions ...*hcloud.Action) error {
	return p.c.Action.WaitFor(ctx, actions...)
}

func parseID(kind, id string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	if err != nil || n <= 0 {
		return 0, &apiError{msg: strconv.Quote(id) + " is not a Hetzner " + kind + " ID. A Hetzner ID is a number."}
	}
	return n, nil
}
