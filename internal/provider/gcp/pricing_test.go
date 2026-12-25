package gcp

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/AC40/salvo/internal/provider"
	cloudbilling "google.golang.org/api/cloudbilling/v1"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// testSKUs is a cut of the catalog for the Netherlands, with the kinds of
// SKU that must not be taken for the price of a predefined type.
func testSKUs() []*cloudbilling.Sku {
	nl := "europe-west4"
	// A SKU with a free first tier. The price is not the one of the table,
	// so the test sees which tier was read.
	twoTiers := mkSKU("External IP Charge on a Standard VM", "Network", "IpAddress", "OnDemand", "h", 0.006, "global")
	twoTiers.PricingInfo[0].PricingExpression.TieredRates = []*cloudbilling.TierRate{
		{StartUsageAmount: 0, UnitPrice: &cloudbilling.Money{CurrencyCode: "USD"}},
		{StartUsageAmount: 1, UnitPrice: &cloudbilling.Money{CurrencyCode: "USD", Nanos: 6000000}},
	}
	euro := mkSKU("E2 Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 9.99, nl)
	euro.PricingInfo[0].PricingExpression.TieredRates[0].UnitPrice.CurrencyCode = "EUR"
	return []*cloudbilling.Sku{
		// The prices that count.
		mkSKU("E2 Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.024006, nl),
		mkSKU("E2 Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.003217, nl),
		mkSKU("Spot Preemptible E2 Instance Core running in Netherlands", "Compute", "CPU", "Preemptible", "h", 0.0144, nl),
		mkSKU("Spot Preemptible E2 Instance Ram running in Netherlands", "Compute", "RAM", "Preemptible", "GiBy.h", 0.00193, nl),
		mkSKU("N2D AMD Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.03028, nl),
		mkSKU("N2D AMD Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.004058, nl),
		mkSKU("C4A Arm Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.0324, nl),
		mkSKU("C4A Arm Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.003686, nl),
		mkSKU("Compute optimized Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.03741, nl),
		mkSKU("Compute optimized Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.005015, nl),
		mkSKU("Balanced PD Capacity in Netherlands", "Storage", "SSD", "OnDemand", "GiBy.mo", 0.11, nl),
		twoTiers,
		mkSKU("External IP Charge on a Spot Preemptible VM", "Network", "IpAddress", "OnDemand", "h", 0.003, "global"),

		// N2 has a vCPU price and no memory price here: the table must fill in.
		mkSKU("N2 Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.0348, nl),

		// Other regions.
		mkSKU("E2 Instance Core running in Americas", "Compute", "CPU", "OnDemand", "h", 0.021811, "us-central1", "us-east1", "us-west1"),
		mkSKU("E2 Instance Ram running in Americas", "Compute", "RAM", "OnDemand", "GiBy.h", 0.002923, "us-central1", "us-east1", "us-west1"),
		mkSKU("Balanced PD Capacity", "Storage", "SSD", "OnDemand", "GiBy.mo", 0.1, "us-central1", "us-east1", "us-west1"),

		// Not the price of a predefined type.
		mkSKU("E2 Custom Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.9, nl),
		mkSKU("N2D AMD Custom Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.9, nl),
		mkSKU("N2D AMD Custom Extended Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "GiBy.h", 0.9, nl),
		mkSKU("Sole Tenancy Premium for E2 Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.9, nl),
		mkSKU("Commitment v1: E2 Cpu in Netherlands for 1 Year", "Compute", "CPU", "Commit1Yr", "h", 0.9, nl),
		mkSKU("Commitment v1: E2 Ram in Netherlands for 3 Year", "Compute", "RAM", "Commit3Yr", "GiBy.h", 0.9, nl),
		mkSKU("C4A Instance Local SSD running in Netherlands", "Compute", "LocalSSD", "OnDemand", "GiBy.mo", 0.9, nl),
		mkSKU("Memory-optimized Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.9, nl),
		mkSKU("Regional Balanced PD Capacity in Netherlands", "Storage", "SSD", "OnDemand", "GiBy.mo", 0.22, nl),
		mkSKU("SSD backed PD Capacity in Netherlands", "Storage", "SSD", "OnDemand", "GiBy.mo", 0.187, nl),
		mkSKU("Static Ip Charge in Netherlands", "Network", "IpAddress", "OnDemand", "h", 0.01, nl),
		// A Spot SKU that the catalog files as on demand, a wrong unit,
		// another currency, and a SKU with no price.
		mkSKU("Spot Preemptible N2D AMD Instance Core running in Netherlands", "Compute", "CPU", "OnDemand", "h", 0.9, nl),
		mkSKU("E2 Instance Ram running in Netherlands", "Compute", "RAM", "OnDemand", "By.s", 0.0000009, nl),
		euro,
		{Description: "E2 Instance Core running in Netherlands", Category: &cloudbilling.Category{ResourceFamily: "Compute", UsageType: "OnDemand"}, ServiceRegions: []string{nl}},
		nil,
	}
}

func TestCatalogFromSKUs(t *testing.T) {
	c := newCatalog()
	for _, s := range testSKUs() {
		c.add(s)
	}
	b := buildBook("europe-west4", c, nil)

	e2 := b.families["e2"]
	if e2.source != SourceCatalog || !near(e2.onDemand.core, 0.024006) || !near(e2.onDemand.ram, 0.003217) {
		t.Errorf("e2 on demand = %+v", e2)
	}
	if !near(e2.spot.core, 0.0144) || !near(e2.spot.ram, 0.00193) {
		t.Errorf("e2 spot = %+v", e2.spot)
	}
	// N2D has no usable Spot SKU: no Spot price, and not the price of the table.
	n2d := b.families["n2d"]
	if n2d.source != SourceCatalog || !near(n2d.onDemand.ram, 0.004058) || n2d.spot.ok() {
		t.Errorf("n2d = %+v", n2d)
	}
	if c2 := b.families["c2"]; c2.source != SourceCatalog || !near(c2.onDemand.core, 0.03741) {
		t.Errorf("c2 (\"Compute optimized\") = %+v", c2)
	}
	if c4a := b.families["c4a"]; c4a.source != SourceCatalog || !near(c4a.onDemand.core, 0.0324) {
		t.Errorf("c4a = %+v", c4a)
	}
	// N2 lacks the memory price in the catalog: the whole family is from the table.
	n2 := b.families["n2"]
	wantOD, wantSpot := tableRates("europe-west4", "n2")
	if n2.source != SourceTable || n2.onDemand != wantOD || n2.spot != wantSpot {
		t.Errorf("n2 = %+v, want the table %+v", n2, wantOD)
	}
	if b.source() != SourceCatalog+"+"+SourceTable {
		t.Errorf("source = %q", b.source())
	}
	if b.diskSource != SourceCatalog || !near(b.disk, 0.11) {
		t.Errorf("disk = %v from %s", b.disk, b.diskSource)
	}
	if !near(b.ip, 0.006) || !near(b.spotIP, 0.003) {
		t.Errorf("ip = %v, spot ip = %v", b.ip, b.spotIP)
	}

	// A type costs vCPUs x core + GB x memory, plus the boot disk and the address.
	hourly, spot := b.server("e2", 4, 16)
	if want := 4*0.024006 + 16*0.003217 + 64*0.11/730 + 0.006; !near(hourly, want) {
		t.Errorf("e2-standard-4 = %v, want %v", hourly, want)
	}
	if want := 4*0.0144 + 16*0.00193 + 64*0.11/730 + 0.003; !near(spot, want) {
		t.Errorf("e2-standard-4 spot = %v, want %v", spot, want)
	}
	if _, spot := b.server("n2d", 4, 16); spot != 0 {
		t.Errorf("n2d has no Spot SKU, SpotHourly = %v", spot)
	}

	// The SKU of several regions counts for each of them.
	us := buildBook("us-east1", c, nil)
	if e := us.families["e2"]; e.source != SourceCatalog || !near(e.onDemand.core, 0.021811) {
		t.Errorf("e2 in us-east1 = %+v", e)
	}
	if !near(us.disk, 0.1) {
		t.Errorf("disk in us-east1 = %v", us.disk)
	}
	// A region that the catalog does not hold: everything from the table.
	if other := buildBook("europe-west3", c, nil); other.source() != SourceTable || other.diskSource != SourceTable {
		t.Errorf("europe-west3 = %s / %s, want the table", other.source(), other.diskSource)
	}
}

func TestTablePrices(t *testing.T) {
	// Public list prices of 2026-12-13 for the named machine type, vCPUs
	// and memory only, on demand and Spot.
	cases := []struct {
		region, family string
		cpus, memGB    float64
		want, wantSpot float64
	}{
		{"us-central1", "e2", 2, 8, 0.06701142, 0.040212},     // e2-standard-2
		{"us-central1", "n2", 8, 32, 0.388472, 0.233024},      // n2-standard-8
		{"us-central1", "t2d", 4, 16, 0.168984, 0.101392},     // t2d-standard-4
		{"us-central1", "t2a", 4, 16, 0.154, 0.082792},        // t2a-standard-4
		{"us-central1", "c3", 4, 16, 0.201608, 0.071424},      // c3-standard-4
		{"us-central1", "c2", 4, 16, 0.208808, 0.091784},      // c2-standard-4
		{"us-central1", "c4a", 4, 16, 0.1796, 0.107136},       // c4a-standard-4
		{"europe-west4", "e2", 4, 16, 0.14754408, 0.088536},   // e2-standard-4
		{"europe-west4", "n2", 8, 32, 0.427664, 0.150656},     // n2-standard-8
		{"europe-west4", "c3", 4, 16, 0.2116884, 0.127016},    // c3-standard-4
		{"europe-west3", "n2d", 4, 16, 0.217708, 0.124072},    // n2d-standard-4
		{"asia-south1", "n2d", 4, 16, 0.111532, 0.06692},      // a family with its own factor
		{"us-east5", "c3d", 4, 16, 0.204531592, 0.067936},     // the same
		{"asia-northeast1", "e2", 2, 8, 0.08596572, 0.051584}, // e2-standard-2
	}
	for _, c := range cases {
		od, sp := tableRates(c.region, c.family)
		got := c.cpus*od.core + c.memGB*od.ram
		if math.Abs(got-c.want) > c.want*0.003 {
			t.Errorf("%s %s (%v vCPU, %v GB): on demand %.6f, want %.6f", c.region, c.family, c.cpus, c.memGB, got, c.want)
		}
		if c.wantSpot > 0 {
			gotSpot := c.cpus*sp.core + c.memGB*sp.ram
			if math.Abs(gotSpot-c.wantSpot) > c.wantSpot*0.01 {
				t.Errorf("%s %s: spot %.6f, want %.6f", c.region, c.family, gotSpot, c.wantSpot)
			}
		}
	}

	// Every family has a price in every region, and Spot is cheaper.
	regions := append([]string{"mars-north1"}, regionOrder...)
	for _, region := range regions {
		for fam := range families {
			od, sp := tableRates(region, fam)
			if !od.ok() || !sp.ok() {
				t.Errorf("%s %s: no price: %+v %+v", region, fam, od, sp)
			}
			if sp.core >= od.core || sp.ram >= od.ram {
				t.Errorf("%s %s: Spot is not cheaper: %+v %+v", region, fam, od, sp)
			}
		}
		if d := tableDisk(region); d < 0.05 || d > 0.3 {
			t.Errorf("%s: disk price %v", region, d)
		}
	}
	if d := tableDisk("europe-west4"); !near(d, 0.11) {
		t.Errorf("pd-balanced in europe-west4 = %v, want 0.11", d)
	}
	// Each region of the location table has prices and the other way round.
	for _, r := range regionOrder {
		if _, ok := regionTable[r]; !ok {
			t.Errorf("region %s has no prices in the table", r)
		}
		if _, ok := regionPlaces[r]; !ok {
			t.Errorf("region %s has no city", r)
		}
	}
	if len(regionTable) != len(regionOrder) || len(regionPlaces) != len(regionOrder) {
		t.Errorf("tables differ in size: %d prices, %d places, %d in the order", len(regionTable), len(regionPlaces), len(regionOrder))
	}
}

func offerByType(t *testing.T, offers []provider.Offer, name string) provider.Offer {
	t.Helper()
	for _, o := range offers {
		if o.Type == name {
			return o
		}
	}
	t.Fatalf("no offer for %s in %d offers", name, len(offers))
	return provider.Offer{}
}

func TestOffersFromCatalog(t *testing.T) {
	f := newFake(t)
	f.skus = testSKUs()[:len(testSKUs())-1] // without the nil entry
	f.pageSize = 7                          // the SKU list and the type list come in pages
	p := f.provider()
	ctx := context.Background()

	offers, err := p.Offers(ctx, "europe-west4-a")
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.PriceInfo(ctx, "europe-west4-a")
	if err != nil {
		t.Fatal(err)
	}
	if info.Servers != "catalog+table" || info.Volumes != SourceCatalog || info.Reason != "" {
		t.Errorf("PriceInfo = %+v", info)
	}

	e2 := offerByType(t, offers, "e2-standard-4")
	if want := 4*0.024006 + 16*0.003217 + 64*0.11/730 + 0.006; !near(e2.Hourly, want) {
		t.Errorf("e2-standard-4 Hourly = %v, want %v", e2.Hourly, want)
	}
	if want := 4*0.0144 + 16*0.00193 + 64*0.11/730 + 0.003; !near(e2.SpotHourly, want) {
		t.Errorf("e2-standard-4 SpotHourly = %v, want %v", e2.SpotHourly, want)
	}
	if !e2.Available || e2.Arch != provider.ArchAMD64 || e2.CPUs != 4 || e2.MemGB != 16 || e2.Family != "e2" ||
		e2.Currency != "USD" || e2.GPU != "" || !e2.Dedicated || e2.DiskGB != 64 {
		t.Errorf("e2-standard-4 = %+v", e2)
	}
	// e2-medium shows 2 vCPUs and is charged for 1.
	med := offerByType(t, offers, "e2-medium")
	if want := 1*0.024006 + 4*0.003217 + 64*0.11/730 + 0.006; !near(med.Hourly, want) || med.CPUs != 2 || med.Dedicated {
		t.Errorf("e2-medium = %+v, want Hourly %v", med, want)
	}
	// The catalog has no Spot price for N2D.
	if o := offerByType(t, offers, "n2d-standard-4"); o.SpotHourly != 0 || o.Hourly <= 0 {
		t.Errorf("n2d-standard-4 = %+v", o)
	}

	price, err := p.VolumeMonthly(ctx, "europe-west4-a")
	if err != nil || !near(price, 0.11) {
		t.Errorf("VolumeMonthly = %v, %v", price, err)
	}
	// One Provider reads the catalog once, however many prices are asked.
	if _, err := p.Offers(ctx, "us-central1-a"); err != nil {
		t.Fatal(err)
	}
	pages := (len(f.skus) + f.pageSize - 1) / f.pageSize
	if f.skuCalls != pages {
		t.Errorf("the catalog was read with %d requests, want %d (one pass)", f.skuCalls, pages)
	}
	// A volume shows its price per month from the catalog that is in memory.
	v, _, err := p.EnsureVolume(ctx, provider.VolumeSpec{Name: "salvo-x-home", Location: "europe-west4-a", SizeGB: 50, Machine: "x"})
	if err != nil || !near(v.Monthly, 5.5) {
		t.Errorf("Volume.Monthly = %v, %v; want 5.5", v, err)
	}
}

func TestOffersFromTable(t *testing.T) {
	f := newFake(t)
	f.billingStatus = 403 // the Cloud Billing API is off
	p := f.provider()
	ctx := context.Background()

	offers, err := p.Offers(ctx, "europe-west4-a")
	if err != nil {
		t.Fatal(err)
	}
	info, _ := p.PriceInfo(ctx, "europe-west4-a")
	if info.Servers != SourceTable || info.Volumes != SourceTable || info.Reason == "" || info.TableDate != tableDate {
		t.Errorf("PriceInfo = %+v", info)
	}
	if f.skuCalls != 1 {
		t.Errorf("a failed catalog was asked %d times, want 1", f.skuCalls)
	}

	byType := map[string]provider.Offer{}
	for _, o := range offers {
		byType[o.Type] = o
	}
	// What is offered and what is not.
	for _, name := range []string{"e2-micro", "e2-small", "c3-standard-4-lssd", "c3-standard-192-metal", "n1-standard-1", "m3-megamem-64", "g2-standard-4"} {
		if _, ok := byType[name]; ok {
			t.Errorf("%s must not be offered", name)
		}
	}
	for _, name := range []string{"e2-medium", "e2-standard-2", "e2-standard-4", "e2-highcpu-8", "n2-standard-8", "n2d-standard-4", "t2d-standard-4", "c3-standard-4", "c3d-highmem-4", "t2a-standard-4"} {
		o, ok := byType[name]
		if !ok || !o.Available || o.Hourly <= 0 || o.SpotHourly <= 0 || o.SpotHourly >= o.Hourly {
			t.Errorf("%s = %+v (found %v), want an available offer with both prices", name, o, ok)
		}
	}
	// Hyperdisk-only families cannot take the volume: listed, not available.
	for _, name := range []string{"n4-standard-4", "c4-standard-4", "c4a-standard-4"} {
		o, ok := byType[name]
		if !ok || o.Available || o.Hourly <= 0 {
			t.Errorf("%s = %+v (found %v), want listed and not available", name, o, ok)
		}
	}
	if o := byType["n2-standard-2"]; o.Available {
		t.Errorf("a deprecated type must not be available: %+v", o)
	}
	if byType["t2a-standard-4"].Arch != provider.ArchARM64 || byType["c4a-standard-4"].Arch != provider.ArchARM64 || byType["c3-standard-4"].Arch != provider.ArchAMD64 {
		t.Errorf("wrong architecture: t2a=%s c4a=%s c3=%s", byType["t2a-standard-4"].Arch, byType["c4a-standard-4"].Arch, byType["c3-standard-4"].Arch)
	}
	if got := byType["c4-standard-4"].MemGB; got != 15 {
		t.Errorf("c4-standard-4 MemGB = %v, want 15", got)
	}

	// e2-standard-4 in europe-west4 from the table, with boot disk and address.
	od, sp := tableRates("europe-west4", "e2")
	want := 4*od.core + 16*od.ram + 64*0.11/730 + 0.005
	if got := byType["e2-standard-4"].Hourly; !near(got, want) {
		t.Errorf("e2-standard-4 Hourly = %v, want %v", got, want)
	}
	wantSpot := 4*sp.core + 16*sp.ram + 64*0.11/730 + 0.0025
	if got := byType["e2-standard-4"].SpotHourly; !near(got, wantSpot) {
		t.Errorf("e2-standard-4 SpotHourly = %v, want %v", got, wantSpot)
	}
	// Sorted by price.
	for i := 1; i < len(offers); i++ {
		if offers[i].Hourly < offers[i-1].Hourly {
			t.Errorf("offers are not sorted by price at %d", i)
		}
	}

	price, err := p.VolumeMonthly(ctx, "europe-west4-a")
	if err != nil || !near(price, 0.11) {
		t.Errorf("VolumeMonthly = %v, %v", price, err)
	}
	// A zone of a region that no table knows still gets offers with prices.
	moon, err := p.Offers(ctx, "moon-base1-a")
	if err != nil || len(moon) == 0 || offerByType(t, moon, "e2-standard-2").Hourly <= 0 {
		t.Errorf("unknown region: %d offers, %v", len(moon), err)
	}
}

func TestPricesHonorCancel(t *testing.T) {
	f := newFake(t)
	f.skus = testSKUs()[:3]
	p := f.provider()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Offers(ctx, "europe-west4-a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Offers with a cancelled context = %v", err)
	}
	// The cancelled try is not remembered as "the catalog is broken".
	info, err := p.PriceInfo(context.Background(), "europe-west4-a")
	if err != nil || info.Volumes != SourceTable || info.Servers != "catalog+table" {
		t.Fatalf("PriceInfo after a cancelled try = %+v, %v", info, err)
	}
}
