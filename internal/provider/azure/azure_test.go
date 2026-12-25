package azure

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/AC40/salvo/internal/provider"
)

const testSub = "11111111-2222-3333-4444-555555555555"

func testProvider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(provider.Credentials{keySubscription: testSub})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDescriptor(t *testing.T) {
	d, err := provider.Describe(provider.Azure)
	if err != nil {
		t.Fatal(err)
	}
	if d.Billing.Unit != provider.BillSecond || d.Billing.MinSeconds != 60 || d.Billing.StoppedIsBilled {
		t.Errorf("billing: %+v", d.Billing)
	}
	if d.Currency != "USD" || d.DefaultLocation != DefaultLocation || d.SetupURL != "https://portal.azure.com/" {
		t.Errorf("descriptor: %+v", d)
	}
	want := map[string]struct{ secret, optional bool }{
		"subscription_id": {false, false}, "tenant_id": {false, true}, "client_id": {false, true}, "client_secret": {true, true},
	}
	if len(d.Fields) != len(want) {
		t.Fatalf("fields: %+v", d.Fields)
	}
	for _, f := range d.Fields {
		w, ok := want[f.Key]
		if !ok || f.Secret != w.secret || f.Optional != w.optional || f.Label == "" {
			t.Errorf("field %+v", f)
		}
	}
	if len(d.SetupSteps) < 2 || d.New == nil || d.Detect == nil {
		t.Errorf("descriptor is incomplete")
	}
	p, err := d.New(provider.Credentials{keySubscription: testSub})
	if err != nil || p.Kind() != provider.Azure {
		t.Errorf("New: %v %v", p, err)
	}
	if secrets, err := p.SelfDestructSecrets(context.Background()); secrets != nil || err != nil {
		t.Errorf("SelfDestructSecrets: %v %v", secrets, err)
	}
}

func TestNewChecksCredentials(t *testing.T) {
	cases := []struct {
		name  string
		creds provider.Credentials
		ok    bool
	}{
		{"cli login", provider.Credentials{keySubscription: testSub}, true},
		{"service principal", provider.Credentials{keySubscription: testSub, keyTenant: testSub, keyClient: testSub, keySecret: "s3cret-value"}, true},
		{"no subscription", provider.Credentials{}, false},
		{"bad subscription", provider.Credentials{keySubscription: "my-sub"}, false},
		{"secret without tenant", provider.Credentials{keySubscription: testSub, keySecret: "s3cret-value"}, false},
		{"client without secret", provider.Credentials{keySubscription: testSub, keyTenant: testSub, keyClient: testSub}, false},
	}
	for _, c := range cases {
		_, err := New(c.creds)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret-value") {
			t.Errorf("%s: the error shows the secret", c.name)
		}
	}
}

func TestParseAccountShow(t *testing.T) {
	creds, source, ok := parseAccountShow([]byte(`{"id":"` + testSub + `","name":"My Sub","state":"Enabled","user":{"name":"a@b.c"}}`))
	if !ok || creds[keySubscription] != testSub || source != "the Azure CLI login (My Sub)" || len(creds) != 1 {
		t.Errorf("got %v %q %v", creds, source, ok)
	}
	for _, bad := range []string{``, `not json`, `{"id":""}`, `{"id":"nope"}`} {
		if _, _, ok := parseAccountShow([]byte(bad)); ok {
			t.Errorf("%q must not be accepted", bad)
		}
	}
}

func TestNamesAndIDs(t *testing.T) {
	p := testProvider(t)
	server := provider.ServerName("ci")
	if nicName(server) != "salvo-ci-nic" || ipName(server) != "salvo-ci-ip" || osDiskName(server) != "salvo-ci-os" {
		t.Errorf("names: %s %s %s", nicName(server), ipName(server), osDiskName(server))
	}
	if networkName("swedencentral") != "salvo-swedencentral" {
		t.Errorf("network name: %s", networkName("swedencentral"))
	}
	group := "/subscriptions/" + testSub + "/resourceGroups/salvo"
	checks := map[string]string{
		p.groupID():                     group,
		p.vmID("salvo-ci"):              group + "/providers/Microsoft.Compute/virtualMachines/salvo-ci",
		p.diskID("salvo-ci-home"):       group + "/providers/Microsoft.Compute/disks/salvo-ci-home",
		p.imageID("salvo-image-x"):      group + "/providers/Microsoft.Compute/images/salvo-image-x",
		p.identityID():                  group + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/salvo-selfdestruct",
		p.subnetID("westeurope"):        group + "/providers/Microsoft.Network/virtualNetworks/salvo-westeurope/subnets/servers",
		lastSegment(p.vmID("x")):        "x",
		normLocation(" Sweden Central"): "swedencentral",
	}
	for got, want := range checks {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if name, ok := p.imageNameFromID(strings.ToUpper(group) + "/providers/microsoft.compute/images/salvo-image-amd64-1"); !ok || name != "salvo-image-amd64-1" {
		t.Errorf("image name from an ID in other capitals: %q %v", name, ok)
	}
	if name, ok := p.imageNameFromID("salvo-image-amd64-1"); !ok || name != "salvo-image-amd64-1" {
		t.Errorf("bare image name: %q %v", name, ok)
	}
	for _, foreign := range []string{
		"",
		"/subscriptions/" + testSub + "/resourceGroups/production/providers/Microsoft.Compute/images/golden",
		"/subscriptions/99999999-2222-3333-4444-555555555555/resourceGroups/salvo/providers/Microsoft.Compute/images/x",
		group + "/providers/Microsoft.Compute/disks/salvo-ci-home",
		group + "/providers/Microsoft.Compute/images/a/b",
	} {
		if _, ok := p.imageNameFromID(foreign); ok {
			t.Errorf("%q must be refused", foreign)
		}
	}
}

func TestTags(t *testing.T) {
	labels := provider.Labels("ci", provider.RoleServer, provider.LabelArch, provider.ArchARM64)
	tags := tagsIn(labels)
	if !managed(tags) {
		t.Error("tags of Salvo must count as managed")
	}
	back := tagsOut(tags)
	if len(back) != len(labels) || back[provider.LabelMachine] != "ci" || back[provider.LabelArch] != provider.ArchARM64 {
		t.Errorf("round trip: %v", back)
	}
	if managed(nil) || managed(map[string]*string{"managed-by": ptr("terraform")}) || managed(map[string]*string{"managed-by": nil}) {
		t.Error("foreign tags must not count as managed")
	}
}

func TestRoleAssignmentName(t *testing.T) {
	a := roleAssignmentName("/subscriptions/s/resourceGroups/salvo", "principal-1", selfDestructRoleGUID)
	b := roleAssignmentName("/subscriptions/S/resourceGroups/SALVO", "PRINCIPAL-1", selfDestructRoleGUID)
	c := roleAssignmentName("/subscriptions/s/resourceGroups/salvo", "principal-2", selfDestructRoleGUID)
	if a != b {
		t.Errorf("the name must not depend on capitals: %s %s", a, b)
	}
	if a == c {
		t.Error("another principal must give another name")
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(a) {
		t.Errorf("not a GUID: %s", a)
	}
}

func TestFirewallRules(t *testing.T) {
	rules := desiredRules()
	if !rulesMatch(rules) {
		t.Fatal("the wanted rules must match themselves")
	}
	open := map[string]bool{}
	for _, r := range rules {
		pr := r.Properties
		if *pr.Access == "Allow" {
			open[string(*pr.Protocol)+"/"+*pr.DestinationPortRange] = true
		}
	}
	if len(open) != 3 || !open["Tcp/22"] || !open["Udp/41641"] || !open["Icmp/*"] {
		t.Errorf("the firewall must let in tcp 22, udp 41641 and ping only: %v", open)
	}
	last := rules[len(rules)-1].Properties
	if *last.Access != "Deny" || *last.Protocol != "*" || *last.Priority != 4096 {
		t.Errorf("the last rule must deny the rest: %+v", last)
	}
	if rulesMatch(rules[:3]) {
		t.Error("a missing rule must not match")
	}
	extra := desiredRules()
	*extra[0].Properties.DestinationPortRange = "2222"
	if rulesMatch(extra) {
		t.Error("a changed port must not match")
	}
}

func TestParseSizeName(t *testing.T) {
	keep := map[string]string{
		"Standard_D2s_v5":    "Dsv5",
		"Standard_D4as_v5":   "Dasv5",
		"Standard_D8pds_v6":  "Dpdsv6",
		"Standard_D2pls_v6":  "Dplsv6",
		"Standard_E16ads_v7": "Eadsv7",
		"Standard_B2ts_v2":   "Btsv2",
		"Standard_B4als_v2":  "Balsv2",
		"Standard_F8s_v2":    "Fsv2",
		"Standard_F4ams_v7":  "Famsv7",
	}
	for name, family := range keep {
		got, ok := parseSizeName(name)
		if !ok || got.Family != family {
			t.Errorf("%s: got %+v %v, want family %s", name, got, ok, family)
		}
	}
	drop := []string{
		"Standard_D2_v5",        // no Premium SSD support
		"Standard_D2s_v3",       // old generation
		"Standard_E4s_v4",       // old generation
		"Standard_B2s",          // first generation of B
		"Standard_F2s",          // first generation of F
		"Standard_E4-2s_v5",     // constrained CPU count
		"Standard_DC2s_v3",      // confidential
		"Standard_EC4as_v5",     // confidential
		"Standard_D2s_v5_Promo", // promo
		"Standard_DS2_v2_Promo", // promo
		"Standard_NC4as_T4_v3",  // GPU
		"Standard_M8ms",         // not offered
		"Standard_L8s_v3",       // storage series
		"Standard_E2bds_v5",     // storage optimized
		"Standard_D2nls_v6",     // network optimized
		"Standard_E104ids_v5",   // isolated
		"Standard_FX4mds",       // FX series
		"Basic_A1",
		"",
	}
	for _, name := range drop {
		if got, ok := parseSizeName(name); ok {
			t.Errorf("%q must be dropped, got %+v", name, got)
		}
	}
}

func sku(name, family string, caps map[string]string, restrictions ...armcompute.ResourceSKURestrictionsType) *armcompute.ResourceSKU {
	s := &armcompute.ResourceSKU{Name: ptr(name), Family: ptr(family), ResourceType: ptr("virtualMachines")}
	for k, v := range caps {
		s.Capabilities = append(s.Capabilities, &armcompute.ResourceSKUCapabilities{Name: ptr(k), Value: ptr(v)})
	}
	for _, r := range restrictions {
		s.Restrictions = append(s.Restrictions, &armcompute.ResourceSKURestrictions{Type: ptr(r)})
	}
	return s
}

func caps(arch, cpus, mem string, more ...string) map[string]string {
	m := map[string]string{"CpuArchitectureType": arch, "vCPUs": cpus, "MemoryGB": mem, "HyperVGenerations": "V1,V2", "PremiumIO": "True", "LowPriorityCapable": "True"}
	for i := 0; i+1 < len(more); i += 2 {
		m[more[i]] = more[i+1]
	}
	return m
}

func TestToSize(t *testing.T) {
	s, ok := toSize(sku("Standard_D4as_v5", "standardDASv5Family", caps("x64", "4", "16", "AcceleratedNetworkingEnabled", "True")))
	if !ok || s.Arch != provider.ArchAMD64 || s.CPUs != 4 || s.MemGB != 16 || s.Family != "Dasv5" || s.QuotaFamily != "standardDASv5Family" ||
		s.NVMeOnly || !s.Spot || s.Restricted || !s.FastNetwork || s.Series != "D" {
		t.Errorf("D4as_v5: %+v %v", s, ok)
	}
	s, ok = toSize(sku("Standard_B2pts_v2", "standardBpsv2Family", caps("Arm64", "2", "1", "LowPriorityCapable", "False")))
	if !ok || s.Arch != provider.ArchARM64 || s.MemGB != 1 || s.Spot {
		t.Errorf("B2pts_v2: %+v %v", s, ok)
	}
	s, _ = toSize(sku("Standard_D2as_v7", "StandardDasv7Family", caps("x64", "2", "8", "DiskControllerTypes", "NVMe", "HyperVGenerations", "V2")))
	if !s.NVMeOnly {
		t.Error("a size with the NVMe controller only must say so")
	}
	s, _ = toSize(sku("Standard_E2bds_v5", "x", caps("x64", "2", "16", "DiskControllerTypes", "SCSI,NVMe")))
	if s.NVMeOnly {
		t.Error("a size with both controllers is not NVMe only")
	}
	s, _ = toSize(sku("Standard_D2s_v5", "standardDSv5Family", caps("x64", "2", "8"), armcompute.ResourceSKURestrictionsTypeZone))
	if s.Restricted {
		t.Error("a zone restriction does not close the region")
	}
	s, _ = toSize(sku("Standard_D2s_v5", "standardDSv5Family", caps("x64", "2", "8"), armcompute.ResourceSKURestrictionsTypeZone, armcompute.ResourceSKURestrictionsTypeLocation))
	if !s.Restricted {
		t.Error("a location restriction closes the region")
	}
	refuse := map[string]*armcompute.ResourceSKU{
		"no premium":      sku("Standard_D2s_v5", "f", caps("x64", "2", "8", "PremiumIO", "False")),
		"generation 1":    sku("Standard_D2s_v5", "f", caps("x64", "2", "8", "HyperVGenerations", "V1")),
		"unknown arch":    sku("Standard_D2s_v5", "f", caps("riscv", "2", "8")),
		"no cpus":         sku("Standard_D2s_v5", "f", caps("x64", "0", "8")),
		"filtered family": sku("Standard_NC4as_T4_v3", "f", caps("x64", "4", "28")),
		"nil":             nil,
	}
	disk := sku("Premium_LRS", "", nil)
	disk.ResourceType = ptr("disks")
	refuse["a disk"] = disk
	for name, in := range refuse {
		if _, ok := toSize(in); ok {
			t.Errorf("%s must be refused", name)
		}
	}
}

func TestBuildOffers(t *testing.T) {
	sizes := map[string]size{
		"standard_d2as_v5":  {Name: "Standard_D2as_v5", Family: "Dasv5", QuotaFamily: "standardDASv5Family", Series: "D", Arch: provider.ArchAMD64, CPUs: 2, MemGB: 8, Spot: true},
		"standard_d16as_v5": {Name: "Standard_D16as_v5", Family: "Dasv5", QuotaFamily: "standardDASv5Family", Series: "D", Arch: provider.ArchAMD64, CPUs: 16, MemGB: 64, Spot: true},
		"standard_b2ps_v2":  {Name: "Standard_B2ps_v2", Family: "Bpsv2", QuotaFamily: "standardBpsv2Family", Series: "B", Arch: provider.ArchARM64, CPUs: 2, MemGB: 8, Spot: false},
		"standard_e4s_v5":   {Name: "Standard_E4s_v5", Family: "Esv5", QuotaFamily: "standardESv5Family", Series: "E", Arch: provider.ArchAMD64, CPUs: 4, MemGB: 32, Spot: true, Restricted: true},
		"standard_d2as_v7":  {Name: "Standard_D2as_v7", Family: "Dasv7", QuotaFamily: "StandardDasv7Family", Series: "D", Arch: provider.ArchAMD64, CPUs: 2, MemGB: 8, NVMeOnly: true},
		"standard_f4s_v2":   {Name: "Standard_F4s_v2", Family: "Fsv2", QuotaFamily: "standardFSv2Family", Series: "F", Arch: provider.ArchAMD64, CPUs: 4, MemGB: 8},
		"standard_d4ps_v6":  {Name: "Standard_D4ps_v6", Family: "Dpsv6", QuotaFamily: "newFamilyWithoutCounter", Series: "D", Arch: provider.ArchARM64, CPUs: 4, MemGB: 16, Spot: true},
	}
	prices := map[string]price{
		"standard_d2as_v5":  {Hourly: 0.1, Spot: 0.02},
		"standard_d16as_v5": {Hourly: 0.8, Spot: 0.16},
		"standard_b2ps_v2":  {Hourly: 0.07, Spot: 0.06},
		"standard_e4s_v5":   {Hourly: 0.3, Spot: 0.05},
		"standard_d2as_v7":  {Hourly: 0.09},
		"standard_d4ps_v6":  {Hourly: 0.15, Spot: 0.03},
		// No price for F4s_v2.
	}
	q := quota{"cores": 65, "lowprioritycores": 3, "standarddasv5family": 10, "standardbpsv2family": 65, "standardesv5family": 65}
	offers := buildOffers(sizes, prices, q)
	by := map[string]provider.Offer{}
	for i, o := range offers {
		by[o.Type] = o
		if i > 0 && offers[i-1].Hourly > o.Hourly {
			t.Errorf("offers are not sorted by price: %s before %s", offers[i-1].Type, o.Type)
		}
		if o.Currency != "USD" || o.DiskGB != osDiskGB {
			t.Errorf("%s: currency %q, disk %d", o.Type, o.Currency, o.DiskGB)
		}
	}
	if _, ok := by["Standard_F4s_v2"]; ok {
		t.Error("a size without a price must be left out")
	}
	if _, ok := by["Standard_D2as_v7"]; ok {
		t.Error("a size with the NVMe controller only must be left out")
	}
	if len(offers) != 5 {
		t.Fatalf("got %d offers, want 5: %+v", len(offers), offers)
	}
	if o := by["Standard_D2as_v5"]; !o.Available || !o.Dedicated || o.Hourly != 0.1 || o.SpotHourly != 0.02 || o.Family != "Dasv5" || o.CPUs != 2 || o.MemGB != 8 {
		t.Errorf("D2as_v5: %+v", o)
	}
	if o := by["Standard_D16as_v5"]; o.Available || o.SpotHourly != 0 {
		t.Errorf("D16as_v5 is over the quota of its family (10) and over the Spot quota (3): %+v", o)
	}
	if o := by["Standard_B2ps_v2"]; !o.Available || o.Dedicated || o.SpotHourly != 0 || o.Arch != provider.ArchARM64 {
		t.Errorf("B2ps_v2 is burstable and cannot run as Spot: %+v", o)
	}
	if o := by["Standard_E4s_v5"]; o.Available {
		t.Errorf("E4s_v5 is restricted: %+v", o)
	}
	if o := by["Standard_D4ps_v6"]; !o.Available || o.SpotHourly != 0 {
		t.Errorf("D4ps_v6 has a family without a counter, which is no limit, but 4 CPUs are over the Spot quota: %+v", o)
	}
	// The whole region is full.
	q["cores"] = 1
	for _, o := range buildOffers(sizes, prices, q) {
		if o.Available {
			t.Errorf("%s must not be available with 1 free CPU in the region", o.Type)
		}
	}
}

func item(sku, product, meter string, price float64, since string) retailItem {
	return retailItem{ArmSkuName: sku, ProductName: product, MeterName: meter, SkuName: meter, RetailPrice: price,
		UnitOfMeasure: "1 Hour", Type: "Consumption", CurrencyCode: "USD", EffectiveStartDate: since}
}

func TestMapVMPrices(t *testing.T) {
	items := []retailItem{
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series", "D2s v5", 0.115, "2021-11-01T00:00:00Z"),
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series", "D2s v5 Spot", 0.021, "2026-02-01T00:00:00Z"),
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series", "D2s v5 Spot", 0.019, "2025-02-01T00:00:00Z"),
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series", "D2s v5 Low Priority", 0.023, "2021-11-01T00:00:00Z"),
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series Windows", "D2s v5", 0.207, "2021-11-01T00:00:00Z"),
		item("Standard_D2s_v5", "Virtual Machines Dsv5 Series Windows", "D2s v5 Spot", 0.05, "2026-02-01T00:00:00Z"),
		item("Standard_B2ts_v2", "Virtual Machines Bsv2 Series", "B2ts v2", 0.012, "2023-09-01T00:00:00Z"),
		item("Standard_B2ts_v2", "Bsv2 Series Cloud Services", "B2ts v2", 0.0212, "2023-09-01T00:00:00Z"),
		item("Standard_E2as_v5", "Eadsv5 Series CloudServices", "E2as v5", 0.5, "2023-09-01T00:00:00Z"),
		item("Standard_D2ds_v7", "Virtual Machines Ddsv7-series Linux", "D2ds v7", 0.12, "2026-01-01T00:00:00Z"),
		item("Standard_DC2s_v3", "Virtual Machines DCsv3 Series", "DC2s v3", 0.2, "2022-01-01T00:00:00Z"),
		item("Standard_E4-2s_v5", "Virtual Machines Esv5 Series", "E4-2s v5", 0.3, "2022-01-01T00:00:00Z"),
		item("Standard_D2s_v3", "Virtual Machines DSv3 Series", "D2s v3", 0.1, "2022-01-01T00:00:00Z"),
		item("Standard_D4s_v5", "Virtual Machines Dsv5 Series", "D4s v5", 0, "2022-01-01T00:00:00Z"),
	}
	reserved := item("Standard_D8s_v5", "Virtual Machines Dsv5 Series", "D8s v5", 2000, "2022-01-01T00:00:00Z")
	reserved.Type, reserved.UnitOfMeasure = "Reservation", "1 Year"
	devtest := item("Standard_D8s_v5", "Virtual Machines Dsv5 Series", "D8s v5", 0.3, "2022-01-01T00:00:00Z")
	devtest.Type = "DevTestConsumption"
	items = append(items, reserved, devtest)

	prices := mapVMPrices(items)
	if got := prices["standard_d2s_v5"]; got.Hourly != 0.115 || got.Spot != 0.021 {
		t.Errorf("D2s_v5: %+v, want the Linux price 0.115 and the newest Spot price 0.021", got)
	}
	if got := prices["standard_b2ts_v2"]; got.Hourly != 0.012 || got.Spot != 0 {
		t.Errorf("B2ts_v2: %+v, want 0.012 and no Spot price", got)
	}
	if got := prices["standard_d2ds_v7"]; got.Hourly != 0.12 {
		t.Errorf("D2ds_v7: %+v", got)
	}
	for _, gone := range []string{"standard_e2as_v5", "standard_dc2s_v3", "standard_e4-2s_v5", "standard_d2s_v3", "standard_d4s_v5", "standard_d8s_v5"} {
		if _, ok := prices[gone]; ok {
			t.Errorf("%s must have no price", gone)
		}
	}
	if len(prices) != 3 {
		t.Errorf("got %d prices, want 3: %v", len(prices), prices)
	}
}

func TestVMPriceFilters(t *testing.T) {
	filters := vmPriceFilters("swedencentral")
	if len(filters) != 3 {
		t.Fatalf("want three queries, got %d", len(filters))
	}
	for _, f := range filters {
		for _, want := range []string{"serviceName eq 'Virtual Machines'", "armRegionName eq 'swedencentral'", "priceType eq 'Consumption'", "contains(productName,'Windows') eq false", "contains(meterName,'Low Priority') eq false"} {
			if !strings.Contains(f, want) {
				t.Errorf("filter lacks %q: %s", want, f)
			}
		}
	}
}

func TestDiskPrices(t *testing.T) {
	disk := func(meter string, price float64, unit string) retailItem {
		return retailItem{ProductName: "Premium SSD Managed Disks", MeterName: meter, RetailPrice: price, UnitOfMeasure: unit, EffectiveStartDate: "2024-01-01T00:00:00Z"}
	}
	other := disk("E6 LRS Disk", 4.8, "1/Month")
	other.ProductName = "Standard SSD Managed Disks"
	tiers := mapDiskPrices([]retailItem{
		disk("P6 LRS Disk", 11.2272, "1/Month"),
		disk("P6 LRS Disk Mount", 0.47, "1/Month"),
		disk("P10 LRS Disk", 21.68, "1/Month"),
		disk("P6 ZRS Disk", 16.8, "1/Month"),
		disk("LRS Burst Enablement", 31.9, "1/Month"),
		disk("LRS Burst Transactions", 0.0065, "10K/Month"),
		other,
	})
	if len(tiers) != 2 || tiers["P6"] != 11.2272 || tiers["P10"] != 21.68 {
		t.Errorf("tiers: %v", tiers)
	}
	for gb, want := range map[int]string{1: "P1", 4: "P1", 5: "P2", 10: "P3", 32: "P4", 33: "P6", 64: "P6", 65: "P10", 128: "P10", 500: "P20", 1024: "P30", 99999: "P80"} {
		if got, _ := diskTier(gb); got != want {
			t.Errorf("a disk of %d GB is billed as %s, want %s", gb, got, want)
		}
	}
}

func TestRetailFollowsPagesAndTriesAgain(t *testing.T) {
	var calls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if r.URL.Query().Get("api-version") == "" {
			t.Errorf("request without api-version: %s", r.URL)
		}
		page := retailPage{Items: []retailItem{item("Standard_D2s_v5", "Virtual Machines Dsv5 Series", "D2s v5", 0.115, "2021-11-01T00:00:00Z")}}
		if r.URL.Query().Get("$skip") == "" {
			if got := r.URL.Query().Get("$filter"); got != "armRegionName eq 'x'" {
				t.Errorf("filter arrived as %q", got)
			}
			page.NextPageLink = srv.URL + "?api-version=1&$skip=1000"
		} else {
			page.Items[0].ArmSkuName = "Standard_D4s_v5"
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	p := testProvider(t)
	p.priceURL = srv.URL
	items, err := p.retail(context.Background(), "armRegionName eq 'x'")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ArmSkuName != "Standard_D2s_v5" || items[1].ArmSkuName != "Standard_D4s_v5" {
		t.Errorf("items: %+v", items)
	}
	if calls.Load() != 3 {
		t.Errorf("want 3 requests (one refused, two pages), got %d", calls.Load())
	}
}

func TestRetailHonorsCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	p := testProvider(t)
	p.priceURL = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.retail(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("want context.Canceled, got %v", err)
	}
}

func TestVolumeMonthlyUsesTheTierOf64GB(t *testing.T) {
	p := testProvider(t)
	p.diskPrices["swedencentral"] = diskPriceEntry{fetched: time.Now(), tiers: map[string]float64{"P6": 11.2272, "P3": 3.12}}
	got, err := p.VolumeMonthly(context.Background(), "Sweden Central")
	if err != nil {
		t.Fatal(err)
	}
	if want := 11.2272 / 64; got != want {
		t.Errorf("got %v, want %v", got, want)
	}
	v := p.toVolume(&armcompute.Disk{
		Name: ptr("salvo-ci-home"), Location: ptr("swedencentral"), Tags: tagsIn(provider.Labels("ci", provider.RoleVolume)),
		ManagedBy:  ptr("/subscriptions/" + testSub + "/resourceGroups/SALVO/providers/Microsoft.Compute/virtualMachines/salvo-ci"),
		Properties: &armcompute.DiskProperties{DiskSizeGB: ptr(int32(10))},
	})
	if v.Monthly != 3.12 || v.SizeGB != 10 || v.Machine != "ci" || v.ID != p.diskID("salvo-ci-home") || v.Attached != p.vmID("salvo-ci") {
		t.Errorf("volume: %+v", v)
	}
	if len(v.DeviceHints) == 0 || v.DeviceHints[0] != "/dev/disk/azure/data/by-lun/0" {
		t.Errorf("device hints: %v", v.DeviceHints)
	}
}

func TestServerStatus(t *testing.T) {
	cases := []struct {
		state string
		codes []string
		want  provider.ServerStatus
	}{
		{"Succeeded", []string{"ProvisioningState/succeeded", "PowerState/running"}, provider.ServerRunning},
		{"Creating", []string{"ProvisioningState/creating"}, provider.ServerStarting},
		{"Creating", []string{"PowerState/starting"}, provider.ServerStarting},
		{"Updating", []string{"PowerState/running"}, provider.ServerRunning},
		{"Succeeded", []string{"PowerState/stopping"}, provider.ServerStopping},
		{"Succeeded", []string{"PowerState/deallocating"}, provider.ServerStopping},
		{"Succeeded", []string{"PowerState/stopped"}, provider.ServerStopped},
		{"Succeeded", []string{"PowerState/deallocated"}, provider.ServerStopped},
		{"Deleting", []string{"PowerState/running"}, provider.ServerStopping},
		{"Failed", nil, provider.ServerUnknown},
		{"Succeeded", []string{"PowerState/unknown"}, provider.ServerUnknown},
	}
	for _, c := range cases {
		if got := serverStatus(c.state, c.codes); got != c.want {
			t.Errorf("%s %v: got %s, want %s", c.state, c.codes, got, c.want)
		}
	}
}

func TestBuildVM(t *testing.T) {
	p := testProvider(t)
	userData := []byte(`{"name":"ci","role":"server"}`)
	volume := p.diskID("salvo-ci-home")
	spec := provider.ServerSpec{
		Name: "salvo-ci", Machine: "ci", Role: provider.RoleServer, Location: "swedencentral", Type: "Standard_D4as_v5",
		VolumeID: volume, AuthorizedKeys: []string{"ssh-ed25519 AAAA one", " ", "ssh-ed25519 BBBB two"}, UserData: userData, SelfDestruct: true, Spot: true,
	}
	vm := p.buildVM(spec, "swedencentral", provider.ArchAMD64, size{}, false)
	pr := vm.Properties

	if got, _ := base64.StdEncoding.DecodeString(*pr.UserData); string(got) != string(userData) {
		t.Errorf("userData does not decode to what was sent: %q", got)
	}
	if pr.OSProfile.CustomData != nil {
		t.Error("the config must go into userData, not customData")
	}
	if pr.SecurityProfile != nil {
		t.Error("no securityProfile: a Trusted Launch machine cannot become a managed image")
	}
	if *pr.OSProfile.AdminUsername != "salvoadmin" || !*pr.OSProfile.LinuxConfiguration.DisablePasswordAuthentication || pr.OSProfile.AdminPassword != nil {
		t.Errorf("os profile: %+v", pr.OSProfile)
	}
	keys := pr.OSProfile.LinuxConfiguration.SSH.PublicKeys
	if len(keys) != 2 || *keys[0].KeyData != "ssh-ed25519 AAAA one" || *keys[1].Path != "/home/salvoadmin/.ssh/authorized_keys" {
		t.Errorf("keys: %d", len(keys))
	}
	img := pr.StorageProfile.ImageReference
	if *img.Publisher != "Canonical" || *img.Offer != "ubuntu-24_04-lts" || *img.SKU != "server" || *img.Version != "latest" {
		t.Errorf("stock image: %+v", img)
	}
	os := pr.StorageProfile.OSDisk
	if *os.Name != "salvo-ci-os" || *os.DiskSizeGB != 64 || *os.DeleteOption != armcompute.DiskDeleteOptionTypesDelete {
		t.Errorf("system disk: %+v", os)
	}
	if len(pr.StorageProfile.DataDisks) != 1 {
		t.Fatalf("data disks: %d", len(pr.StorageProfile.DataDisks))
	}
	data := pr.StorageProfile.DataDisks[0]
	if *data.Lun != 0 || *data.DeleteOption != armcompute.DiskDeleteOptionTypesDetach || *data.Caching != armcompute.CachingTypesNone ||
		*data.CreateOption != armcompute.DiskCreateOptionTypesAttach || *data.ManagedDisk.ID != volume {
		t.Errorf("the volume must be at LUN 0, with no cache, and must stay when the server goes: %+v", data)
	}
	nic := pr.NetworkProfile.NetworkInterfaces[0]
	if !strings.HasSuffix(*nic.ID, "/networkInterfaces/salvo-ci-nic") || *nic.Properties.DeleteOption != armcompute.DeleteOptionsDelete {
		t.Errorf("network interface: %+v", nic)
	}
	if *pr.Priority != armcompute.VirtualMachinePriorityTypesSpot || *pr.EvictionPolicy != armcompute.VirtualMachineEvictionPolicyTypesDelete || *pr.BillingProfile.MaxPrice != -1 {
		t.Errorf("spot: %v %v %v", *pr.Priority, *pr.EvictionPolicy, *pr.BillingProfile.MaxPrice)
	}
	if vm.Identity == nil || *vm.Identity.Type != armcompute.ResourceIdentityTypeUserAssigned || vm.Identity.UserAssignedIdentities[p.identityID()] == nil {
		t.Errorf("identity: %+v", vm.Identity)
	}
	tags := tagsOut(vm.Tags)
	if tags[provider.LabelManaged] != "salvo" || tags[provider.LabelMachine] != "ci" || tags[provider.LabelRole] != "server" || tags[provider.LabelArch] != "amd64" {
		t.Errorf("tags: %v", tags)
	}
	if pr.StorageProfile.DiskControllerType != nil {
		t.Error("no disk controller for a size that is not known")
	}

	// A builder on ARM, from a Salvo image, on a size with NVMe only.
	image := &provider.Image{ID: p.imageID("salvo-image-arm64-1")}
	vm = p.buildVM(provider.ServerSpec{Name: "salvo-builder-arm64", Role: provider.RoleBuilder, Type: "Standard_D2ps_v7", AuthorizedKeys: []string{"ssh-ed25519 AAAA"}, Image: image},
		"swedencentral", provider.ArchARM64, size{NVMeOnly: true}, true)
	pr = vm.Properties
	if pr.StorageProfile.ImageReference.ID == nil || *pr.StorageProfile.ImageReference.ID != image.ID || pr.StorageProfile.ImageReference.Publisher != nil {
		t.Errorf("image reference: %+v", pr.StorageProfile.ImageReference)
	}
	if pr.OSProfile == nil || *pr.OSProfile.AdminUsername != "salvoadmin" {
		t.Error("a server from a Salvo image gets the same OS profile")
	}
	if vm.Identity != nil || pr.Priority != nil || len(pr.StorageProfile.DataDisks) != 0 {
		t.Error("no identity, no Spot and no volume unless asked")
	}
	if *pr.StorageProfile.DiskControllerType != armcompute.DiskControllerTypesNVMe {
		t.Error("a size with NVMe only needs the NVMe controller")
	}
	if _, has := tagsOut(vm.Tags)[provider.LabelMachine]; has {
		t.Error("a builder has no machine tag")
	}
	if got := *stockImage(provider.ArchARM64).SKU; got != "server-arm64" {
		t.Errorf("stock image for ARM: %s", got)
	}
}

func TestLocations(t *testing.T) {
	loc, ok := toLocation("westeurope", "Physical", "Netherlands", "Europe", "Europe")
	if !ok || loc.City != "Amsterdam" || loc.Country != "NL" || loc.Group != "eu" {
		t.Errorf("westeurope: %+v %v", loc, ok)
	}
	loc, ok = toLocation("finlandcentral", "Physical", "Helsinki", "Finland", "Europe")
	if !ok || loc.City != "Helsinki" || loc.Country != "FI" || loc.Group != "eu" {
		t.Errorf("a region that the table does not know: %+v %v", loc, ok)
	}
	for _, skip := range [][]string{
		{"westeurope", "Logical", "", "", ""},
		{"eastus2euap", "Physical", "", "Canary (US)", "US"},
		{"eastusstg", "Physical", "Virginia", "Stage (US)", "US"},
		{"", "Physical", "", "", ""},
	} {
		if _, ok := toLocation(skip[0], skip[1], skip[2], skip[3], skip[4]); ok {
			t.Errorf("%v must be left out", skip)
		}
	}
	for id, pl := range places {
		if pl.city == "" || len(pl.country) != 2 || pl.group == "" || id != normLocation(id) {
			t.Errorf("incomplete place %s: %+v", id, pl)
		}
	}
	locs := []provider.Location{
		{ID: "brazilsouth", Group: "sa"}, {ID: "norwayeast", Group: "eu"}, {ID: "westus", Group: "us"},
		{ID: "eastus", Group: "us"}, {ID: "westeurope", Group: "eu"}, {ID: "swedencentral", Group: "eu"}, {ID: "austriaeast", Group: "eu"},
	}
	sortLocations(locs)
	var ids []string
	for _, l := range locs {
		ids = append(ids, l.ID)
	}
	if got, want := strings.Join(ids, " "), "swedencentral westeurope eastus brazilsouth austriaeast norwayeast westus"; got != want {
		t.Errorf("order: %s, want %s", got, want)
	}
	if places[DefaultLocation].city == "" {
		t.Error("the default location must be a known place")
	}
}

// responseError builds the error that the SDK returns for an HTTP answer.
func responseError(status int, body string) error {
	return runtime.NewResponseError(&http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    httptest.NewRequest(http.MethodPut, "https://management.azure.com/x", nil),
	})
}

func TestTranslate(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		kind   error
		code   string
		says   string
	}{
		{"sku not available", 409, `{"error":{"code":"SkuNotAvailable","message":"The requested VM size for resource 'Following SKUs have failed for Capacity Restrictions: Standard_D2s_v5' is currently not available in location 'westeurope'. Please try another size or deploy to a different location or different zone. See https://aka.ms/azureskunotavailable for details."}}`,
			provider.ErrNoCapacity, "SkuNotAvailable", "currently not available in location 'westeurope'"},
		{"allocation failed in a long operation", 200, `{"startTime":"2026-01-01T00:00:00Z","status":"Failed","error":{"code":"AllocationFailed","message":"Allocation failed. We do not have sufficient capacity for the requested VM size in this region. Read more about improving likelihood of allocation success at http://aka.ms/allocation-guidance"}}`,
			provider.ErrNoCapacity, "AllocationFailed", "We do not have sufficient capacity"},
		{"zonal allocation failed", 409, `{"error":{"code":"ZonalAllocationFailed","message":"Allocation failed in zone 1."}}`, provider.ErrNoCapacity, "ZonalAllocationFailed", "zone 1"},
		{"overconstrained", 409, `{"error":{"code":"OverconstrainedAllocationRequest","message":"Allocation failed. VM(s) with the following constraints cannot be allocated."}}`, provider.ErrNoCapacity, "OverconstrainedAllocationRequest", "cannot be allocated"},
		{"quota", 409, `{"error":{"code":"OperationNotAllowed","message":"Operation could not be completed as it results in exceeding approved standardDSv5Family Cores quota. Additional details - Deployment Model: Resource Manager, Location: swedencentral, Current Limit: 10, Current Usage: 8, Additional Required: 4."}}`,
			provider.ErrNoCapacity, "OperationNotAllowed", "exceeding approved standardDSv5Family Cores quota"},
		{"quota in a detail", 409, `{"error":{"code":"Conflict","message":"outer","details":[{"code":"QuotaExceeded","message":"The regional quota is used up."}]}}`, provider.ErrNoCapacity, "QuotaExceeded", "The regional quota is used up"},
		{"size not in region", 400, `{"error":{"code":"InvalidParameter","message":"The requested VM size Standard_D2s_v9 is not available in the current region."}}`, provider.ErrNoCapacity, "InvalidParameter", "not available in the current region"},
		{"forbidden", 403, `{"error":{"code":"AuthorizationFailed","message":"The client 'x' with object id 'y' does not have authorization to perform action 'Microsoft.Compute/virtualMachines/write' over scope 'z' or the scope is invalid."}}`,
			provider.ErrUnauthorized, "AuthorizationFailed", "does not have authorization"},
		{"token expired", 401, `{"error":{"code":"ExpiredAuthenticationToken","message":"The access token expiry UTC time is earlier than current UTC time."}}`, provider.ErrUnauthorized, "ExpiredAuthenticationToken", "access token"},
		{"not found", 404, `{"error":{"code":"ResourceNotFound","message":"The Resource 'Microsoft.Compute/virtualMachines/salvo-x' under resource group 'salvo' was not found."}}`, provider.ErrNotFound, "ResourceNotFound", "was not found"},
		{"not registered", 409, `{"error":{"code":"MissingSubscriptionRegistration","message":"The subscription is not registered to use namespace 'Microsoft.Compute'."}}`, nil, "MissingSubscriptionRegistration", "register the resource providers"},
		{"other", 400, `{"error":{"code":"InvalidParameter","message":"The value of parameter osDisk.diskSizeGB is invalid."}}`, nil, "InvalidParameter", "osDisk.diskSizeGB is invalid"},
		{"not json", 502, `<html>Bad Gateway</html>`, nil, "", "Azure could not"},
	}
	for _, c := range cases {
		err := translate(responseError(c.status, c.body), "make the server salvo-x")
		var ue *Error
		if !errors.As(err, &ue) {
			t.Errorf("%s: not a user error: %T", c.name, err)
			continue
		}
		if c.kind != nil && !errors.Is(err, c.kind) {
			t.Errorf("%s: errors.Is(%v) is false: %v", c.name, c.kind, err)
		}
		if c.kind == nil && (errors.Is(err, provider.ErrNoCapacity) || errors.Is(err, provider.ErrUnauthorized) || errors.Is(err, provider.ErrNotFound)) {
			t.Errorf("%s: must have no kind: %v", c.name, err)
		}
		if ue.Code != c.code {
			t.Errorf("%s: code %q, want %q", c.name, ue.Code, c.code)
		}
		msg := err.Error()
		if !strings.Contains(msg, c.says) {
			t.Errorf("%s: message lacks %q: %s", c.name, c.says, msg)
		}
		if c.code != "" && !strings.Contains(msg, c.code) {
			t.Errorf("%s: message lacks the error code: %s", c.name, msg)
		}
		for _, raw := range []string{`{"error"`, `"code":`, "RESPONSE", "http://aka.ms", "https://aka.ms", "\n"} {
			if strings.Contains(msg, raw) {
				t.Errorf("%s: message holds raw API output %q: %s", c.name, raw, msg)
			}
		}
		if !strings.HasSuffix(msg, ".") {
			t.Errorf("%s: message must end as a sentence: %s", c.name, msg)
		}
	}
}

func TestTranslateKeepsPlainErrors(t *testing.T) {
	if translate(nil, "x") != nil {
		t.Error("nil stays nil")
	}
	if err := translate(context.Canceled, "x"); err != context.Canceled {
		t.Errorf("a cancel must stay a cancel: %v", err)
	}
	if err := translate(context.DeadlineExceeded, "x"); err != context.DeadlineExceeded {
		t.Errorf("a timeout must stay a timeout: %v", err)
	}
	own := userErr(provider.ErrUnauthorized, "Run `az login`.")
	if err := translate(own, "x"); err != own {
		t.Errorf("a user error must pass through: %v", err)
	}
	err := translate(errors.New("dial tcp: lookup management.azure.com: no such host\nmore"), "list the regions")
	if !strings.Contains(err.Error(), "could not reach Azure") || strings.Contains(err.Error(), "\n") {
		t.Errorf("network error: %v", err)
	}
	if !isNotFound(responseError(404, `{"error":{"code":"ResourceGroupNotFound","message":"x"}}`)) || isNotFound(responseError(409, `{}`)) || isNotFound(nil) {
		t.Error("isNotFound")
	}
	if !isConflict(responseError(412, `{"error":{"code":"PreconditionFailed","message":"x"}}`)) || isConflict(responseError(404, `{}`)) {
		t.Error("isConflict")
	}
}

func TestParseErrorBody(t *testing.T) {
	codes, msg := parseErrorBody([]byte(`{"error":{"code":"DeploymentFailed","message":"{\"error\":{\"code\":\"AllocationFailed\",\"message\":\"No capacity.\"}}"}}`))
	if msg != "No capacity." || len(codes) != 2 || codes[1] != "AllocationFailed" {
		t.Errorf("nested JSON in the message: %v %q", codes, msg)
	}
	codes, msg = parseErrorBody([]byte(`{"code":"NotFound","message":"Old shape."}`))
	if msg != "Old shape." || len(codes) != 1 || codes[0] != "NotFound" {
		t.Errorf("old shape: %v %q", codes, msg)
	}
	if codes, msg := parseErrorBody([]byte(`garbage`)); codes != nil || msg != "" {
		t.Errorf("garbage: %v %q", codes, msg)
	}
	if got := plain("  Allocation failed.\n  Try later.   Read more about it at http://x  "); got != "Allocation failed. Try later" {
		t.Errorf("plain: %q", got)
	}
}
