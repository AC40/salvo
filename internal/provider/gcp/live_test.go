//go:build live

package gcp

import (
	"context"
	"math"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/conformance"
)

// The live test makes real resources in a real project. It costs a few cents
// and deletes what it made.
//
//	GCP_PROJECT_ID=my-project \
//	GCP_SERVICE_ACCOUNT_JSON_FILE=$HOME/keys/salvo.json \
//	go test -tags live -run TestLive -timeout 40m -v ./internal/provider/gcp/
//
// Without GCP_SERVICE_ACCOUNT_JSON_FILE it uses Application Default
// Credentials (gcloud auth application-default login).
//
// More variables: GCP_ZONE (default europe-west4-a), GCP_ARCH (amd64 or
// arm64), GCP_SKIP_IMAGE=1 to leave out the image.

func liveProvider(t *testing.T) *Provider {
	t.Helper()
	project := os.Getenv("GCP_PROJECT_ID")
	if project == "" {
		t.Skip("GCP_PROJECT_ID is not set")
	}
	creds := provider.Credentials{FieldProject: project}
	if file := os.Getenv("GCP_SERVICE_ACCOUNT_JSON_FILE"); file != "" {
		key, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read GCP_SERVICE_ACCOUNT_JSON_FILE: %v", err)
		}
		creds[FieldKey] = string(key)
	}
	p, err := newProvider(creds)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func liveZone() string {
	if z := os.Getenv("GCP_ZONE"); z != "" {
		return z
	}
	return DefaultZone
}

func TestLive(t *testing.T) {
	p := liveProvider(t)
	conformance.Run(t, p, conformance.Options{
		Location:     liveZone(),
		Arch:         os.Getenv("GCP_ARCH"),
		SkipImage:    os.Getenv("GCP_SKIP_IMAGE") != "",
		ReadUserData: `curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/attributes/salvo-config`,
	})
}

// TestLivePrices costs nothing. It shows where the prices come from, and how
// far the table in pricetable.go is from the catalog of today. Run it to
// learn when the table needs new numbers.
func TestLivePrices(t *testing.T) {
	p := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	zone := liveZone()
	region := regionOf(zone)

	start := time.Now()
	info, err := p.PriceInfo(ctx, zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("server prices: %s, volume price: %s, catalog read in %s", info.Servers, info.Volumes, time.Since(start).Round(time.Millisecond))
	if info.Reason != "" {
		t.Logf("reason: %s", info.Reason)
	}
	if info.Servers == SourceTable {
		t.Errorf("the catalog gave no server price for %s. The provider works with the table of %s, but check why: is the Cloud Billing API on in the project?", region, tableDate)
		return
	}

	book, err := p.priceBook(ctx, region)
	if err != nil {
		t.Fatal(err)
	}
	fams := make([]string, 0, len(families))
	for f := range families {
		fams = append(fams, f)
	}
	sort.Strings(fams)
	for _, fam := range fams {
		got := book.families[fam]
		od, sp := tableRates(region, fam)
		if got.source != SourceCatalog {
			t.Logf("%-4s not in the catalog for %s (the family may not exist there)", fam, region)
			continue
		}
		drift := func(a, b float64) float64 {
			if b == 0 {
				return 0
			}
			return math.Abs(a/b-1) * 100
		}
		t.Logf("%-4s vCPU %.6f (table %.6f, %.1f %% off)  GB %.6f (table %.6f, %.1f %% off)  spot vCPU %.6f (table %.6f)",
			fam, got.onDemand.core, od.core, drift(got.onDemand.core, od.core),
			got.onDemand.ram, od.ram, drift(got.onDemand.ram, od.ram), got.spot.core, sp.core)
		if d := drift(got.onDemand.core, od.core); d > 5 {
			t.Errorf("%s: the on-demand vCPU price of the table is %.1f %% off. Update pricetable.go.", fam, d)
		}
		if !got.spot.ok() {
			t.Errorf("%s: the catalog has an on-demand price and no Spot price. Check the SKU names in pricing.go.", fam)
		}
	}
	t.Logf("pd-balanced: %.4f per GB and month (table %.4f)", book.disk, tableDisk(region))
	t.Logf("external address: %.4f per hour, Spot %.4f (table %.4f and %.4f)", book.ip, book.spotIP, tableIPHourly, tableSpotIPHourly)

	offers, err := p.Offers(ctx, zone)
	if err != nil {
		t.Fatal(err)
	}
	shown := 0
	for _, o := range offers {
		if o.Available && shown < 8 {
			t.Logf("%-18s %-5s %3d vCPU %6.1f GB  %.4f on demand  %.4f Spot", o.Type, o.Arch, o.CPUs, o.MemGB, o.Hourly, o.SpotHourly)
			shown++
		}
	}
	if shown == 0 {
		t.Errorf("no available offer in %s out of %d", zone, len(offers))
	}
}
