// Package gcp is the Google Cloud (Compute Engine) provider.
//
// How the Salvo model maps to Compute Engine:
//
//   - a location is a zone (europe-west4-a);
//   - a server is an instance with a 64 GB boot disk that is deleted with it;
//   - a volume is a zonal Balanced Persistent Disk (pd-balanced);
//   - an image is a global custom image.
//
// Every resource carries the labels from provider.Labels. Networks and
// firewall rules cannot carry labels on Google Cloud, so the two that Salvo
// makes carry a marker in their description instead.
//
// The ID of a server, a volume and an image is its name. Names are unique in
// a zone (servers, volumes) or in the project (images), and every call of the
// API takes the name.
//
// The package keeps no state on disk. A Provider keeps its API clients and
// the price list that it loaded in memory, and nothing else.
package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/provider"
	cloudbilling "google.golang.org/api/cloudbilling/v1"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
)

const (
	// FieldProject and FieldKey are the keys of provider.Credentials.
	FieldProject = "project_id"
	FieldKey     = "service_account_json"

	// DefaultZone is the location of a new machine.
	DefaultZone = "europe-west4-a"
	// SSHUser is the account that the keys open on a stock Ubuntu image. The
	// guest agent of Google makes it from the ssh-keys metadata and gives it
	// sudo without a password.
	SSHUser = "salvoadmin"

	// MetadataConfig is the metadata key under which the agent finds
	// ServerSpec.UserData.
	MetadataConfig = "salvo-config"

	// netTag is the network tag on every server. The firewall rule applies
	// to instances with this tag only.
	netTag       = "salvo"
	firewallName = "salvo-allow"
	// ownNetwork is the network that Salvo makes for its servers.
	ownNetwork = "salvo"
	// marker is in the description of the network and of the firewall rule
	// that Salvo made. These two kinds of resource cannot carry labels.
	marker = "managed-by=salvo"

	// homeDevice is the device name of the volume on a server. Linux shows
	// the disk as /dev/disk/by-id/google-salvo-home.
	homeDevice = "salvo-home"
	bootDevice = "salvo-boot"

	diskType   = "pd-balanced"
	bootDiskGB = 64

	stockImageProject = "ubuntu-os-cloud"
	stockImageAMD64   = "ubuntu-2404-lts-amd64"
	stockImageARM64   = "ubuntu-2404-lts-arm64"

	scopeCloudPlatform = "https://www.googleapis.com/auth/cloud-platform"
	// scopeCompute is the scope of the service account on a server that may
	// delete itself. A scope only limits what the account may do. The
	// account also needs a role that holds compute.instances.delete.
	scopeCompute = "https://www.googleapis.com/auth/compute"

	currency = "USD"
)

func init() { provider.Register(descriptor()) }

func descriptor() provider.Descriptor {
	return provider.Descriptor{
		Kind:    provider.GCP,
		Title:   "Google Cloud",
		Tagline: "Compute Engine. Charged by the second, many regions, Spot servers.",
		Fields: []provider.CredentialField{
			{
				Key:   FieldProject,
				Label: "Project ID",
				Help:  "The ID of the project, for example my-project-123456. It is not the project name and not the project number.",
			},
			{
				Key:       FieldKey,
				Label:     "Service account key (JSON)",
				Help:      "The content of the key file of a service account. Leave it empty to use the login of gcloud on this computer (Application Default Credentials).",
				Secret:    true,
				Optional:  true,
				Multiline: true,
			},
		},
		SetupURL: "https://console.cloud.google.com/iam-admin/serviceaccounts",
		SetupSteps: []string{
			"Make a new project that is only for Salvo, and connect it to a billing account. A Salvo server gets rights over the servers of its project.",
			"Turn on the Compute Engine API for the project.",
			"Make a service account and give it the roles Compute Admin and Service Account User.",
			"Open the service account, go to Keys, and make a new key of the type JSON.",
			"Paste the project ID and the content of the key file here.",
		},
		Billing:         provider.Billing{Unit: provider.BillSecond, MinSeconds: 60, StoppedIsBilled: false},
		DefaultLocation: DefaultZone,
		Currency:        currency,
		New:             New,
		Detect:          Detect,
	}
}

// Provider is one Google Cloud project.
type Provider struct {
	project string
	// key is the service account key, or nil for Application Default
	// Credentials.
	key []byte
	// computeOpts and billingOpts are extra client options. Tests use them
	// to point the clients at a local server.
	computeOpts []option.ClientOption
	billingOpts []option.ClientOption
	// poll is the pause between two looks at a resource that changes.
	poll time.Duration
	// catalogTimeout is the most time that the price list may take to load.
	catalogTimeout time.Duration

	mu         sync.Mutex
	computeSvc *compute.Service
	billingSvc *cloudbilling.APIService

	priceMu sync.Mutex
	// catalog is the price list from the Cloud Billing Catalog API. It is
	// loaded at most once per Provider. catalogErr says why it is missing.
	catalog     *catalog
	catalogErr  error
	catalogDone bool
}

var _ provider.Provider = (*Provider)(nil)

// New makes a provider from credentials. It does not call the network: the
// API clients are made at the first call that needs them.
func New(creds provider.Credentials) (provider.Provider, error) {
	return newProvider(creds)
}

func newProvider(creds provider.Credentials) (*Provider, error) {
	project := strings.TrimSpace(creds[FieldProject])
	key := strings.TrimSpace(creds[FieldKey])
	p := &Provider{poll: 2 * time.Second, catalogTimeout: 30 * time.Second}
	if key != "" {
		var k struct {
			Type      string `json:"type"`
			ProjectID string `json:"project_id"`
			Email     string `json:"client_email"`
			Key       string `json:"private_key"`
		}
		if err := json.Unmarshal([]byte(key), &k); err != nil {
			return nil, errors.New("The service account key is not valid JSON. Paste the whole content of the key file, from the first { to the last }.")
		}
		if k.Type != "service_account" || k.Email == "" || k.Key == "" {
			return nil, errors.New("This JSON is not a service account key. Make a key of the type JSON for a service account and paste the content of that file.")
		}
		if project == "" {
			project = k.ProjectID
		}
		p.key = []byte(key)
	}
	if project == "" {
		return nil, errors.New("The project ID is missing. Find it on the home page of the Google Cloud console.")
	}
	if strings.ContainsAny(project, "/ \t\n") {
		return nil, fmt.Errorf("%q is not a project ID. A project ID has lower case letters, digits and hyphens, for example my-project-123456.", project)
	}
	p.project = project
	return p, nil
}

func (p *Provider) Kind() provider.Kind { return provider.GCP }

// Project is the project ID that the provider works in.
func (p *Provider) Project() string { return p.project }

// clientOptions are the options of both API clients.
func (p *Provider) clientOptions(extra []option.ClientOption) []option.ClientOption {
	opts := []option.ClientOption{option.WithScopes(scopeCloudPlatform), option.WithUserAgent("salvo")}
	if p.key != nil {
		opts = append(opts, option.WithAuthCredentialsJSON(option.ServiceAccount, p.key))
	}
	return append(opts, extra...)
}

// compute returns the Compute Engine client and makes it at the first call.
func (p *Provider) compute(ctx context.Context) (*compute.Service, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.computeSvc != nil {
		return p.computeSvc, nil
	}
	// The client outlives this call, so it must not die with this context.
	svc, err := compute.NewService(context.WithoutCancel(ctx), p.clientOptions(p.computeOpts)...)
	if err != nil {
		return nil, p.fail(err, "log in")
	}
	p.computeSvc = svc
	return svc, nil
}

// billing returns the Cloud Billing client, which reads the public price list.
func (p *Provider) billing(ctx context.Context) (*cloudbilling.APIService, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.billingSvc != nil {
		return p.billingSvc, nil
	}
	svc, err := cloudbilling.NewService(context.WithoutCancel(ctx), p.clientOptions(p.billingOpts)...)
	if err != nil {
		return nil, err
	}
	p.billingSvc = svc
	return svc, nil
}

// Check verifies the credentials with one read of the project.
func (p *Provider) Check(ctx context.Context) (*provider.Account, error) {
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	proj, err := svc.Projects.Get(p.project).Fields("name").Context(ctx).Do()
	if err != nil {
		if isNotFound(err) {
			return nil, &userError{
				msg:  fmt.Sprintf("Google Cloud has no project with the ID %s, or this account may not see it. Check the project ID. It is not the project name and not the project number.", p.project),
				kind: provider.ErrUnauthorized,
			}
		}
		return nil, p.fail(err, "read the project "+p.project)
	}
	name := proj.Name
	if name == "" {
		name = p.project
	}
	return &provider.Account{ID: p.project, Name: name}, nil
}

// CapturePrep is empty: Compute Engine makes an image from a stopped disk
// and needs no command on the server.
func (p *Provider) CapturePrep() string { return "" }

// SelfDestructSecrets returns nil. A server with ServerSpec.SelfDestruct runs
// as the default compute service account with the compute scope. The agent
// gets a token from the metadata server and deletes its own instance with
// it. docs/notes/gcp.md has the exact calls.
func (p *Provider) SelfDestructSecrets(ctx context.Context) (map[string]string, error) {
	return nil, nil
}

// zone checks a location and returns it. A location is a zone.
func zoneOf(location string) (string, error) {
	z := strings.TrimSpace(location)
	if z == "" {
		return "", errors.New("The location is missing. On Google Cloud a location is a zone, for example " + DefaultZone + ".")
	}
	if strings.Count(z, "-") < 2 || strings.ContainsAny(z, "/ ") {
		if strings.Count(z, "-") == 1 {
			return "", fmt.Errorf("%s is a region. On Google Cloud a location is a zone, for example %s-a.", z, z)
		}
		return "", fmt.Errorf("%q is not a zone. On Google Cloud a location is a zone, for example %s.", z, DefaultZone)
	}
	return z, nil
}

// regionOf cuts the zone letter: europe-west4-a is in europe-west4.
func regionOf(zone string) string {
	if i := strings.LastIndex(zone, "-"); i > 0 {
		return zone[:i]
	}
	return zone
}

// last returns the last part of a resource URL. The API returns full URLs
// (https://www.googleapis.com/compute/v1/projects/p/zones/z/disks/d) where a
// request may hold a name, so the code compares names and never whole URLs.
func last(url string) string {
	url = strings.TrimRight(url, "/")
	if i := strings.LastIndex(url, "/"); i >= 0 {
		return url[i+1:]
	}
	return url
}

func (p *Provider) zonal(zone, kind, name string) string {
	return "projects/" + p.project + "/zones/" + zone + "/" + kind + "/" + name
}

func (p *Provider) global(kind, name string) string {
	return "projects/" + p.project + "/global/" + kind + "/" + name
}

// parseTime reads a creationTimestamp (RFC 3339 with a zone offset).
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// sleep waits and stops early when the context ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func ptr[T any](v T) *T { return &v }
