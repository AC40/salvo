package azure

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/AC40/salvo/internal/provider"
)

// fakeARM stands in for Azure Resource Manager. A test gives it answers by
// method and by the end of the URL path. Everything else is "not found".
type fakeARM struct {
	t       *testing.T
	mu      sync.Mutex
	answers []fakeAnswer
	calls   []string
}

type fakeAnswer struct {
	method, pathEnd string
	status          int
	body            string
}

func (f *fakeARM) on(method, pathEnd string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A later answer for the same call wins.
	f.answers = append([]fakeAnswer{{method, strings.ToLower(pathEnd), status, body}}, f.answers...)
}

func (f *fakeARM) called(method, pathEnd string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, method+" ") && strings.HasSuffix(c, strings.ToLower(pathEnd)) {
			n++
		}
	}
	return n
}

func (f *fakeARM) Do(req *http.Request) (*http.Response, error) {
	if auth := req.Header.Get("Authorization"); auth != "Bearer fake-token" {
		f.t.Errorf("request without the token: %s %s", req.Method, req.URL.Path)
	}
	path := strings.ToLower(req.URL.Path)
	f.mu.Lock()
	f.calls = append(f.calls, req.Method+" "+path)
	status, body := http.StatusNotFound, `{"error":{"code":"ResourceNotFound","message":"The resource was not found."}}`
	for _, a := range f.answers {
		if a.method == req.Method && strings.HasSuffix(path, a.pathEnd) {
			status, body = a.status, a.body
			break
		}
	}
	f.mu.Unlock()
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

type fakeCredential struct{}

func (fakeCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func fakeProvider(t *testing.T) (*Provider, *fakeARM) {
	t.Helper()
	arm := &fakeARM{t: t}
	p, err := newWithCredential(testSub, fakeCredential{}, arm)
	if err != nil {
		t.Fatal(err)
	}
	return p, arm
}

const (
	ourTags      = `"tags":{"managed-by":"salvo"}`
	groupPath    = "/resourcegroups/salvo"
	identityPath = "/microsoft.managedidentity/userassignedidentities/salvo-selfdestruct"
	forbidden    = `{"error":{"code":"AuthorizationFailed","message":"The client 'u' with object id 'o' does not have authorization to perform action 'Microsoft.Authorization/roleAssignments/write' over scope '/subscriptions/s/resourceGroups/salvo'."}}`
)

// prepared makes the fake answer like a subscription where Prepare ran for
// westeurope before, but nobody gave the role to the identity.
func prepared(arm *fakeARM) {
	nsgID := "/subscriptions/" + testSub + "/resourceGroups/salvo/providers/Microsoft.Network/networkSecurityGroups/salvo-westeurope"
	rules := `[
		{"name":"salvo-ssh","properties":{"priority":100,"direction":"Inbound","access":"Allow","protocol":"Tcp","sourceAddressPrefix":"*","sourcePortRange":"*","destinationAddressPrefix":"*","destinationPortRange":"22"}},
		{"name":"salvo-tailscale","properties":{"priority":110,"direction":"Inbound","access":"Allow","protocol":"Udp","sourceAddressPrefix":"*","sourcePortRange":"*","destinationAddressPrefix":"*","destinationPortRange":"41641"}},
		{"name":"salvo-ping","properties":{"priority":120,"direction":"Inbound","access":"Allow","protocol":"Icmp","sourceAddressPrefix":"*","sourcePortRange":"*","destinationAddressPrefix":"*","destinationPortRange":"*"}},
		{"name":"salvo-deny-the-rest","properties":{"priority":4096,"direction":"Inbound","access":"Deny","protocol":"*","sourceAddressPrefix":"*","sourcePortRange":"*","destinationAddressPrefix":"*","destinationPortRange":"*"}}]`
	arm.on("GET", groupPath, 200, `{"name":"salvo","location":"westeurope",`+ourTags+`}`)
	arm.on("GET", "/networksecuritygroups/salvo-westeurope", 200, `{"id":"`+nsgID+`","name":"salvo-westeurope",`+ourTags+`,"properties":{"securityRules":`+rules+`}}`)
	arm.on("GET", "/virtualnetworks/salvo-westeurope", 200, `{"name":"salvo-westeurope",`+ourTags+`,"properties":{"subnets":[{"name":"servers","properties":{"networkSecurityGroup":{"id":"`+strings.ToUpper(nsgID)+`"}}}]}}`)
	arm.on("GET", identityPath, 200, `{"name":"salvo-selfdestruct",`+ourTags+`,"properties":{"principalId":"aaaaaaaa-0000-0000-0000-000000000001","clientId":"bbbbbbbb-0000-0000-0000-000000000002"}}`)
}

func TestPrepareWorksWithoutTheRightToGiveRoles(t *testing.T) {
	p, arm := fakeProvider(t)
	prepared(arm)
	roleName := roleAssignmentName(p.groupID(), "aaaaaaaa-0000-0000-0000-000000000001", selfDestructRoleGUID)
	arm.on("PUT", "/microsoft.authorization/roleassignments/"+roleName, 403, forbidden)
	arm.on("GET", "/microsoft.authorization/roleassignments", 200, `{"value":[{"properties":{"principalId":"somebody-else","roleDefinitionId":"/subscriptions/s/providers/Microsoft.Authorization/roleDefinitions/`+roleOwnerGUID+`"}}]}`)

	if err := p.Prepare(context.Background(), "West Europe"); err != nil {
		t.Fatalf("Prepare must succeed when only the role is missing: %v", err)
	}
	if arm.called("PUT", "/microsoft.authorization/roleassignments/"+roleName) != 1 {
		t.Error("Prepare must try to give the role")
	}
	for _, made := range []string{groupPath, "/networksecuritygroups/salvo-westeurope", "/virtualnetworks/salvo-westeurope", identityPath} {
		if arm.called("PUT", made) != 0 {
			t.Errorf("Prepare must not make %s again", made)
		}
	}
	if arm.called("POST", "/register") != 0 || arm.called("GET", "/providers/microsoft.compute") != 0 {
		t.Error("Prepare must not look at the resource providers when nothing has to be made")
	}

	ready, why, err := p.SelfDestructReady(context.Background(), "westeurope")
	if err != nil || ready {
		t.Fatalf("ready=%v err=%v, want not ready and no error", ready, err)
	}
	for _, want := range []string{"salvo-selfdestruct", selfDestructRoleName, "resource group `salvo`", "salvo down"} {
		if !strings.Contains(why, want) {
			t.Errorf("the explanation lacks %q: %s", want, why)
		}
	}

	// Somebody gives the role by hand, under another assignment name.
	arm.on("GET", "/microsoft.authorization/roleassignments", 200, `{"value":[{"properties":{"principalId":"AAAAAAAA-0000-0000-0000-000000000001","roleDefinitionId":"/subscriptions/s/providers/Microsoft.Authorization/roleDefinitions/`+selfDestructRoleGUID+`"}}]}`)
	if ready, _, err := p.SelfDestructReady(context.Background(), "westeurope"); err != nil || !ready {
		t.Errorf("ready=%v err=%v after the role was given by hand", ready, err)
	}
	// The assignment that Prepare makes.
	arm.on("GET", "/microsoft.authorization/roleassignments", 403, forbidden)
	arm.on("GET", "/microsoft.authorization/roleassignments/"+roleName, 200, `{"name":"`+roleName+`","properties":{}}`)
	if ready, _, err := p.SelfDestructReady(context.Background(), "westeurope"); err != nil || !ready {
		t.Errorf("ready=%v err=%v with the assignment of Prepare", ready, err)
	}
	before := arm.called("PUT", "/microsoft.authorization/roleassignments/"+roleName)
	if err := p.Prepare(context.Background(), "westeurope"); err != nil {
		t.Fatal(err)
	}
	if arm.called("PUT", "/microsoft.authorization/roleassignments/"+roleName) != before {
		t.Error("Prepare must not give the role again when it is there")
	}
}

func TestPrepareNeverAdoptsAForeignGroup(t *testing.T) {
	p, arm := fakeProvider(t)
	arm.on("GET", groupPath, 200, `{"name":"salvo","location":"westeurope","tags":{"owner":"somebody"}}`)
	err := p.Prepare(context.Background(), "westeurope")
	if err == nil {
		t.Fatal("want an error for a group without the tag")
	}
	for _, want := range []string{"`salvo`", "did not make", "managed-by=salvo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error lacks %q: %v", want, err)
		}
	}
	for _, c := range arm.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("Prepare changed something in a foreign group: %s", c)
		}
	}
	if _, _, err := p.SelfDestructReady(context.Background(), "westeurope"); err == nil {
		t.Error("SelfDestructReady must report the foreign group")
	}
	if inv, err := p.Inventory(context.Background()); err == nil {
		t.Errorf("Inventory must report the foreign group, got %+v", inv)
	}
}

func TestMissingThings(t *testing.T) {
	p, arm := fakeProvider(t)
	ctx := context.Background()
	if _, err := p.GetServer(ctx, "salvo-ci", "westeurope"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("GetServer: %v", err)
	}
	if _, err := p.GetVolume(ctx, "salvo-ci-home", "westeurope"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("GetVolume: %v", err)
	}
	if err := p.DeleteServer(ctx, "salvo-ci", "westeurope"); err != nil {
		t.Errorf("DeleteServer of a missing server: %v", err)
	}
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "westeurope"); err != nil {
		t.Errorf("DeleteVolume of a missing volume: %v", err)
	}
	if err := p.DeleteImage(ctx, p.imageID("salvo-image-amd64-1")); err != nil {
		t.Errorf("DeleteImage of a missing image: %v", err)
	}
	if err := p.StopServer(ctx, "salvo-ci", "westeurope"); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("StopServer: %v", err)
	}
	if inv, err := p.Inventory(ctx); err != nil || len(inv.Servers)+len(inv.Volumes)+len(inv.Images) != 0 {
		t.Errorf("Inventory without the group: %+v %v", inv, err)
	}
	if ready, why, err := p.SelfDestructReady(ctx, "westeurope"); ready || why == "" || err != nil {
		t.Errorf("SelfDestructReady without the group: %v %q %v", ready, why, err)
	}
	for _, c := range arm.calls {
		if strings.HasPrefix(c, "DELETE ") || strings.HasPrefix(c, "PUT ") || strings.HasPrefix(c, "POST ") {
			t.Errorf("a call for a missing thing changed something: %s", c)
		}
	}
}

func TestForeignResourcesAreNotTouched(t *testing.T) {
	p, arm := fakeProvider(t)
	ctx := context.Background()
	arm.on("GET", "/virtualmachines/salvo-ci", 200, `{"name":"salvo-ci","location":"westeurope","tags":{"env":"prod"},"properties":{}}`)
	arm.on("GET", "/disks/salvo-ci-home", 200, `{"name":"salvo-ci-home","location":"westeurope","properties":{"diskSizeGB":64}}`)
	arm.on("GET", "/images/golden", 200, `{"name":"golden","location":"westeurope","properties":{}}`)
	arm.on("GET", "/networkinterfaces/salvo-ci-nic", 200, `{"name":"salvo-ci-nic","properties":{}}`)
	arm.on("GET", "/publicipaddresses/salvo-ci-ip", 200, `{"name":"salvo-ci-ip","properties":{}}`)
	arm.on("GET", "/disks/salvo-ci-os", 200, `{"name":"salvo-ci-os","properties":{}}`)

	if err := p.DeleteServer(ctx, "salvo-ci", "westeurope"); err == nil {
		t.Error("DeleteServer must refuse a machine without the tag")
	}
	if err := p.StopServer(ctx, "salvo-ci", "westeurope"); err == nil {
		t.Error("StopServer must refuse a machine without the tag")
	}
	if _, err := p.CaptureImage(ctx, "salvo-ci", "westeurope", provider.ImageSpec{Name: "salvo-image-amd64-1"}); err == nil {
		t.Error("CaptureImage must refuse a machine without the tag")
	}
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "westeurope"); err == nil {
		t.Error("DeleteVolume must refuse a disk without the tag")
	}
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "westeurope", 128); err == nil {
		t.Error("ResizeVolume must refuse a disk without the tag")
	}
	if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "westeurope", SizeGB: 64, Machine: "ci"}); err == nil {
		t.Error("EnsureVolume must not adopt a disk without the tag")
	}
	if err := p.DeleteImage(ctx, p.imageID("golden")); err == nil {
		t.Error("DeleteImage must refuse an image without the tag")
	}
	// Leftovers with the name of a server, but without the tag, stay.
	arm.on("GET", "/virtualmachines/salvo-ci", 404, `{"error":{"code":"ResourceNotFound","message":"gone"}}`)
	if err := p.DeleteServer(ctx, "salvo-ci", "westeurope"); err != nil {
		t.Errorf("DeleteServer: %v", err)
	}
	for _, c := range arm.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("Salvo changed a resource that it did not make: %s", c)
		}
	}
}

func TestVolumeRules(t *testing.T) {
	p, arm := fakeProvider(t)
	ctx := context.Background()
	disk := func(extra string) string {
		return `{"name":"salvo-ci-home","location":"westeurope","tags":{"managed-by":"salvo","salvo-role":"volume","salvo-machine":"ci"},"properties":{"diskSizeGB":64}` + extra + `}`
	}
	arm.on("GET", "/disks/salvo-ci-home", 200, disk(""))
	v, created, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "westeurope", SizeGB: 128, Machine: "ci"})
	if err != nil || created || v.SizeGB != 64 || v.Machine != "ci" {
		t.Errorf("EnsureVolume must return the volume as it is: %+v %v %v", v, created, err)
	}
	if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: "eastus", SizeGB: 64, Machine: "ci"}); err == nil || !strings.Contains(err.Error(), "westeurope") {
		t.Errorf("a volume in another region must give a plain error: %v", err)
	}
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "westeurope", 32); err == nil || !strings.Contains(err.Error(), "smaller") {
		t.Errorf("shrinking must fail with a plain error: %v", err)
	}
	if err := p.ResizeVolume(ctx, "salvo-ci-home", "westeurope", 64); err != nil {
		t.Errorf("a resize to the same size does nothing: %v", err)
	}
	arm.on("GET", "/disks/salvo-ci-home", 200, disk(`,"managedBy":"/subscriptions/`+testSub+`/resourceGroups/salvo/providers/Microsoft.Compute/virtualMachines/salvo-ci"`))
	if err := p.DeleteVolume(ctx, "salvo-ci-home", "westeurope"); err == nil || !strings.Contains(err.Error(), "salvo-ci") {
		t.Errorf("an attached volume must not be deleted: %v", err)
	}
	for _, c := range arm.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("unexpected change: %s", c)
		}
	}
}

func TestCreateServerRefusesEarly(t *testing.T) {
	p, arm := fakeProvider(t)
	ctx := context.Background()
	spec := provider.ServerSpec{Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "westeurope", Type: "Standard_D2as_v5", AuthorizedKeys: []string{"ssh-ed25519 AAAA"}}

	arm.on("GET", "/virtualmachines/salvo-ci", 200, `{"name":"salvo-ci",`+ourTags+`,"properties":{}}`)
	if _, err := p.CreateServer(ctx, spec); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second server with the same name: %v", err)
	}
	arm.on("GET", "/virtualmachines/salvo-ci", 404, `{"error":{"code":"ResourceNotFound","message":"gone"}}`)

	wrongArch := spec
	wrongArch.Arch = provider.ArchARM64
	if _, err := p.CreateServer(ctx, wrongArch); err == nil || !strings.Contains(err.Error(), "amd64") {
		t.Errorf("an x86 size for an ARM machine: %v", err)
	}
	noKeys := spec
	noKeys.AuthorizedKeys = nil
	if _, err := p.CreateServer(ctx, noKeys); err == nil {
		t.Error("a server without an SSH key must be refused")
	}
	p.catalogs["westeurope"] = &catalog{fetched: time.Now(), sizes: map[string]size{"standard_d2as_v7": {Name: "Standard_D2as_v7", Arch: provider.ArchAMD64, NVMeOnly: true}}}
	nvme := spec
	nvme.Type, nvme.Image = "Standard_D2as_v7", &provider.Image{ID: p.imageID("salvo-image-amd64-1")}
	if _, err := p.CreateServer(ctx, nvme); err == nil || !strings.Contains(err.Error(), "NVMe") {
		t.Errorf("a Salvo image on a size with NVMe only: %v", err)
	}
	for _, c := range arm.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("a refused create changed something: %s", c)
		}
	}
}

func TestCreateServerMapsNoCapacityAndCleansUp(t *testing.T) {
	p, arm := fakeProvider(t)
	ok := `{"name":"x","id":"/subscriptions/` + testSub + `/resourceGroups/salvo/providers/Microsoft.Network/publicIPAddresses/salvo-ci-ip","tags":{"managed-by":"salvo"},"properties":{"provisioningState":"Succeeded","ipAddress":"203.0.113.7"}}`
	arm.on("PUT", "/publicipaddresses/salvo-ci-ip", 200, ok)
	arm.on("PUT", "/networkinterfaces/salvo-ci-nic", 200, ok)
	arm.on("PUT", "/virtualmachines/salvo-ci", 409, `{"error":{"code":"SkuNotAvailable","message":"The requested VM size Standard_D2as_v5 is currently not available in location 'westeurope'."}}`)
	// What the failed create left behind.
	arm.on("GET", "/publicipaddresses/salvo-ci-ip", 200, ok)
	arm.on("GET", "/networkinterfaces/salvo-ci-nic", 200, ok)
	arm.on("DELETE", "/publicipaddresses/salvo-ci-ip", 204, ``)
	arm.on("DELETE", "/networkinterfaces/salvo-ci-nic", 204, ``)
	arm.on("GET", "/microsoft.compute/disks", 200, `{"value":[]}`)

	_, err := p.CreateServer(context.Background(), provider.ServerSpec{
		Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "westeurope", Type: "Standard_D2as_v5", Arch: provider.ArchAMD64, AuthorizedKeys: []string{"ssh-ed25519 AAAA"},
	})
	if !errors.Is(err, provider.ErrNoCapacity) {
		t.Fatalf("want ErrNoCapacity, got %v", err)
	}
	if !strings.Contains(err.Error(), "SkuNotAvailable") || !strings.Contains(err.Error(), "Standard_D2as_v5") {
		t.Errorf("the message must keep the code and name the size: %v", err)
	}
	if arm.called("DELETE", "/networkinterfaces/salvo-ci-nic") != 1 || arm.called("DELETE", "/publicipaddresses/salvo-ci-ip") != 1 {
		t.Errorf("the half-made network interface and address must be removed: %v", arm.calls)
	}
}

func TestUnauthorized(t *testing.T) {
	p, arm := fakeProvider(t)
	arm.on("GET", "/subscriptions/"+testSub, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"The access token is invalid."}}`)
	if _, err := p.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("Check with a bad token: %v", err)
	}
	arm.on("GET", "/subscriptions/"+testSub, 404, `{"error":{"code":"SubscriptionNotFound","message":"The subscription could not be found."}}`)
	if _, err := p.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "az account show") {
		t.Errorf("Check with a subscription that the login cannot see: %v", err)
	}
	arm.on("GET", "/subscriptions/"+testSub, 200, `{"subscriptionId":"`+testSub+`","displayName":"My Sub","state":"Enabled"}`)
	acc, err := p.Check(context.Background())
	if err != nil || acc.ID != testSub || acc.Name != "My Sub" {
		t.Errorf("Check: %+v %v", acc, err)
	}
	arm.on("GET", "/subscriptions/"+testSub, 200, `{"subscriptionId":"`+testSub+`","displayName":"My Sub","state":"Disabled"}`)
	if _, err := p.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("Check with a disabled subscription: %v", err)
	}
}

type brokenCredential struct{}

func (brokenCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, errors.New("ERROR: Please run 'az login' to setup account. secret-detail")
}

func TestNoLoginIsUnauthorized(t *testing.T) {
	arm := &fakeARM{t: t}
	p, err := newWithCredential(testSub, &cachedCredential{inner: brokenCredential{}, source: "the Azure CLI"}, arm)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Check(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "az login") {
		t.Errorf("want ErrUnauthorized with a hint, got %v", err)
	}
	if strings.Contains(err.Error(), "secret-detail") {
		t.Errorf("the message must not repeat what the credential said: %v", err)
	}
	if len(arm.calls) != 0 {
		t.Errorf("no request may go out without a token: %v", arm.calls)
	}
}

func TestCachedCredentialAsksOnce(t *testing.T) {
	inner := &countingCredential{}
	c := &cachedCredential{inner: inner, source: "the Azure CLI"}
	opts := policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}}
	for i := 0; i < 5; i++ {
		if tok, err := c.GetToken(context.Background(), opts); err != nil || tok.Token != "t" {
			t.Fatal(tok, err)
		}
	}
	if inner.n != 1 {
		t.Errorf("the inner credential was asked %d times, want 1", inner.n)
	}
}

type countingCredential struct{ n int }

func (c *countingCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.n++
	return azcore.AccessToken{Token: "t", ExpiresOn: time.Now().Add(time.Hour)}, nil
}
