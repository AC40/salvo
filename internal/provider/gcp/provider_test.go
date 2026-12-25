package gcp

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

const (
	zoneA = "europe-west4-a"
	keyA  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa robin@laptop"
	keyB  = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb salvo"
)

func meta(in *compute.Instance) map[string]string {
	out := map[string]string{}
	if in.Metadata != nil {
		for _, it := range in.Metadata.Items {
			out[it.Key] = *it.Value
		}
	}
	return out
}

func TestRegistered(t *testing.T) {
	d, err := provider.Describe(provider.GCP)
	if err != nil {
		t.Fatal(err)
	}
	if d.Billing != (provider.Billing{Unit: provider.BillSecond, MinSeconds: 60, StoppedIsBilled: false}) {
		t.Errorf("Billing = %+v", d.Billing)
	}
	if d.DefaultLocation != "europe-west4-a" || d.Currency != "USD" || d.SetupURL != "https://console.cloud.google.com/iam-admin/serviceaccounts" {
		t.Errorf("descriptor = %+v", d)
	}
	if len(d.SetupSteps) == 0 || d.New == nil || d.Detect == nil || d.Title == "" || d.Tagline == "" {
		t.Errorf("descriptor is incomplete: %+v", d)
	}
	if len(d.Fields) != 2 {
		t.Fatalf("Fields = %+v", d.Fields)
	}
	if f := d.Fields[0]; f.Key != "project_id" || f.Secret || f.Optional {
		t.Errorf("first field = %+v", f)
	}
	if f := d.Fields[1]; f.Key != "service_account_json" || !f.Secret || !f.Optional || !f.Multiline {
		t.Errorf("second field = %+v", f)
	}
}

func TestNew(t *testing.T) {
	key := `{"type":"service_account","project_id":"from-key","client_email":"salvo@from-key.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nSECRETSECRET\n-----END PRIVATE KEY-----\n"}`
	// New must not call the network, so these calls have no server at all.
	p, err := newProvider(provider.Credentials{FieldProject: " my-project ", FieldKey: key})
	if err != nil || p.Project() != "my-project" || p.key == nil {
		t.Fatalf("with key: %+v, %v", p, err)
	}
	// The key holds a project: the project field may be empty.
	if p, err := newProvider(provider.Credentials{FieldKey: key}); err != nil || p.Project() != "from-key" {
		t.Fatalf("project from key: %v, %v", p, err)
	}
	// Without a key: Application Default Credentials.
	if p, err := newProvider(provider.Credentials{FieldProject: "p1"}); err != nil || p.key != nil {
		t.Fatalf("without key: %v, %v", p, err)
	}
	if _, err := New(provider.Credentials{FieldProject: "p1"}); err != nil {
		t.Fatal(err)
	}
	wrong := []provider.Credentials{
		{},
		{FieldProject: "projects/x"},
		{FieldProject: "p1", FieldKey: "not json SECRETSECRET"},
		{FieldProject: "p1", FieldKey: `{"type":"authorized_user","refresh_token":"SECRETSECRET"}`},
		{FieldProject: "p1", FieldKey: `{"type":"service_account","private_key":"SECRETSECRET"}`},
	}
	for _, c := range wrong {
		_, err := newProvider(c)
		if err == nil {
			t.Errorf("want an error for %v", c[FieldProject])
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("the error shows the secret: %v", err)
		}
	}
}

func TestLocations(t *testing.T) {
	f := newFake(t)
	f.pageSize = 2
	locs, err := f.provider().Locations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range locs {
		ids = append(ids, l.ID)
	}
	// Common regions first, a region that the table does not know last, and
	// the zone that is DOWN is left out.
	want := []string{"europe-west4-a", "europe-west4-b", "us-central1-a", "asia-northeast1-b", "moon-base1-a"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("locations = %v, want %v", ids, want)
	}
	if l := locs[0]; l.City != "Eemshaven" || l.Country != "NL" || l.Group != "eu" {
		t.Errorf("europe-west4-a = %+v", l)
	}
	if l := locs[2]; l.Country != "US" || l.Group != "us" {
		t.Errorf("us-central1-a = %+v", l)
	}
	if l := locs[4]; l.City != "moon-base1" || l.Country != "" {
		t.Errorf("unknown region = %+v", l)
	}
}

func TestZoneNames(t *testing.T) {
	p := newFake(t).provider()
	ctx := context.Background()
	for _, loc := range []string{"", "europe-west4", "europe", "zones/europe-west4-a"} {
		if err := p.Prepare(ctx, loc); err == nil {
			t.Errorf("Prepare(%q): want an error", loc)
		}
		if _, err := p.GetServer(ctx, "salvo-x", loc); err == nil || errors.Is(err, provider.ErrNotFound) {
			t.Errorf("GetServer in %q = %v, want an error that is not ErrNotFound", loc, err)
		}
	}
	if err := p.Prepare(ctx, "europe-west4"); err == nil || !strings.Contains(err.Error(), "europe-west4-a") {
		t.Errorf("a region must get a hint for a zone: %v", err)
	}
	if err := p.Prepare(ctx, "europe-west9-z"); err == nil || !strings.Contains(err.Error(), "no zone") {
		t.Errorf("a zone that does not exist: %v", err)
	}
}

func TestCreateServerRequest(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	vol, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-ci-home", Location: zoneA, SizeGB: 100, Machine: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	userData := []byte("{\"name\":\"ci\",\n \"quote\":\"it's \\\"so\\\" <odd> & ünïcode\"}\n")
	// No Prepare before: CreateServer makes the firewall rule itself.
	s, err := p.CreateServer(ctx, provider.ServerSpec{
		Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: zoneA, Type: "e2-standard-4", Arch: provider.ArchAMD64,
		VolumeID: vol.ID, UserData: userData,
		AuthorizedKeys: []string{keyA + "\n", "  " + keyB + "  ", "", "# a comment"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.PublicIP == "" || s.Status != provider.ServerRunning || s.Spot || s.ID != "salvo-ci" {
		t.Errorf("server = %+v", s)
	}
	in := f.lastInsert()
	base := "projects/" + fakeProject + "/zones/" + zoneA

	if in.Name != "salvo-ci" || in.MachineType != base+"/machineTypes/e2-standard-4" {
		t.Errorf("name %q, machine type %q", in.Name, in.MachineType)
	}
	wantLabels := map[string]string{"managed-by": "salvo", "salvo-role": "server", "salvo-machine": "ci"}
	if !reflect.DeepEqual(in.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", in.Labels, wantLabels)
	}
	if in.Tags == nil || !reflect.DeepEqual(in.Tags.Items, []string{"salvo"}) {
		t.Errorf("tags = %+v", in.Tags)
	}

	// Metadata: the user data unchanged, one ssh-keys line per key, no OS Login.
	m := meta(in)
	if m["salvo-config"] != string(userData) {
		t.Errorf("salvo-config = %q, want %q", m["salvo-config"], userData)
	}
	if want := "salvoadmin:" + keyA + "\nsalvoadmin:" + keyB; m["ssh-keys"] != want {
		t.Errorf("ssh-keys = %q, want %q", m["ssh-keys"], want)
	}
	if m["enable-oslogin"] != "FALSE" {
		t.Errorf("enable-oslogin = %q", m["enable-oslogin"])
	}
	if m["block-project-ssh-keys"] != "TRUE" {
		t.Errorf("the keys of the project must not open the server: %v", m)
	}
	if len(m) != 4 {
		t.Errorf("metadata keys = %v", m)
	}

	// Disks.
	if len(in.Disks) != 2 {
		t.Fatalf("disks = %+v", in.Disks)
	}
	boot, home := in.Disks[0], in.Disks[1]
	ip := boot.InitializeParams
	if !boot.Boot || !boot.AutoDelete || ip == nil || ip.DiskSizeGb != 64 || ip.DiskType != base+"/diskTypes/pd-balanced" ||
		ip.SourceImage != "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64" {
		t.Errorf("boot disk = %+v %+v", boot, ip)
	}
	if !reflect.DeepEqual(ip.Labels, wantLabels) {
		t.Errorf("boot disk labels = %v", ip.Labels)
	}
	if home.Boot || home.AutoDelete || home.DeviceName != "salvo-home" || home.Source != base+"/disks/salvo-ci-home" || home.InitializeParams != nil {
		t.Errorf("home disk = %+v", home)
	}

	// Network: the network of the firewall rule, and an ephemeral address.
	if len(in.NetworkInterfaces) != 1 || last(in.NetworkInterfaces[0].Network) != "salvo" {
		t.Fatalf("network interfaces = %+v", in.NetworkInterfaces)
	}
	ac := in.NetworkInterfaces[0].AccessConfigs
	if len(ac) != 1 || ac[0].Type != "ONE_TO_ONE_NAT" || ac[0].NatIP != "" {
		t.Errorf("access configs = %+v", ac)
	}
	if fw := f.firewalls["salvo-allow"]; fw == nil {
		t.Error("CreateServer without Prepare did not make the firewall rule")
	}

	// A standard server: no Spot fields, no service account.
	if in.Scheduling != nil {
		t.Errorf("scheduling = %+v", in.Scheduling)
	}
	if len(in.ServiceAccounts) != 0 {
		t.Errorf("service accounts = %+v", in.ServiceAccounts)
	}
}

func TestCreateServerSpotSelfDestructArm(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	s, err := p.CreateServer(ctx, provider.ServerSpec{
		Name: "salvo-builder-arm64", Role: provider.RoleBuilder, Location: zoneA, Type: "t2a-standard-4", Arch: provider.ArchARM64,
		Spot: true, SelfDestruct: true, AuthorizedKeys: []string{keyA},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Spot || s.Arch != provider.ArchARM64 || s.Role != provider.RoleBuilder || s.Machine != "" {
		t.Errorf("server = %+v", s)
	}
	in := f.lastInsert()
	if got := in.Disks[0].InitializeParams.SourceImage; got != "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-arm64" {
		t.Errorf("stock image for arm64 = %q", got)
	}
	sch := in.Scheduling
	if sch == nil || sch.ProvisioningModel != "SPOT" || sch.InstanceTerminationAction != "DELETE" ||
		sch.AutomaticRestart == nil || *sch.AutomaticRestart || sch.OnHostMaintenance != "TERMINATE" {
		t.Errorf("scheduling = %+v", sch)
	}
	sa := in.ServiceAccounts
	if len(sa) != 1 || sa[0].Email != "default" || !reflect.DeepEqual(sa[0].Scopes, []string{"https://www.googleapis.com/auth/compute"}) {
		t.Errorf("service accounts = %+v", sa)
	}
	if _, ok := in.Labels["salvo-machine"]; ok || in.Labels["salvo-role"] != "builder" {
		t.Errorf("labels of a builder = %v", in.Labels)
	}
	// No user data: the key is there and empty.
	if v, ok := meta(in)["salvo-config"]; !ok || v != "" {
		t.Errorf("salvo-config = %q, %v", v, ok)
	}
}

func TestCreateServerRefusals(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	spec := provider.ServerSpec{Name: "salvo-x", Machine: "x", Role: provider.RoleServer, Location: zoneA, Type: "e2-standard-2"}

	with := func(change func(*provider.ServerSpec)) provider.ServerSpec {
		s := spec
		change(&s)
		return s
	}
	cases := map[string]provider.ServerSpec{
		"arch and type differ":  with(func(s *provider.ServerSpec) { s.Arch = provider.ArchARM64 }),
		"arm type, amd64 asked": with(func(s *provider.ServerSpec) { s.Type = "t2a-standard-4"; s.Arch = provider.ArchAMD64 }),
		"image of another arch": with(func(s *provider.ServerSpec) { s.Image = &provider.Image{ID: "i", Name: "i", Arch: provider.ArchARM64} }),
		"hyperdisk only family": with(func(s *provider.ServerSpec) { s.Type = "n4-standard-4" }),
		"hyperdisk only, arm":   with(func(s *provider.ServerSpec) { s.Type = "c4a-standard-4"; s.Arch = provider.ArchARM64 }),
		"no type":               with(func(s *provider.ServerSpec) { s.Type = "" }),
		"no name":               with(func(s *provider.ServerSpec) { s.Name = "" }),
		"volume does not exist": with(func(s *provider.ServerSpec) { s.VolumeID = "salvo-nope-home" }),
		"type not in the zone":  with(func(s *provider.ServerSpec) { s.Type = "e2-standard-96" }),
		"image does not exist": with(func(s *provider.ServerSpec) {
			s.Image = &provider.Image{ID: "salvo-image-amd64-gone", Arch: provider.ArchAMD64}
		}),
		"a region, not a zone":   with(func(s *provider.ServerSpec) { s.Location = "europe-west4" }),
		"unknown architecture":   with(func(s *provider.ServerSpec) { s.Arch = "riscv" }),
		"image without an ident": with(func(s *provider.ServerSpec) { s.Image = &provider.Image{Arch: provider.ArchAMD64} }),
	}
	for name, s := range cases {
		if _, err := p.CreateServer(ctx, s); err == nil {
			t.Errorf("%s: want an error, got none", name)
		} else if errors.Is(err, provider.ErrNoCapacity) || errors.Is(err, provider.ErrUnauthorized) {
			t.Errorf("%s: wrong kind of error: %v", name, err)
		}
	}
	if n := len(f.instances[zoneA]); n != 0 {
		t.Errorf("%d instances were made by refused requests", n)
	}
	if n := len(f.disks[zoneA]); n != 0 {
		t.Errorf("%d disks were left by refused requests", n)
	}

	// A volume that another server uses.
	vol, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-x-home", Location: zoneA, SizeGB: 10, Machine: "x"})
	if err != nil {
		t.Fatal(err)
	}
	first := with(func(s *provider.ServerSpec) { s.VolumeID = vol.ID })
	if _, err := p.CreateServer(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := with(func(s *provider.ServerSpec) { s.Name = "salvo-y"; s.VolumeID = vol.ID })
	if _, err := p.CreateServer(ctx, second); err == nil || !strings.Contains(err.Error(), "salvo-x") {
		t.Errorf("a volume in use: %v", err)
	}
}

func TestNoCapacity(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	const google = "The zone 'projects/test-project/zones/europe-west4-a' does not have enough resources available to fulfill the request.  Try a different zone, or try again later."
	codes := map[string]string{
		"e2-standard-2": "ZONE_RESOURCE_POOL_EXHAUSTED",
		"e2-standard-4": "ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS",
		"n2-standard-8": "QUOTA_EXCEEDED",
	}
	msgs := map[string]string{
		"e2-standard-2": google,
		"e2-standard-4": "A e2-standard-4 VM instance is currently unavailable in the europe-west4-a zone.",
		"n2-standard-8": "Quota 'N2_CPUS' exceeded.  Limit: 0.0 in region europe-west4.",
	}
	f.opError = func(kind, name string) *compute.OperationError {
		if kind != "instances.insert" {
			return nil
		}
		typ := last(f.inserted[len(f.inserted)-1].MachineType)
		if c, ok := codes[typ]; ok {
			return &compute.OperationError{Errors: []*compute.OperationErrorErrors{{Code: c, Message: msgs[typ]}}}
		}
		return nil
	}
	spec := provider.ServerSpec{Name: "salvo-x", Machine: "x", Role: provider.RoleServer, Location: zoneA}
	for typ := range codes {
		spec.Type = typ
		_, err := p.CreateServer(ctx, spec)
		if !errors.Is(err, provider.ErrNoCapacity) {
			t.Fatalf("%s: want ErrNoCapacity, got %v", typ, err)
		}
		if !strings.Contains(err.Error(), msgs[typ]) {
			t.Errorf("%s: the error lost the message of Google: %v", typ, err)
		}
		if strings.HasPrefix(err.Error(), "no capacity") {
			t.Errorf("%s: the error starts with the Go sentinel: %v", typ, err)
		}
	}
	// The next type has stock, and the name is free for it.
	spec.Type = "n2d-standard-4"
	if _, err := p.CreateServer(ctx, spec); err != nil {
		t.Fatalf("the next offer: %v", err)
	}

	// A quota error that comes as HTTP 403 at once.
	f.httpError = func(method, path string) *fakeError {
		if method == "POST" && strings.HasSuffix(path, "/instances") {
			return &fakeError{403, "quotaExceeded", "Quota 'CPUS_ALL_REGIONS' exceeded.  Limit: 12.0 globally."}
		}
		return nil
	}
	spec.Name = "salvo-y"
	if _, err := p.CreateServer(ctx, spec); !errors.Is(err, provider.ErrNoCapacity) || errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("HTTP 403 quotaExceeded: %v", err)
	}
}

// A create that fails half way must not leave an instance behind.
func TestFailedCreateIsRemoved(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	// The fake makes the instance. At the first wait, its operation turns
	// into a failure, as when Google gives up after the instance exists.
	failNext := true
	f.httpError = func(method, path string) *fakeError {
		if failNext && method == "POST" && strings.HasSuffix(path, "/wait") {
			for _, fo := range f.ops {
				if fo.op.OperationType == "insert" && strings.Contains(fo.op.TargetLink, "/instances/salvo-x") {
					failNext = false
					fo.op.Error = &compute.OperationError{Errors: []*compute.OperationErrorErrors{{Code: "INTERNAL_ERROR", Message: "Internal error. Please try again."}}}
					fo.op.HttpErrorStatusCode = 500
				}
			}
		}
		return nil
	}
	spec := provider.ServerSpec{Name: "salvo-x", Machine: "x", Role: provider.RoleServer, Location: zoneA, Type: "e2-standard-2"}
	_, err := p.CreateServer(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "Internal error") {
		t.Fatalf("want the error of the operation, got %v", err)
	}
	if _, ok := f.instances[zoneA]["salvo-x"]; ok {
		t.Error("the instance of the failed create is still there")
	}
	if n := len(f.calls("DELETE", "/instances/salvo-x")); n != 1 {
		t.Errorf("%d delete requests for the failed instance, want 1", n)
	}
	if n := len(f.disks[zoneA]); n != 0 {
		t.Errorf("%d disks are left after the failed create", n)
	}
}

func TestErrorMapping(t *testing.T) {
	p := newFake(t).provider()
	cases := []struct {
		name    string
		status  int
		codes   []string
		msg     string
		kind    error
		notKind error
		has     []string
	}{
		{"api off", 403, []string{"accessNotConfigured"},
			"Compute Engine API has not been used in project 123 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/compute.googleapis.com/overview?project=123 then retry.",
			provider.ErrUnauthorized, nil,
			[]string{"Compute Engine API is off", "https://console.cloud.google.com/apis/library/compute.googleapis.com?project=test-project"}},
		{"billing api off", 403, []string{"accessNotConfigured"},
			"Cloud Billing API has not been used in project 123 before or it is disabled.",
			provider.ErrUnauthorized, nil, []string{"Cloud Billing API is off", "cloudbilling.googleapis.com"}},
		{"no billing account", 403, []string{"billingNotEnabled"},
			"This API method requires billing to be enabled. Please enable billing on project #123.",
			provider.ErrUnauthorized, nil, []string{"no billing account", "https://console.cloud.google.com/billing/linkedaccount?project=test-project"}},
		{"missing permission", 403, []string{"forbidden"},
			"Required 'compute.instances.create' permission for 'projects/test-project/zones/europe-west4-a/instances/salvo-x'",
			provider.ErrUnauthorized, nil, []string{"compute.instances.create", "Compute Admin (roles/compute.admin)"}},
		{"may not use the service account", 403, []string{"forbidden"},
			"The user does not have access to service account '123-compute@developer.gserviceaccount.com'.  User: 'salvo@test-project.iam.gserviceaccount.com'.  Ask a project owner to grant you the iam.serviceAccountUser role on the service account",
			provider.ErrUnauthorized, nil, []string{"Service Account User (roles/iam.serviceAccountUser)"}},
		{"actAs permission", 403, []string{"forbidden"},
			"Required 'iam.serviceAccounts.actAs' permission for 'projects/-/serviceAccounts/123-compute@developer.gserviceaccount.com'",
			provider.ErrUnauthorized, nil, []string{"Service Account User"}},
		{"plain 403", 403, []string{"forbidden"}, "Request had insufficient authentication scopes",
			provider.ErrUnauthorized, nil, []string{"Compute Admin", "Service Account User"}},
		{"bad login", 401, []string{"authError"}, "Request had invalid authentication credentials.",
			provider.ErrUnauthorized, nil, []string{"did not accept the login"}},
		{"zone has no stock", 503, []string{"ZONE_RESOURCE_POOL_EXHAUSTED"},
			"The zone 'projects/p/zones/z' does not have enough resources available to fulfill the request.",
			provider.ErrNoCapacity, provider.ErrUnauthorized, []string{"does not have enough resources"}},
		{"stock by message only", 400, nil, "The zone does not have enough resources available to fulfill the request.",
			provider.ErrNoCapacity, nil, nil},
		{"quota as 403", 403, []string{"quotaExceeded"}, "Quota 'CPUS' exceeded.  Limit: 24.0 in region europe-west4.",
			provider.ErrNoCapacity, provider.ErrUnauthorized, []string{"Quota 'CPUS' exceeded"}},
		{"quota in an operation", 0, []string{"QUOTA_EXCEEDED"}, "Quota 'SSD_TOTAL_GB' exceeded.  Limit: 500.0 in region europe-west4.",
			provider.ErrNoCapacity, nil, nil},
		// Too many requests is not missing capacity and not a bad login.
		{"rate limit 403", 403, []string{"rateLimitExceeded"}, "Quota exceeded for quota metric 'Queries' and limit 'Queries per minute' of service 'compute.googleapis.com'.",
			nil, provider.ErrNoCapacity, []string{"too many requests"}},
		{"rate limit 429", 429, nil, "Rate Limit Exceeded", nil, provider.ErrUnauthorized, []string{"too many requests"}},
		{"not found", 404, []string{"notFound"}, "The resource 'projects/p/zones/z/disks/d' was not found",
			provider.ErrNotFound, nil, nil},
		{"other", 400, []string{"invalid"}, "Invalid value for field 'resource.name': 'X'.", nil, provider.ErrNoCapacity, []string{"Invalid value for field"}},
	}
	for _, c := range cases {
		err := p.classify(c.status, c.codes, c.msg, "create the server salvo-x")
		if c.kind != nil && !errors.Is(err, c.kind) {
			t.Errorf("%s: want %v, got: %v", c.name, c.kind, err)
		}
		for _, k := range []error{provider.ErrUnauthorized, provider.ErrNoCapacity, provider.ErrNotFound} {
			if k != c.kind && errors.Is(err, k) {
				t.Errorf("%s: must not be %v: %v", c.name, k, err)
			}
		}
		for _, h := range c.has {
			if !strings.Contains(err.Error(), h) {
				t.Errorf("%s: the message lacks %q: %v", c.name, h, err)
			}
		}
		// The text is for a person: no sentinel in front, no Go package names.
		for _, prefix := range []string{"unauthorized: ", "no capacity: ", "not found: "} {
			if strings.HasPrefix(err.Error(), prefix) || strings.Contains(err.Error(), "googleapi:") {
				t.Errorf("%s: the message is not written for the user: %v", c.name, err)
			}
		}
	}

	// Errors that are no answer of the API.
	for _, text := range []string{
		"credentials: could not find default credentials. See https://cloud.google.com/docs/authentication/external/set-up-adc for more information",
		`oauth2: "invalid_grant" "Invalid JWT Signature."`,
		`auth: cannot fetch token: 400 Response: {"error": "invalid_grant", "error_subtype": "invalid_rapt"}`,
	} {
		if err := p.fail(errors.New(text), "list the zones"); !errors.Is(err, provider.ErrUnauthorized) {
			t.Errorf("%q: want ErrUnauthorized, got %v", text, err)
		}
	}
	if err := p.fail(errors.New("dial tcp: lookup compute.googleapis.com: no such host"), "list the zones"); errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("a network failure is not a bad login: %v", err)
	}
	if err := p.fail(context.Canceled, "list the zones"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel must stay cancel: %v", err)
	}
}

func TestAPIOff(t *testing.T) {
	f := newFake(t)
	f.apiOff = true
	p := f.provider()
	ctx := context.Background()
	link := "https://console.cloud.google.com/apis/library/compute.googleapis.com?project=" + fakeProject
	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), link) {
			t.Errorf("%s: want ErrUnauthorized with the link, got %v", name, err)
		}
	}
	_, err := p.Check(ctx)
	check("Check", err)
	check("Prepare", p.Prepare(ctx, zoneA))
	_, err = p.Locations(ctx)
	check("Locations", err)
	_, err = p.GetServer(ctx, "salvo-x", zoneA)
	check("GetServer", err)
	_, err = p.GetVolume(ctx, "salvo-x-home", zoneA)
	check("GetVolume", err)
	check("DeleteServer", p.DeleteServer(ctx, "salvo-x", zoneA))
	_, err = p.Inventory(ctx)
	check("Inventory", err)
}

func TestCheckUnknownProject(t *testing.T) {
	f := newFake(t)
	f.httpError = func(method, path string) *fakeError {
		return &fakeError{404, "notFound", "The resource 'projects/test-project' was not found"}
	}
	_, err := f.provider().Check(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "project ID") {
		t.Fatalf("Check for a project that does not exist: %v", err)
	}
}

func TestPrepareNetworks(t *testing.T) {
	ctx := context.Background()
	wantRule := func(t *testing.T, f *fakeCloud, network string) {
		t.Helper()
		fw := f.firewalls["salvo-allow"]
		if fw == nil {
			t.Fatal("no firewall rule salvo-allow")
		}
		if last(fw.Network) != network || fw.Direction != "INGRESS" || fw.Disabled {
			t.Errorf("rule = %+v", fw)
		}
		if !reflect.DeepEqual(fw.TargetTags, []string{"salvo"}) || !reflect.DeepEqual(fw.SourceRanges, []string{"0.0.0.0/0"}) {
			t.Errorf("rule tags %v, ranges %v", fw.TargetTags, fw.SourceRanges)
		}
		got := allowedSet(fw.Allowed)
		if !sameSet(got, []string{"tcp:22", "udp:41641", "icmp"}) {
			t.Errorf("rule allows %v", got)
		}
	}

	t.Run("own network, also next to a default one", func(t *testing.T) {
		f := newFake(t)
		p := f.provider()
		for i := 0; i < 3; i++ {
			if err := p.Prepare(ctx, zoneA); err != nil {
				t.Fatal(err)
			}
		}
		wantRule(t, f, "salvo")
		if n := len(f.calls("POST", "/global/")) - len(f.calls("POST", "/wait")); n != 2 {
			t.Errorf("three Prepare calls made %d global resources, want the network and the rule", n)
		}
		if n := len(f.calls("PUT")); n != 0 {
			t.Errorf("%d updates of a rule that was right", n)
		}
	})

	t.Run("no default network", func(t *testing.T) {
		f := newFake(t)
		delete(f.networks, "default")
		f.subnetLag = 3 // the subnets of the new network show up late
		p := f.provider()
		if err := p.Prepare(ctx, zoneA); err != nil {
			t.Fatal(err)
		}
		n := f.networks["salvo"]
		if n == nil || !n.AutoCreateSubnetworks || !strings.Contains(n.Description, "managed-by=salvo") {
			t.Fatalf("network salvo = %+v", n)
		}
		wantRule(t, f, "salvo")
		if err := p.Prepare(ctx, zoneA); err != nil {
			t.Fatal(err)
		}
		if n := len(f.calls("POST", "/global/networks")); n != 1 {
			t.Errorf("the network was made %d times", n)
		}
		// A server lands on that network.
		if _, err := p.CreateServer(ctx, provider.ServerSpec{Name: "salvo-x", Machine: "x", Role: provider.RoleServer, Location: zoneA, Type: "e2-standard-2"}); err != nil {
			t.Fatal(err)
		}
		if got := last(f.lastInsert().NetworkInterfaces[0].Network); got != "salvo" {
			t.Errorf("the server is on the network %q", got)
		}
	})

	t.Run("a network of that name by somebody else", func(t *testing.T) {
		f := newFake(t)
		f.networks["salvo"] = f.newNetwork("salvo", true)
		f.networks["salvo"].Description = "made by hand"
		if err := f.provider().Prepare(ctx, zoneA); err == nil || !strings.Contains(err.Error(), "did not make") {
			t.Fatalf("a network without the marker can have any rules: %v", err)
		}
	})

	t.Run("own network of the wrong kind", func(t *testing.T) {
		f := newFake(t)
		delete(f.networks, "default")
		f.networks["salvo"] = f.newNetwork("salvo", false)
		if err := f.provider().Prepare(ctx, zoneA); err == nil || !strings.Contains(err.Error(), "auto mode") {
			t.Fatalf("want an error about the network, got %v", err)
		}
	})

	t.Run("rule of Salvo on an old network", func(t *testing.T) {
		f := newFake(t)
		p := f.provider()
		if err := p.Prepare(ctx, zoneA); err != nil {
			t.Fatal(err)
		}
		// The rule must move to the right network, and open no more than it should.
		f.networks["other"] = f.newNetwork("other", true)
		f.firewalls["salvo-allow"].Network = f.networks["other"].SelfLink
		f.firewalls["salvo-allow"].Allowed = append(f.firewalls["salvo-allow"].Allowed, &compute.FirewallAllowed{IPProtocol: "tcp", Ports: []string{"3389"}})
		if err := p.Prepare(ctx, zoneA); err != nil {
			t.Fatal(err)
		}
		wantRule(t, f, "salvo")
		if n := len(f.calls("PUT", "/global/firewalls/salvo-allow")); n != 1 {
			t.Errorf("%d updates, want 1", n)
		}
	})

	t.Run("rule of somebody else", func(t *testing.T) {
		f := newFake(t)
		p := f.provider()
		svc, err := p.compute(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.ensureNetwork(ctx, svc); err != nil {
			t.Fatal(err)
		}
		foreign := wantFirewall(f.networks["salvo"].SelfLink)
		foreign.Description = "made by hand"
		foreign.Allowed = []*compute.FirewallAllowed{{IPProtocol: "tcp", Ports: []string{"80"}}}
		f.firewalls["salvo-allow"] = foreign
		err = f.provider().Prepare(ctx, zoneA)
		if err == nil || !strings.Contains(err.Error(), "salvo-allow") {
			t.Fatalf("want an error that names the rule, got %v", err)
		}
		if n := len(f.calls("PUT")) + len(f.calls("POST", "/global/firewalls")) + len(f.calls("DELETE")); n != 0 {
			t.Errorf("Prepare changed a rule that Salvo did not make (%d requests)", n)
		}
		// The same rule with the right content is fine, whoever made it.
		foreign.Allowed = wantFirewall("x").Allowed
		if err := f.provider().Prepare(ctx, zoneA); err != nil {
			t.Fatalf("a rule by hand that does the right thing: %v", err)
		}
	})
}

// Ctrl-C while Google makes the server must not leave it behind: nobody would
// know of it, it is not armed, and it would cost money for good.
func TestCreateServerStoppedByTheUserLeavesNothing(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.httpError = func(method, path string) *fakeError {
		if strings.HasSuffix(path, "/wait") && len(f.instances[zoneA]) > 0 {
			cancel()
		}
		return nil
	}
	_, err := p.CreateServer(ctx, provider.ServerSpec{Name: "salvo-x", Machine: "x", Role: provider.RoleServer, Location: zoneA, Type: "e2-standard-2"})
	if err == nil || ctx.Err() == nil {
		t.Fatalf("the create was not stopped: %v", err)
	}
	if n := len(f.instances[zoneA]); n != 0 {
		t.Errorf("%d servers are left", n)
	}
}

// Salvo must never change or delete what it did not make.
func TestForeignResourcesAreSafe(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	f.addForeignDisk(zoneA, "salvo-x-home", 200)
	f.addForeignInstance(zoneA, "salvo-x")
	f.addForeignImage("salvo-image-amd64-byhand")

	if err := p.DeleteServer(ctx, "salvo-x", zoneA); err == nil {
		t.Error("DeleteServer deleted a server without the label")
	}
	if err := p.StopServer(ctx, "salvo-x", zoneA); err == nil {
		t.Error("StopServer stopped a server without the label")
	}
	if err := p.DeleteVolume(ctx, "salvo-x-home", zoneA); err == nil {
		t.Error("DeleteVolume deleted a disk without the label")
	}
	if err := p.ResizeVolume(ctx, "salvo-x-home", zoneA, 300); err == nil {
		t.Error("ResizeVolume changed a disk without the label")
	}
	if err := p.DeleteImage(ctx, "salvo-image-amd64-byhand"); err == nil {
		t.Error("DeleteImage deleted an image without the label")
	}
	if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-x-home", Location: zoneA, SizeGB: 10, Machine: "x"}); err == nil {
		t.Error("EnsureVolume handed out a disk without the label")
	}
	if _, err := p.CreateServer(ctx, provider.ServerSpec{Name: "salvo-y", Machine: "y", Location: zoneA, Type: "e2-standard-2", VolumeID: "salvo-x-home"}); err == nil {
		t.Error("CreateServer attached a disk without the label")
	}
	if _, err := p.CreateServer(ctx, provider.ServerSpec{Name: "salvo-x", Machine: "x", Location: zoneA, Type: "e2-standard-2"}); err == nil {
		t.Error("CreateServer took the name of an existing server")
	}
	for _, l := range f.calls() {
		if strings.HasPrefix(l, "DELETE ") || strings.HasSuffix(l, "/stop") || strings.HasSuffix(l, "/resize") {
			t.Errorf("a changing request was sent: %s", l)
		}
	}
	if f.instances[zoneA]["salvo-x"].Status != "RUNNING" || f.disks[zoneA]["salvo-x-home"].SizeGb != 200 || f.images["salvo-image-amd64-byhand"] == nil {
		t.Error("a foreign resource changed")
	}

	inv, err := p.Inventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Servers)+len(inv.Volumes)+len(inv.Images) != 0 {
		t.Errorf("the inventory lists foreign resources: %+v", inv)
	}
	imgs, err := p.Images(ctx, zoneA)
	if err != nil || len(imgs) != 0 {
		t.Errorf("Images lists a foreign image: %v, %v", imgs, err)
	}
	// A Get says that the name is taken. ErrNotFound would make the engine
	// try to create the resource.
	if _, err := p.GetServer(ctx, "salvo-x", zoneA); err == nil || errors.Is(err, provider.ErrNotFound) {
		t.Errorf("GetServer of a foreign server = %v", err)
	}
	if _, err := p.GetVolume(ctx, "salvo-x-home", zoneA); err == nil || errors.Is(err, provider.ErrNotFound) {
		t.Errorf("GetVolume of a foreign disk = %v", err)
	}
}

// The inventory covers all zones, reads every page, and sends no filter.
func TestInventory(t *testing.T) {
	f := newFake(t)
	p := f.provider()
	ctx := context.Background()
	f.addForeignDisk("us-central1-a", "database", 500)
	f.addForeignInstance("us-central1-a", "web-1")
	f.addForeignImage("golden")
	for _, z := range []string{zoneA, "us-central1-a"} {
		m := "m" + z[:2]
		v, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: provider.VolumeName(m), Location: z, SizeGB: 20, Machine: m})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.CreateServer(ctx, provider.ServerSpec{Name: provider.ServerName(m), Machine: m, Role: provider.RoleServer, Location: z, Type: "e2-standard-2", VolumeID: v.ID}); err != nil {
			t.Fatal(err)
		}
	}
	f.pageSize = 1 // one zone per page of the aggregated lists
	inv, err := p.Inventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Servers) != 2 || len(inv.Volumes) != 2 || len(inv.Images) != 0 {
		t.Fatalf("inventory = %d servers, %d volumes, %d images", len(inv.Servers), len(inv.Volumes), len(inv.Images))
	}
	if inv.Servers[0].Name != "salvo-meu" || inv.Servers[0].Location != zoneA || inv.Servers[1].Location != "us-central1-a" {
		t.Errorf("servers = %+v", inv.Servers)
	}
	if v := inv.Volumes[1]; v.Name != "salvo-mus-home" || v.Attached != "salvo-mus" || v.Location != "us-central1-a" || v.SizeGB != 20 || v.Monthly <= 0 {
		t.Errorf("volume = %+v", v)
	}
	if len(f.filters) != 0 {
		t.Errorf("a list sent a filter: %v", f.filters)
	}
}

func TestOperationsAreAwaited(t *testing.T) {
	f := newFake(t)
	f.waitsToDone = 4 // an operation needs several waits
	p := f.provider()
	ctx := context.Background()
	if _, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-x-home", Location: zoneA, SizeGB: 10, Machine: "x"}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.calls("POST", "/zones/"+zoneA+"/operations/", "/wait")); n != 4 {
		t.Errorf("%d wait requests, want 4", n)
	}

	// A failure of the connection during the wait is tried again.
	drops := 2
	f.httpError = func(method, path string) *fakeError {
		if strings.HasSuffix(path, "/wait") && drops > 0 {
			drops--
			return &fakeError{503, "backendError", "Backend Error"}
		}
		return nil
	}
	if err := p.ResizeVolume(ctx, "salvo-x-home", zoneA, 20); err != nil {
		t.Fatalf("a wait with two 503 answers: %v", err)
	}

	// An operation that never ends stops with the context.
	f.httpError = nil
	f.neverDone = true
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := p.ResizeVolume(cctx, "salvo-x-home", zoneA, 30)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the deadline error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the call ran %s after its deadline of 50 ms", time.Since(start))
	}
}

func TestCancelledContext(t *testing.T) {
	p := newFake(t).provider()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := map[string]func() error{
		"Check":     func() error { _, err := p.Check(ctx); return err },
		"Locations": func() error { _, err := p.Locations(ctx); return err },
		"Prepare":   func() error { return p.Prepare(ctx, zoneA) },
		"EnsureVolume": func() error {
			_, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "v", Location: zoneA, SizeGB: 10})
			return err
		},
		"GetVolume":    func() error { _, err := p.GetVolume(ctx, "v", zoneA); return err },
		"ResizeVolume": func() error { return p.ResizeVolume(ctx, "v", zoneA, 20) },
		"DeleteVolume": func() error { return p.DeleteVolume(ctx, "v", zoneA) },
		"CreateServer": func() error {
			_, err := p.CreateServer(ctx, provider.ServerSpec{Name: "s", Location: zoneA, Type: "e2-standard-2"})
			return err
		},
		"GetServer":    func() error { _, err := p.GetServer(ctx, "s", zoneA); return err },
		"StopServer":   func() error { return p.StopServer(ctx, "s", zoneA) },
		"DeleteServer": func() error { return p.DeleteServer(ctx, "s", zoneA) },
		"CaptureImage": func() error { _, err := p.CaptureImage(ctx, "s", zoneA, provider.ImageSpec{Name: "i"}); return err },
		"Images":       func() error { _, err := p.Images(ctx, zoneA); return err },
		"DeleteImage":  func() error { return p.DeleteImage(ctx, "i") },
		"Inventory":    func() error { _, err := p.Inventory(ctx); return err },
		"Offers":       func() error { _, err := p.Offers(ctx, zoneA); return err },
		"VolumePrice":  func() error { _, err := p.VolumeMonthly(ctx, zoneA); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a cancelled context = %v, want context.Canceled", name, err)
		}
	}
}

func TestSSHKeysValue(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"", "   "}, ""},
		{[]string{keyA}, "salvoadmin:" + keyA},
		{[]string{keyA, keyB}, "salvoadmin:" + keyA + "\nsalvoadmin:" + keyB},
		// A whole authorized_keys file in one entry.
		{[]string{"# laptop\n" + keyA + "\r\n\n" + keyB + "\n"}, "salvoadmin:" + keyA + "\nsalvoadmin:" + keyB},
	}
	for _, c := range cases {
		if got := sshKeysValue(c.in); got != c.want {
			t.Errorf("sshKeysValue(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHelpers(t *testing.T) {
	if got := last("https://www.googleapis.com/compute/v1/projects/p/zones/europe-west4-a/disks/salvo-x-home"); got != "salvo-x-home" {
		t.Errorf("last = %q", got)
	}
	if last("salvo-x") != "salvo-x" || last("") != "" {
		t.Error("last of a plain name")
	}
	if regionOf("europe-west4-a") != "europe-west4" || regionOf("us-central1-f") != "us-central1" {
		t.Error("regionOf")
	}
	if familyOf("n2d-standard-8") != "n2d" || familyOf("e2-medium") != "e2" {
		t.Error("familyOf")
	}
	for typ, want := range map[string]string{
		"e2-standard-2": provider.ArchAMD64, "t2a-standard-4": provider.ArchARM64, "c4a-highcpu-8": provider.ArchARM64,
		"n4a-standard-2": provider.ArchARM64, "c3d-highmem-4": provider.ArchAMD64, "x9-unknown-1": provider.ArchAMD64,
	} {
		if got := archOfType(typ); got != want {
			t.Errorf("archOfType(%s) = %s, want %s", typ, got, want)
		}
	}
	if ts := parseTime("2026-12-16T01:04:00.123-08:00"); ts.IsZero() || ts.UTC().Hour() != 9 {
		t.Errorf("parseTime = %v", ts)
	}
	if !parseTime("yesterday").IsZero() {
		t.Error("parseTime of junk")
	}
	for in, want := range map[string]provider.ServerStatus{
		"PROVISIONING": provider.ServerStarting, "STAGING": provider.ServerStarting, "RUNNING": provider.ServerRunning,
		"STOPPING": provider.ServerStopping, "TERMINATED": provider.ServerStopped, "SUSPENDED": provider.ServerStopped,
		"REPAIRING": provider.ServerUnknown,
	} {
		if got := serverStatus(in); got != want {
			t.Errorf("serverStatus(%s) = %s, want %s", in, got, want)
		}
	}
	// Every family has a base price and at least one name in the catalog.
	for id, f := range families {
		if f.core <= 0 || f.ram <= 0 || len(f.names) == 0 || (f.arch != provider.ArchAMD64 && f.arch != provider.ArchARM64) {
			t.Errorf("family %s is incomplete: %+v", id, f)
		}
	}
}

func TestDetect(t *testing.T) {
	const home = "/home/u"
	adc := home + "/.config/gcloud/application_default_credentials.json"
	user := `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r","quota_project_id":"quota-proj"}`
	sa := `{"type":"service_account","project_id":"sa-proj","client_email":"x@sa-proj.iam.gserviceaccount.com","private_key":"k"}`

	env := func(files map[string]string, vars map[string]string, gcloud string) detectEnv {
		return detectEnv{
			getenv: func(k string) string { return vars[k] },
			home:   func() (string, error) { return home, nil },
			readFile: func(p string) ([]byte, error) {
				if c, ok := files[p]; ok {
					return []byte(c), nil
				}
				return nil, errors.New("no such file")
			},
			gcloudProject: func(context.Context) string { return gcloud },
		}
	}
	ctx := context.Background()

	// Nothing on the computer.
	if _, _, ok := detect(ctx, env(nil, nil, "")); ok {
		t.Error("found credentials on an empty computer")
	}
	// The gcloud login, the project from gcloud.
	creds, src, ok := detect(ctx, env(map[string]string{adc: user}, nil, "gcloud-proj\n"))
	if !ok || creds[FieldProject] != "gcloud-proj" || creds[FieldKey] != "" || src != "the gcloud login (project gcloud-proj)" {
		t.Errorf("gcloud login: %v %q %v", creds, src, ok)
	}
	// gcloud is not installed: the active configuration file.
	files := map[string]string{
		adc:                                    user,
		home + "/.config/gcloud/active_config": "work\n",
		home + "/.config/gcloud/configurations/config_work":    "[core]\naccount = a@b.c\nproject = file-proj\n\n[compute]\nzone = europe-west4-a\n",
		home + "/.config/gcloud/configurations/config_default": "[core]\nproject = wrong\n",
	}
	if creds, _, ok := detect(ctx, env(files, nil, "")); !ok || creds[FieldProject] != "file-proj" {
		t.Errorf("project from the configuration file: %v %v", creds, ok)
	}
	// gcloud has no project: the quota project of the file.
	if creds, src, ok := detect(ctx, env(map[string]string{adc: user}, nil, "(unset)\n")); !ok || creds[FieldProject] != "quota-proj" || !strings.Contains(src, "quota-proj") {
		t.Errorf("quota project: %v %q %v", creds, src, ok)
	}
	// A login and no project anywhere: not enough.
	noProject := `{"type":"authorized_user","refresh_token":"r"}`
	if _, _, ok := detect(ctx, env(map[string]string{adc: noProject}, nil, "")); ok {
		t.Error("found credentials without a project")
	}
	// A service account key in GOOGLE_APPLICATION_CREDENTIALS wins and carries its project.
	creds, src, ok = detect(ctx, env(map[string]string{adc: user, "/keys/sa.json": sa}, map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/keys/sa.json"}, "gcloud-proj"))
	if !ok || creds[FieldProject] != "sa-proj" || creds[FieldKey] != sa || !strings.Contains(src, "sa-proj") {
		t.Errorf("service account key: %v %q %v", creds[FieldProject], src, ok)
	}
	if strings.Contains(src, "private_key") || strings.Contains(src, `"k"`) {
		t.Errorf("the source shows the key: %q", src)
	}
	// The variable names a file that is missing: the gcloud file.
	if creds, _, ok := detect(ctx, env(map[string]string{adc: user}, map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/gone.json"}, "p9")); !ok || creds[FieldProject] != "p9" {
		t.Errorf("missing file in the variable: %v %v", creds, ok)
	}
	// CLOUDSDK_CONFIG moves the folder of gcloud.
	if creds, _, ok := detect(ctx, env(map[string]string{"/alt/application_default_credentials.json": user}, map[string]string{"CLOUDSDK_CONFIG": "/alt"}, "")); !ok || creds[FieldProject] != "quota-proj" {
		t.Errorf("CLOUDSDK_CONFIG: %v %v", creds, ok)
	}
	// A broken file is no login.
	if _, _, ok := detect(ctx, env(map[string]string{adc: "{not json"}, nil, "p")); ok {
		t.Error("a broken file counted as a login")
	}
	// What Detect returns must make a provider.
	creds, _, _ = detect(ctx, env(map[string]string{adc: user}, nil, "gcloud-proj"))
	if _, err := New(creds); err != nil {
		t.Errorf("New with detected credentials: %v", err)
	}
}
