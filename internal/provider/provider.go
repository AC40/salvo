// Package provider is the contract between Salvo's engine and a cloud.
//
// The engine knows one model for every cloud:
//
//   - an image: the operating system and system packages, with no secrets;
//   - a volume: a network disk that holds /home and outlives every server;
//   - a server: rented compute that is created at `salvo up` and deleted at
//     `salvo down`. Nothing of value lives on its own disk.
//
// A provider turns that model into API calls. It holds no state of its own and
// stores nothing on disk. Every resource it creates carries the labels from
// Labels, and a provider must never change or delete a resource that does not
// carry LabelManaged.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"
)

// Kind names a cloud.
type Kind string

const (
	Hetzner Kind = "hetzner"
	Azure   Kind = "azure"
	GCP     Kind = "gcp"
	Fake    Kind = "fake"
	// Existing is not a cloud: it marks a server that the user had before
	// and added with `salvo add`. No provider is registered for it.
	Existing Kind = "existing"
)

// Labels on every resource. Hetzner and GCP call them labels, Azure calls them
// tags. Keys and values are lower case letters, digits and hyphens, so that
// they are legal on all three.
const (
	LabelManaged = "managed-by"    // always "salvo"
	LabelMachine = "salvo-machine" // the machine name from the config
	LabelRole    = "salvo-role"    // server, volume, image or builder
	LabelArch    = "salvo-arch"    // amd64 or arm64, on images
	LabelRecipe  = "salvo-recipe"  // hash of the image recipe, on images

	RoleServer  = "server"
	RoleVolume  = "volume"
	RoleImage   = "image"
	RoleBuilder = "builder"
)

// Scope keeps a second Salvo apart from the first one in the same cloud
// account. It comes from the environment variable SALVO_SCOPE and is empty in
// normal use. With a scope, everything carries another managed-by label, so
// the two never see, use or delete each other's servers, volumes and images.
// It is for tests in an account that holds real machines. Only the Hetzner
// provider gives its shared firewall a scoped name too.
var Scope = scopeOf(os.Getenv("SALVO_SCOPE"))

// ManagedValue is the value of LabelManaged on everything that Salvo makes.
var ManagedValue = scoped("salvo")

func scopeOf(v string) string {
	if len(v) == 0 || len(v) > 12 {
		return ""
	}
	for _, r := range v {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return ""
		}
	}
	return v
}

// scoped adds the scope to a name: "salvo", or "salvo-t1" in the scope t1.
func scoped(name string) string {
	if Scope == "" {
		return name
	}
	return name + "-" + Scope
}

// ScopedName is the name of a thing that all machines of an account share,
// such as the firewall.
func ScopedName(name string) string { return scoped(name) }

const (
	ArchAMD64 = "amd64"
	ArchARM64 = "arm64"
)

// ErrNotFound is returned by Get and Delete calls for a resource that does not exist.
var ErrNotFound = errors.New("not found")

// ErrNoCapacity means the cloud has no stock of the asked type in the asked
// location right now. The engine then tries the next offer.
var ErrNoCapacity = errors.New("no capacity")

// ErrUnauthorized means the credentials are wrong, expired, or lack a permission.
var ErrUnauthorized = errors.New("unauthorized")

// Credentials are the secret and non-secret fields of one account, keyed by
// CredentialField.Key. The engine reads them from the keychain.
type Credentials map[string]string

// CredentialField describes one input of the "connect a provider" form.
type CredentialField struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional,omitempty"`
	// Multiline is true for a pasted file, for example a service account key.
	Multiline bool `json:"multiline,omitempty"`
}

// BillingUnit is the step in which a cloud charges for a server.
type BillingUnit string

const (
	// BillHour: each started hour is charged in full, counted from the
	// creation of the server (Hetzner). An idle server is deleted only at the
	// end of a paid hour, because an earlier delete saves nothing.
	BillHour BillingUnit = "hour"
	// BillSecond: charged by the second, sometimes with a minimum (Azure, GCP).
	// An idle server is deleted as soon as the idle time is over.
	BillSecond BillingUnit = "second"
)

// Billing describes how a cloud charges.
type Billing struct {
	Unit BillingUnit `json:"unit"`
	// MinSeconds is the least time that is charged for one server.
	MinSeconds int `json:"min_seconds,omitempty"`
	// StoppedIsBilled is true when a server that is switched off still costs
	// the full price (Hetzner). Salvo deletes servers on every cloud, so this
	// is for the documentation and for `salvo doctor`.
	StoppedIsBilled bool `json:"stopped_is_billed"`
}

// Descriptor is the static description of a provider kind. It needs no
// credentials, so the onboarding can show it before any login.
type Descriptor struct {
	Kind  Kind   `json:"kind"`
	Title string `json:"title"`
	// Tagline is one short line for the provider picker.
	Tagline string            `json:"tagline"`
	Fields  []CredentialField `json:"fields"`
	// SetupURL opens the page where the user makes the credentials.
	SetupURL string `json:"setup_url"`
	// SetupSteps are short instructions, in order, for that page.
	SetupSteps      []string `json:"setup_steps"`
	Billing         Billing  `json:"billing"`
	DefaultLocation string   `json:"default_location"`
	Currency        string   `json:"currency"`

	// New makes a provider from credentials. It must not call the network.
	New func(creds Credentials) (Provider, error) `json:"-"`
	// Detect looks for credentials that are already on this computer: an
	// environment variable, a CLI login, a config file. It returns false when
	// it finds none. It may call the network to complete what it found.
	Detect func(ctx context.Context) (Credentials, string, bool) `json:"-"`
}

// Account is what Check returns for working credentials.
type Account struct {
	// ID is stable for the account, for example a project or subscription ID.
	ID string `json:"id"`
	// Name is what the user calls it.
	Name string `json:"name"`
}

// Location is a place where servers and volumes can be made. For Hetzner it is
// a location (hel1), for Azure a region (westeurope), for GCP a zone
// (europe-west4-a). A server and its volume are always in the same location.
type Location struct {
	ID      string `json:"id"`
	City    string `json:"city"`
	Country string `json:"country"` // ISO 3166-1 alpha-2
	// Group is the wider area, for sorting: eu, us, asia, and so on.
	Group string `json:"group,omitempty"`
}

// Offer is one server type in one location, with its price.
type Offer struct {
	Type string `json:"type"`
	Arch string `json:"arch"`
	CPUs int    `json:"cpus"`
	// MemGB is the memory in GiB.
	MemGB float64 `json:"mem_gb"`
	// DiskGB is the size of the server's own disk. 0 when the provider
	// chooses it at creation.
	DiskGB int `json:"disk_gb"`
	// Hourly is the on-demand price per hour, without tax, in Currency.
	Hourly float64 `json:"hourly"`
	// SpotHourly is the price per hour as a spot or preemptible server, or 0
	// when the type has none.
	SpotHourly float64 `json:"spot_hourly,omitempty"`
	Currency   string  `json:"currency"`
	// Available is false when the cloud reports no stock or a restriction.
	Available bool `json:"available"`
	// Dedicated is true for types with dedicated cores.
	Dedicated bool `json:"dedicated,omitempty"`
	// Family groups types, for example "cpx" or "Dsv5".
	Family string `json:"family,omitempty"`
	// GPU names the graphics card, when the type has one.
	GPU string `json:"gpu,omitempty"`
}

// Image is a saved system disk that servers start from.
type Image struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Arch string `json:"arch"`
	// Location is empty when the image works in every location.
	Location string    `json:"location,omitempty"`
	Recipe   string    `json:"recipe"`
	Created  time.Time `json:"created"`
	SizeGB   float64   `json:"size_gb"`
	// DiskGB is the smallest system disk that a server needs to start from
	// this image, or 0 when every server type works. On Hetzner a snapshot
	// keeps the disk size of the server it was taken from.
	DiskGB int               `json:"disk_gb,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

// Volume is the disk that holds /home.
type Volume struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Location string            `json:"location"`
	SizeGB   int               `json:"size_gb"`
	Machine  string            `json:"machine"`
	Attached string            `json:"attached_to,omitempty"` // server ID, or empty
	Created  time.Time         `json:"created"`
	Monthly  float64           `json:"monthly,omitempty"` // price per month, without tax
	Labels   map[string]string `json:"labels,omitempty"`
	// DeviceHints are paths where the disk shows up on a server, most likely
	// first, for example /dev/disk/by-id/scsi-0HC_Volume_123.
	DeviceHints []string `json:"device_hints,omitempty"`
}

// VolumeSpec asks for a volume. The volume is created empty, with no file
// system. The agent on the server formats an empty volume at the first boot.
type VolumeSpec struct {
	Name     string
	Location string
	SizeGB   int
	Machine  string
	// Async lets EnsureVolume return as soon as CreateServer can use the new
	// volume, before everything about it is done. The caller then calls
	// Settle when the provider has it (see Settler). A provider may ignore it.
	Async bool
}

// ServerStatus is the life cycle state of a server.
type ServerStatus string

const (
	ServerStarting ServerStatus = "starting"
	ServerRunning  ServerStatus = "running"
	ServerStopping ServerStatus = "stopping"
	ServerStopped  ServerStatus = "stopped"
	ServerUnknown  ServerStatus = "unknown"
)

// Server is rented compute.
type Server struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Machine  string            `json:"machine"`
	Role     string            `json:"role"`
	Location string            `json:"location"`
	Type     string            `json:"type"`
	Arch     string            `json:"arch"`
	Status   ServerStatus      `json:"status"`
	PublicIP string            `json:"public_ip"`
	Created  time.Time         `json:"created"`
	Spot     bool              `json:"spot,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	// SSHUser is the account that the given keys open on a stock image: root
	// on Hetzner, an admin user with sudo on Azure and GCP. On a Salvo image
	// the agent also opens root for the same keys.
	SSHUser string `json:"ssh_user"`
	// SSHPort is the SSH port when it is not 22.
	SSHPort int `json:"ssh_port,omitempty"`
}

// ServerSpec asks for a server.
type ServerSpec struct {
	// Name is the full resource name, for example "salvo-dev".
	Name     string
	Machine  string
	Role     string // RoleServer or RoleBuilder
	Location string
	Type     string
	Arch     string
	// Image is the Salvo image to start from. Nil means the stock Ubuntu
	// 24.04 LTS image of the cloud, for the given Arch.
	Image *Image
	// VolumeID is the volume to attach, or empty.
	VolumeID string
	// AuthorizedKeys are public keys, in authorized_keys format.
	AuthorizedKeys []string
	// UserData is the machine config for the agent, a JSON document. The
	// provider must pass it through unchanged, so that the server can read it
	// from the metadata service of the cloud. It holds no secrets.
	UserData []byte
	Spot     bool
	// SelfDestruct asks the provider to give the server the right to delete
	// itself, when the cloud has a way to do that without a stored secret
	// (a managed identity on Azure, a service account on GCP).
	SelfDestruct bool
}

// ImageSpec asks for an image from a server.
type ImageSpec struct {
	Name   string
	Arch   string
	Recipe string
	// Live is true when the server still runs and its disk is read-only, so
	// that the image is whole. Only a LiveCapturer gets it.
	Live bool
}

// Inventory is everything in the account that carries LabelManaged.
type Inventory struct {
	Servers []Server `json:"servers"`
	Volumes []Volume `json:"volumes"`
	Images  []Image  `json:"images"`
}

// Provider is one account at one cloud.
//
// All methods are safe to call again after a failure. A Get call returns
// ErrNotFound for a missing resource. A Delete call for a missing resource
// returns nil.
type Provider interface {
	Kind() Kind

	// Check verifies the credentials with one cheap call.
	Check(ctx context.Context) (*Account, error)

	// Locations lists where servers can be made, nearest or most common first.
	Locations(ctx context.Context) ([]Location, error)

	// Offers lists the server types of a location with prices and stock.
	Offers(ctx context.Context, location string) ([]Offer, error)

	// VolumeMonthly is the price of one GB of volume per month, without tax.
	VolumeMonthly(ctx context.Context, location string) (float64, error)

	// Prepare makes what servers in the location need and what is shared
	// between machines: a resource group, a network, a firewall that lets in
	// SSH (tcp 22), Tailscale (udp 41641) and ping, an identity for
	// SelfDestruct. It makes nothing that costs money while no server runs.
	Prepare(ctx context.Context, location string) error

	// EnsureVolume returns the volume with that name, and makes it when it
	// is missing. The second result is true when the call made it. An
	// existing volume is never resized or changed here.
	EnsureVolume(ctx context.Context, spec VolumeSpec) (*Volume, bool, error)
	GetVolume(ctx context.Context, name, location string) (*Volume, error)
	// ResizeVolume grows a volume. Clouds cannot shrink one.
	ResizeVolume(ctx context.Context, name, location string, sizeGB int) error
	// DeleteVolume deletes the volume and all data on it.
	DeleteVolume(ctx context.Context, name, location string) error

	// CreateServer makes a server and returns when it has a public address.
	// It does not wait for SSH. It returns ErrNoCapacity when the type has no
	// stock, so that the engine can try another offer.
	CreateServer(ctx context.Context, spec ServerSpec) (*Server, error)
	GetServer(ctx context.Context, name, location string) (*Server, error)
	// StopServer switches the server off and waits until it is off. It is
	// used before CaptureImage.
	StopServer(ctx context.Context, name, location string) error
	// DeleteServer deletes the server and everything that was made with it
	// (system disk, address, network interface). It detaches the volume
	// first and never deletes the volume. It waits until the volume is free.
	DeleteServer(ctx context.Context, name, location string) error

	// CapturePrep is a shell command that the engine runs as root on a
	// builder before StopServer and CaptureImage, or "" when the cloud needs
	// none. Azure needs the guest agent to deprovision the system.
	CapturePrep() string
	// CaptureImage saves the system disk of a stopped server as an image.
	CaptureImage(ctx context.Context, serverName, location string, spec ImageSpec) (*Image, error)
	// Images lists the Salvo images that servers in the location can use.
	Images(ctx context.Context, location string) ([]Image, error)
	DeleteImage(ctx context.Context, id string) error

	// SelfDestructSecrets returns what the agent needs to delete its own
	// server, as key and value pairs, or nil when SelfDestruct on the
	// ServerSpec is enough. The engine sends them over SSH and the agent
	// keeps them on the volume, readable by root only.
	SelfDestructSecrets(ctx context.Context) (map[string]string, error)

	// Inventory lists every Salvo resource in the account.
	Inventory(ctx context.Context) (*Inventory, error)
}

// The interfaces below are optional. The engine asks for them with a type
// assertion, and takes the plain way when a provider does not have one.

// StockStarter is a provider whose own Ubuntu image can become a machine
// without a Salvo image: the engine then starts the first server at once and
// builds the image later. StockUserData wraps the machine config, so that the
// server opens SSH as early in its boot as it can.
type StockStarter interface {
	StockUserData(machine []byte, authorizedKeys []string) []byte
}

// Settler finishes work that a call with an Async option left open.
type Settler interface {
	Settle(ctx context.Context) error
}

// LiveCapturer is a provider that can save the disk of a server that runs. A
// build server then never has to be switched off, so its own deadline can
// always delete it.
type LiveCapturer interface {
	LiveCapture() bool
}

// Ranger measures how far each location is from this computer.
type Ranger interface {
	// Distances returns the time of one round trip. A location that did not
	// answer is missing.
	Distances(ctx context.Context, locations []Location) map[string]time.Duration
}

// Labels builds the label set for a resource.
func Labels(machine, role string, extra ...string) map[string]string {
	l := map[string]string{LabelManaged: ManagedValue, LabelRole: role}
	if machine != "" {
		l[LabelMachine] = machine
	}
	for i := 0; i+1 < len(extra); i += 2 {
		l[extra[i]] = extra[i+1]
	}
	return l
}

// IsManaged reports whether a label set belongs to Salvo.
func IsManaged(labels map[string]string) bool { return labels[LabelManaged] == ManagedValue }

// Resource names. Every cloud accepts lower case letters, digits and hyphens.
func ServerName(machine string) string    { return "salvo-" + machine }
func VolumeName(machine string) string    { return "salvo-" + machine + "-home" }
func BuilderName(arch string) string      { return scoped("salvo") + "-builder-" + arch }
func ImageName(arch, stamp string) string { return "salvo-image-" + arch + "-" + stamp }

var (
	regMu sync.RWMutex
	reg   = map[Kind]Descriptor{}
)

// Register adds a provider kind. Provider packages call it from init.
func Register(d Descriptor) {
	regMu.Lock()
	defer regMu.Unlock()
	reg[d.Kind] = d
}

// Describe returns the descriptor of a kind.
func Describe(k Kind) (Descriptor, error) {
	regMu.RLock()
	defer regMu.RUnlock()
	d, ok := reg[k]
	if !ok {
		return Descriptor{}, fmt.Errorf("unknown provider %q", k)
	}
	return d, nil
}

// Kinds lists the registered kinds in a fixed order. The fake provider is
// listed only when includeFake is true.
func Kinds(includeFake bool) []Descriptor {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]Descriptor, 0, len(reg))
	for _, d := range reg {
		if d.Kind == Fake && !includeFake {
			continue
		}
		out = append(out, d)
	}
	order := map[Kind]int{Hetzner: 0, Azure: 1, GCP: 2, Fake: 9}
	sort.Slice(out, func(i, j int) bool { return order[out[i].Kind] < order[out[j].Kind] })
	return out
}
