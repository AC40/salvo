// Package azure is the Microsoft Azure provider of Salvo.
//
// How the Salvo model maps to Azure:
//
//   - Everything lives in one resource group named "salvo". The group and
//     every resource in it carry the tag managed-by=salvo.
//   - A location is an Azure region, for example "swedencentral".
//   - A server is a virtual machine with one network interface, one Standard
//     static public IPv4 address and one 64 GB system disk. All three have the
//     delete option "Delete", so one delete of the machine removes them.
//   - A volume is a Premium SSD managed disk, attached at LUN 0 with the
//     delete option "Detach".
//   - An image is a managed image (Microsoft.Compute/images) of a generalized
//     machine. A managed image works only in its own region.
//   - Self-destruct uses a user-assigned managed identity named
//     "salvo-selfdestruct" that holds a role on the resource group.
//
// docs/notes/azure.md holds what was verified on a real subscription.
package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/authorization/armauthorization/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/msi/armmsi"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions"

	"github.com/AC40/salvo/internal/provider"
)

const (
	// GroupName is the one resource group that holds everything Salvo makes.
	GroupName = "salvo"
	// IdentityName is the managed identity that lets a server delete itself.
	IdentityName = "salvo-selfdestruct"
	// AdminUser is the account that the authorized keys open on a stock image.
	AdminUser = "salvoadmin"
	// DefaultLocation has the widest stock of current sizes for a new
	// subscription. West Europe and North Europe refuse many sizes to
	// subscriptions that have no history there (checked in December 2026).
	DefaultLocation = "swedencentral"

	// osDiskGB is the size of the system disk of every server.
	osDiskGB = 64

	// Credential keys.
	keySubscription = "subscription_id"
	keyTenant       = "tenant_id"
	keyClient       = "client_id"
	keySecret       = "client_secret"

	// pollEvery is how often Salvo asks Azure about a long operation. The
	// SDK default is 30 seconds, which makes `salvo up` feel slow.
	pollEvery = 2 * time.Second
)

func init() { provider.Register(descriptor()) }

func descriptor() provider.Descriptor {
	return provider.Descriptor{
		Kind:    provider.Azure,
		Title:   "Microsoft Azure",
		Tagline: "Billed by the second. Many regions and sizes, x86 and ARM, Spot prices.",
		Fields: []provider.CredentialField{
			{Key: keySubscription, Label: "Subscription ID", Help: "The ID of the subscription that pays for the servers. `az account show --query id -o tsv` prints it."},
			{Key: keyTenant, Label: "Tenant ID", Help: "Only for an app registration. Leave empty to use the login of the Azure CLI.", Optional: true},
			{Key: keyClient, Label: "Client ID", Help: "The application (client) ID of the app registration.", Optional: true},
			{Key: keySecret, Label: "Client secret", Help: "A client secret of the app registration.", Secret: true, Optional: true},
		},
		SetupURL: "https://portal.azure.com/",
		SetupSteps: []string{
			"The easy way: install the Azure CLI (https://aka.ms/azure-cli) and run `az login`. Salvo then finds your subscription by itself.",
			"The other way, without the Azure CLI: in the portal, open Microsoft Entra ID, then App registrations, and make a new registration. Copy its tenant ID and client ID.",
			"In the registration, open Certificates & secrets and make a client secret. Copy the value.",
			"Open your subscription, then Access control (IAM), and give the registration the role Owner. Or run Salvo once with your own login so that it makes the resource group `salvo`, and give the registration the roles Contributor and User Access Administrator on that group only.",
			"Paste the subscription ID, tenant ID, client ID and client secret here.",
		},
		Billing:         provider.Billing{Unit: provider.BillSecond, MinSeconds: 60, StoppedIsBilled: false},
		DefaultLocation: DefaultLocation,
		Currency:        "USD",
		New:             func(c provider.Credentials) (provider.Provider, error) { return New(c) },
		Detect:          detect,
	}
}

// Provider is one Azure subscription.
type Provider struct {
	sub string

	groups    *armresources.ResourceGroupsClient
	resources *armresources.Client
	rps       *armresources.ProvidersClient
	subs      *armsubscriptions.Client
	vms       *armcompute.VirtualMachinesClient
	disks     *armcompute.DisksClient
	images    *armcompute.ImagesClient
	skus      *armcompute.ResourceSKUsClient
	usage     *armcompute.UsageClient
	vnets     *armnetwork.VirtualNetworksClient
	nsgs      *armnetwork.SecurityGroupsClient
	nics      *armnetwork.InterfacesClient
	ips       *armnetwork.PublicIPAddressesClient
	ids       *armmsi.UserAssignedIdentitiesClient
	roles     *armauthorization.RoleAssignmentsClient

	// prices is the client for the public price list. It needs no login.
	prices   *http.Client
	priceURL string

	// The caches live as long as the provider value. Nothing goes to disk.
	mu         sync.Mutex
	progress   func(msg string)
	catalogs   map[string]*catalog
	diskPrices map[string]diskPriceEntry
}

var guidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// New makes a provider from credentials. It does not call the network.
func New(c provider.Credentials) (*Provider, error) {
	sub := strings.TrimSpace(c[keySubscription])
	if sub == "" {
		return nil, userErr(nil, "The Azure subscription ID is missing. Run `az account show --query id -o tsv` to see it, and connect Azure again.")
	}
	if !guidRE.MatchString(sub) {
		return nil, userErr(nil, "The Azure subscription ID must look like 00000000-0000-0000-0000-000000000000. Run `az account show --query id -o tsv` to see yours.")
	}
	tenant, client, secret := strings.TrimSpace(c[keyTenant]), strings.TrimSpace(c[keyClient]), strings.TrimSpace(c[keySecret])

	var inner azcore.TokenCredential
	var source string
	var err error
	switch {
	case secret != "":
		if tenant == "" || client == "" {
			return nil, userErr(nil, "A client secret needs the tenant ID and the client ID of the same app registration. Fill in all three, or leave all three empty to use the login of the Azure CLI.")
		}
		inner, err = azidentity.NewClientSecretCredential(tenant, client, secret, nil)
		source = "the app registration"
	case tenant != "" && client != "":
		return nil, userErr(nil, "The client secret is missing. Fill it in, or leave the tenant ID and the client ID empty to use the login of the Azure CLI.")
	default:
		inner, err = azidentity.NewAzureCLICredential(&azidentity.AzureCLICredentialOptions{Subscription: sub, TenantID: tenant})
		source = "the Azure CLI"
	}
	if err != nil {
		return nil, userErr(provider.ErrUnauthorized, "Salvo could not use the Azure credentials: "+firstLine(err.Error()))
	}
	return newWithCredential(sub, &cachedCredential{inner: inner, source: source}, nil)
}

// newWithCredential builds the clients. Tests pass their own transport.
func newWithCredential(sub string, cred azcore.TokenCredential, transport policy.Transporter) (*Provider, error) {
	opts := &arm.ClientOptions{
		// Salvo registers resource providers itself, in Prepare, and says so.
		// The SDK must not do it behind the user's back.
		DisableRPRegistration: true,
	}
	opts.Telemetry.ApplicationID = "salvo"
	opts.Retry.MaxRetries = 4
	if transport != nil {
		opts.Transport = transport
	}
	p := &Provider{
		sub:        sub,
		prices:     &http.Client{Timeout: 40 * time.Second},
		priceURL:   retailPricesURL,
		catalogs:   map[string]*catalog{},
		diskPrices: map[string]diskPriceEntry{},
	}
	var err error
	must := func(e error) {
		if err == nil && e != nil {
			err = e
		}
	}
	var e error
	p.groups, e = armresources.NewResourceGroupsClient(sub, cred, opts)
	must(e)
	p.resources, e = armresources.NewClient(sub, cred, opts)
	must(e)
	p.rps, e = armresources.NewProvidersClient(sub, cred, opts)
	must(e)
	p.subs, e = armsubscriptions.NewClient(cred, opts)
	must(e)
	p.vms, e = armcompute.NewVirtualMachinesClient(sub, cred, opts)
	must(e)
	p.disks, e = armcompute.NewDisksClient(sub, cred, opts)
	must(e)
	p.images, e = armcompute.NewImagesClient(sub, cred, opts)
	must(e)
	p.skus, e = armcompute.NewResourceSKUsClient(sub, cred, opts)
	must(e)
	p.usage, e = armcompute.NewUsageClient(sub, cred, opts)
	must(e)
	p.vnets, e = armnetwork.NewVirtualNetworksClient(sub, cred, opts)
	must(e)
	p.nsgs, e = armnetwork.NewSecurityGroupsClient(sub, cred, opts)
	must(e)
	p.nics, e = armnetwork.NewInterfacesClient(sub, cred, opts)
	must(e)
	p.ips, e = armnetwork.NewPublicIPAddressesClient(sub, cred, opts)
	must(e)
	p.ids, e = armmsi.NewUserAssignedIdentitiesClient(sub, cred, opts)
	must(e)
	p.roles, e = armauthorization.NewRoleAssignmentsClient(sub, cred, opts)
	must(e)
	if err != nil {
		return nil, userErr(nil, "Salvo could not set up the Azure client: "+firstLine(err.Error()))
	}
	return p, nil
}

// Kind names the cloud.
func (p *Provider) Kind() provider.Kind { return provider.Azure }

// SubscriptionID is the subscription this provider works in.
func (p *Provider) SubscriptionID() string { return p.sub }

// Check verifies the credentials with one cheap call.
func (p *Provider) Check(ctx context.Context) (*provider.Account, error) {
	res, err := p.subs.Get(ctx, p.sub, nil)
	if err != nil {
		if isNotFound(err) {
			return nil, userErr(provider.ErrUnauthorized, "Azure does not show the subscription "+p.sub+" to this login. Check the subscription ID, and check that you are logged in to the right account (`az account show`).")
		}
		return nil, translate(err, "read the subscription")
	}
	acc := &provider.Account{ID: p.sub, Name: p.sub}
	if res.DisplayName != nil && *res.DisplayName != "" {
		acc.Name = *res.DisplayName
	}
	if res.State != nil && *res.State != armsubscriptions.SubscriptionStateEnabled {
		return nil, userErr(provider.ErrUnauthorized, "The Azure subscription "+acc.Name+" is "+strings.ToLower(string(*res.State))+", so it cannot make servers. Enable it in the Azure portal, or choose another subscription.")
	}
	return acc, nil
}

// SelfDestructSecrets returns nil: a server deletes itself with its managed
// identity, and no secret is stored anywhere.
func (p *Provider) SelfDestructSecrets(ctx context.Context) (map[string]string, error) {
	return nil, nil
}

// detect looks for a login of the Azure CLI.
func detect(ctx context.Context) (provider.Credentials, string, bool) {
	path, err := exec.LookPath("az")
	if err != nil {
		return nil, "", false
	}
	if creds, source, ok, sure := activeSubscription(os.Getenv, os.UserHomeDir); sure {
		return creds, source, ok
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "account", "show", "-o", "json").Output()
	if err != nil {
		return nil, "", false
	}
	return parseAccountShow(out)
}

// activeSubscription reads the active subscription from the profile file of
// the Azure CLI. That is what `az account show` prints, without the second
// that `az` needs to start. sure is false when the file is not clear, for
// example for a login to another cloud than the public one: then ask `az`.
func activeSubscription(getenv func(string) string, home func() (string, error)) (creds provider.Credentials, source string, ok, sure bool) {
	dir := getenv("AZURE_CONFIG_DIR")
	if dir == "" {
		h, err := home()
		if err != nil {
			return nil, "", false, false
		}
		dir = filepath.Join(h, ".azure")
	}
	data, err := os.ReadFile(filepath.Join(dir, "azureProfile.json"))
	if errors.Is(err, os.ErrNotExist) {
		// `az login` makes the file. Nobody has signed in here.
		return nil, "", false, true
	}
	var profile struct {
		Subscriptions []json.RawMessage `json:"subscriptions"`
	}
	// The Azure CLI writes a byte order mark.
	if err != nil || json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &profile) != nil {
		return nil, "", false, false
	}
	if len(profile.Subscriptions) == 0 {
		return nil, "", false, true
	}
	var active json.RawMessage
	for _, raw := range profile.Subscriptions {
		var s struct {
			IsDefault   bool   `json:"isDefault"`
			Environment string `json:"environmentName"`
		}
		if json.Unmarshal(raw, &s) != nil || !s.IsDefault {
			continue
		}
		if active != nil || s.Environment != "AzureCloud" {
			return nil, "", false, false
		}
		active = raw
	}
	if active == nil {
		return nil, "", false, false
	}
	creds, source, ok = parseAccountShow(active)
	return creds, source, ok, ok
}

func parseAccountShow(out []byte) (provider.Credentials, string, bool) {
	var acc struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(out, &acc); err != nil || !guidRE.MatchString(acc.ID) {
		return nil, "", false
	}
	name := acc.Name
	if name == "" {
		name = acc.ID
	}
	return provider.Credentials{keySubscription: acc.ID}, "the Azure CLI login (" + name + ")", true
}

// cachedCredential shares one token between all clients. Without it every
// client would start the `az` program once, and that takes about a second
// each time.
type cachedCredential struct {
	inner  azcore.TokenCredential
	source string

	mu     sync.Mutex
	tokens map[string]azcore.AccessToken
}

func (c *cachedCredential) GetToken(ctx context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	key := strings.Join(o.Scopes, " ") + "|" + o.TenantID + "|" + o.Claims
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.tokens[key]; ok && time.Until(t.ExpiresOn) > 5*time.Minute {
		return t, nil
	}
	t, err := c.inner.GetToken(ctx, o)
	if err != nil {
		if ctx.Err() != nil {
			return azcore.AccessToken{}, ctx.Err()
		}
		if c.source == "the Azure CLI" {
			return azcore.AccessToken{}, userErr(provider.ErrUnauthorized, "The Azure CLI gave Salvo no login for this subscription. Run `az login` and try again. If you are logged in, run `az account list -o table` and check that the login can see the subscription.")
		}
		return azcore.AccessToken{}, userErr(provider.ErrUnauthorized, "Azure did not accept the tenant ID, client ID and client secret of the app registration. Check them, and check that the secret is not expired.")
	}
	if c.tokens == nil {
		c.tokens = map[string]azcore.AccessToken{}
	}
	c.tokens[key] = t
	return t, nil
}

// wait polls a long operation until it ends. It asks every two seconds,
// because the default of the SDK (30 seconds) wastes most of a short wait.
func wait[T any](ctx context.Context, poller *runtime.Poller[T], err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	delay := time.Second
	for !poller.Done() {
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(delay):
		}
		delay = pollEvery
		if _, err := poller.Poll(ctx); err != nil {
			return zero, err
		}
	}
	return poller.Result(ctx)
}

// sleep waits, or returns early with the error of the context.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func ptr[T any](v T) *T { return &v }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// tagsIn turns a label set into Azure tags.
func tagsIn(labels map[string]string) map[string]*string {
	out := make(map[string]*string, len(labels))
	for k, v := range labels {
		out[k] = ptr(v)
	}
	return out
}

// tagsOut turns Azure tags into a label set.
func tagsOut(tags map[string]*string) map[string]string {
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

func managed(tags map[string]*string) bool { return provider.IsManaged(tagsOut(tags)) }

// Resource names that follow from the server name.
func nicName(server string) string    { return server + "-nic" }
func ipName(server string) string     { return server + "-ip" }
func osDiskName(server string) string { return server + "-os" }

// networkName is the name of the virtual network and of the firewall (a
// network security group) of a region.
func networkName(location string) string { return "salvo-" + location }

const subnetName = "servers"

// Resource IDs. Azure compares them without regard to case.
func (p *Provider) groupID() string {
	return "/subscriptions/" + p.sub + "/resourceGroups/" + GroupName
}
func (p *Provider) vmID(name string) string {
	return p.groupID() + "/providers/Microsoft.Compute/virtualMachines/" + name
}
func (p *Provider) diskID(name string) string {
	return p.groupID() + "/providers/Microsoft.Compute/disks/" + name
}
func (p *Provider) imageID(name string) string {
	return p.groupID() + "/providers/Microsoft.Compute/images/" + name
}
func (p *Provider) identityID() string {
	return p.groupID() + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/" + IdentityName
}
func (p *Provider) subnetID(location string) string {
	return p.groupID() + "/providers/Microsoft.Network/virtualNetworks/" + networkName(location) + "/subnets/" + subnetName
}

// lastSegment returns the resource name at the end of a resource ID.
func lastSegment(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[i+1:]
	}
	return id
}

// normLocation makes "Sweden Central" and "SwedenCentral" equal to "swedencentral".
func normLocation(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
}

var errNoLocation = errors.New("location is empty")

func needLocation(location string) (string, error) {
	l := normLocation(location)
	if l == "" {
		return "", userErr(errNoLocation, "Salvo needs an Azure region, for example "+DefaultLocation+".")
	}
	return l, nil
}
