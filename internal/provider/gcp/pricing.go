package gcp

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"

	cloudbilling "google.golang.org/api/cloudbilling/v1"
)

// Compute Engine has no price per machine type. It sells vCPUs and memory by
// family and region, and a type costs vCPUs x core price + GB x memory price.
//
// There are two sources for the unit prices, and each price says which one it
// came from:
//
//   - SourceCatalog: the Cloud Billing Catalog API, read at the moment of the
//     call. It needs the Cloud Billing API to be on in the project.
//   - SourceTable: the table in pricetable.go, which is a copy from the day
//     tableDate.
const (
	SourceCatalog = "catalog"
	SourceTable   = "table"

	// computeService is the ID of Compute Engine in the catalog.
	computeService = "services/6F81-5844-456A"

	// hoursPerMonth is how Google turns a price per month into one per hour.
	hoursPerMonth = 730.0
)

// rate is the price of a family: per vCPU and hour, per GB of memory and hour.
type rate struct{ core, ram float64 }

func (r rate) ok() bool { return r.core > 0 && r.ram > 0 }

// familyPrice is the price of one family in one region.
type familyPrice struct {
	onDemand rate
	// spot is zero when the family has no Spot price.
	spot rate
	// source is SourceCatalog or SourceTable.
	source string
}

// priceBook holds all prices of one region.
type priceBook struct {
	region   string
	families map[string]familyPrice
	// disk is one GB of pd-balanced per month.
	disk       float64
	diskSource string
	// ip and spotIP are an external IPv4 address per hour.
	ip, spotIP float64
	// reason says why the table was used, when the catalog was not read.
	reason string
}

// server returns the price of one hour of a server: on demand and Spot. cpus
// is the count of vCPUs that Google charges.
func (b *priceBook) server(fam string, cpus, memGB float64) (hourly, spotHourly float64) {
	fp, ok := b.families[fam]
	if !ok || !fp.onDemand.ok() {
		return 0, 0
	}
	bootDisk := bootDiskGB * b.disk / hoursPerMonth
	hourly = round(cpus*fp.onDemand.core+memGB*fp.onDemand.ram+bootDisk+b.ip, 6)
	if fp.spot.ok() {
		spotHourly = round(cpus*fp.spot.core+memGB*fp.spot.ram+bootDisk+b.spotIP, 6)
	}
	return hourly, spotHourly
}

// source names the sources of the server prices of the book.
func (b *priceBook) source() string {
	seen := map[string]bool{}
	for _, fp := range b.families {
		seen[fp.source] = true
	}
	switch {
	case seen[SourceCatalog] && seen[SourceTable]:
		return SourceCatalog + "+" + SourceTable
	case seen[SourceCatalog]:
		return SourceCatalog
	}
	return SourceTable
}

func round(v float64, digits int) float64 {
	m := math.Pow(10, float64(digits))
	return math.Round(v*m) / m
}

// ---- the table ----

// tableRates returns the prices of a family in a region from the table.
func tableRates(region, fam string) (onDemand, spot rate) {
	f, ok := families[fam]
	if !ok {
		return rate{}, rate{}
	}
	factor := tableUnknownFactor
	rp, known := regionTable[region]
	if known {
		factor = rp.older
		if f.newer {
			factor = rp.newer
		}
		if odd, ok := rp.odd[fam]; ok {
			factor = odd
		}
	}
	onDemand = rate{core: f.core * factor, ram: f.ram * factor}
	// The Spot share of a family that the table does not have in this
	// region is the share in the base region, and else a guess.
	share, ok := rp.spot[fam]
	if !ok {
		share, ok = regionTable[tableBase].spot[fam]
	}
	if !ok {
		share = tableUnknownSpot
	}
	spot = rate{core: onDemand.core * share, ram: onDemand.ram * share}
	return onDemand, spot
}

// tableDisk returns the price of one GB of pd-balanced per month.
func tableDisk(region string) float64 {
	if rp, ok := regionTable[region]; ok && rp.disk > 0 {
		return rp.disk
	}
	return tableUnknownDisk
}

// ---- the catalog ----

type skuKey struct {
	region, family string
	ram, spot      bool
}

// pick is the price of the SKU that won for a key. When two SKUs fit, the
// one with the shorter description wins: the plain SKU, not a variant of it.
type pick struct {
	price float64
	chars int
}

func (p *pick) take(price float64, desc string) {
	if p.chars == 0 || len(desc) < p.chars {
		p.price, p.chars = price, len(desc)
	}
}

// catalog is the part of the price list of Compute Engine that Salvo needs.
type catalog struct {
	rates      map[skuKey]*pick
	disks      map[string]*pick
	ip, spotIP pick
}

func newCatalog() *catalog {
	return &catalog{rates: map[skuKey]*pick{}, disks: map[string]*pick{}}
}

// The SKU of a predefined machine type reads, for example:
//
//	N2 Instance Core running in Netherlands
//	Spot Preemptible N2D AMD Instance Ram running in Frankfurt
//	Compute optimized Core running in Americas
//
// Custom types, sole tenancy, commitments and reservations have other words
// in front of "Core" or "Ram", so they match no family name.
var skuRE = regexp.MustCompile(`^(Spot Preemptible )?(.+) (Core|Ram) running in .+$`)

var familyBySKUName = func() map[string]string {
	m := map[string]string{}
	for id, f := range families {
		for _, n := range f.names {
			m[n] = id
		}
	}
	return m
}()

// skuPrice returns the price of a SKU in US dollars per usage unit, and the
// unit ("h", "GiBy.h", "GiBy.mo").
func skuPrice(sku *cloudbilling.Sku) (price float64, unit string, ok bool) {
	if len(sku.PricingInfo) == 0 || sku.PricingInfo[0].PricingExpression == nil {
		return 0, "", false
	}
	ex := sku.PricingInfo[0].PricingExpression
	if len(ex.TieredRates) == 0 {
		return 0, "", false
	}
	// A SKU with a free first tier has the paid price in the last tier.
	m := ex.TieredRates[len(ex.TieredRates)-1].UnitPrice
	if m == nil {
		return 0, "", false
	}
	if m.CurrencyCode != "" && m.CurrencyCode != currency {
		return 0, "", false
	}
	price = float64(m.Units) + float64(m.Nanos)/1e9
	return price, ex.UsageUnit, price > 0
}

// add reads one SKU into the catalog and skips what Salvo does not need.
func (c *catalog) add(sku *cloudbilling.Sku) {
	if sku == nil || sku.Category == nil {
		return
	}
	price, unit, ok := skuPrice(sku)
	if !ok {
		return
	}
	desc := strings.TrimSpace(sku.Description)
	usage := sku.Category.UsageType
	switch sku.Category.ResourceFamily {
	case "Network":
		if unit != "h" {
			return
		}
		switch desc {
		case "External IP Charge on a Standard VM":
			c.ip.take(price, desc)
		case "External IP Charge on a Spot Preemptible VM":
			c.spotIP.take(price, desc)
		}

	case "Storage":
		if usage != "OnDemand" || unit != "GiBy.mo" || !strings.HasPrefix(desc, "Balanced PD Capacity") {
			return
		}
		for _, region := range sku.ServiceRegions {
			pk := c.disks[region]
			if pk == nil {
				pk = &pick{}
				c.disks[region] = pk
			}
			pk.take(price, desc)
		}

	case "Compute":
		m := skuRE.FindStringSubmatch(desc)
		if m == nil {
			return
		}
		spot := m[1] != ""
		if (spot && usage != "Preemptible") || (!spot && usage != "OnDemand") {
			return
		}
		fam, ok := familyBySKUName[m[2]]
		if !ok {
			return
		}
		ram := m[3] == "Ram"
		if (ram && unit != "GiBy.h") || (!ram && unit != "h") {
			return
		}
		for _, region := range sku.ServiceRegions {
			k := skuKey{region: region, family: fam, ram: ram, spot: spot}
			pk := c.rates[k]
			if pk == nil {
				pk = &pick{}
				c.rates[k] = pk
			}
			pk.take(price, desc)
		}
	}
}

func (c *catalog) rate(region, fam string, spot bool) rate {
	var r rate
	if pk := c.rates[skuKey{region: region, family: fam, spot: spot}]; pk != nil {
		r.core = pk.price
	}
	if pk := c.rates[skuKey{region: region, family: fam, ram: true, spot: spot}]; pk != nil {
		r.ram = pk.price
	}
	return r
}

// fetchCatalog reads all SKUs of Compute Engine. The list is long (tens of
// thousands of SKUs), so the request asks for the few fields that are used.
func (p *Provider) fetchCatalog(ctx context.Context) (*catalog, error) {
	svc, err := p.billing(ctx)
	if err != nil {
		return nil, err
	}
	c := newCatalog()
	err = svc.Services.Skus.List(computeService).
		CurrencyCode(currency).
		PageSize(5000).
		Fields("nextPageToken", "skus(description,serviceRegions,category(resourceFamily,usageType),pricingInfo(pricingExpression(usageUnit,tieredRates(unitPrice))))").
		Pages(ctx, func(l *cloudbilling.ListSkusResponse) error {
			for _, sku := range l.Skus {
				c.add(sku)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	if len(c.rates) == 0 {
		return nil, errors.New("the catalog holds no price of a known machine family")
	}
	return c, nil
}

// loadCatalog returns the catalog and reads it at the first call. A Provider
// tries once: when the read fails, every later call gets the same error and
// the prices come from the table.
func (p *Provider) loadCatalog(ctx context.Context) (*catalog, error) {
	p.priceMu.Lock()
	defer p.priceMu.Unlock()
	if p.catalogDone {
		return p.catalog, p.catalogErr
	}
	cctx, cancel := context.WithTimeout(ctx, p.catalogTimeout)
	defer cancel()
	c, err := p.fetchCatalog(cctx)
	if err != nil && ctx.Err() != nil {
		// The caller gave up. That says nothing about the catalog.
		return nil, ctx.Err()
	}
	p.catalog, p.catalogErr, p.catalogDone = c, err, true
	return c, err
}

// priceBook returns the prices of a region. It fails only when the context
// ends: a catalog that cannot be read gives the prices of the table.
func (p *Provider) priceBook(ctx context.Context, region string) (*priceBook, error) {
	c, err := p.loadCatalog(ctx)
	if cerr := ctx.Err(); cerr != nil {
		return nil, cerr
	}
	return buildBook(region, c, err), nil
}

// buildBook merges the catalog and the table for one region. c may be nil.
// Each family takes the catalog when it has both the vCPU and the memory
// price of the region, and else the table.
func buildBook(region string, c *catalog, catalogErr error) *priceBook {
	b := &priceBook{
		region:     region,
		families:   make(map[string]familyPrice, len(families)),
		disk:       tableDisk(region),
		diskSource: SourceTable,
		ip:         tableIPHourly,
		spotIP:     tableSpotIPHourly,
	}
	if catalogErr != nil {
		b.reason = catalogReason(catalogErr)
	}
	for fam := range families {
		if c != nil {
			if od := c.rate(region, fam, false); od.ok() {
				fp := familyPrice{onDemand: od, source: SourceCatalog}
				// Spot counts only with both prices. A family with no
				// Spot SKU in the region has no Spot price.
				if sp := c.rate(region, fam, true); sp.ok() {
					fp.spot = sp
				}
				b.families[fam] = fp
				continue
			}
		}
		od, sp := tableRates(region, fam)
		b.families[fam] = familyPrice{onDemand: od, spot: sp, source: SourceTable}
	}
	if c != nil {
		if pk := c.disks[region]; pk != nil && pk.price > 0 {
			b.disk, b.diskSource = pk.price, SourceCatalog
		}
		if c.ip.price > 0 {
			b.ip = c.ip.price
		}
		if c.spotIP.price > 0 {
			b.spotIP = c.spotIP.price
		}
	}
	return b
}

// catalogReason says in plain words why the catalog could not be read.
func catalogReason(err error) string {
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "has not been used") || strings.Contains(low, "disabled") || strings.Contains(low, "accessnotconfigured"):
		return "The Cloud Billing API is off in the project, so the prices come from a table of " + tableDate + "."
	case errors.Is(err, context.DeadlineExceeded):
		return "The price list of Google took too long to load, so the prices come from a table of " + tableDate + "."
	}
	return "The price list of Google could not be read, so the prices come from a table of " + tableDate + "."
}

// knownDiskPrice returns the price of one GB of pd-balanced per month
// without a call to the network: from the catalog when it is in memory, and
// else from the table.
func (p *Provider) knownDiskPrice(region string) (price float64, source string) {
	if p.priceMu.TryLock() {
		c := p.catalog
		p.priceMu.Unlock()
		if c != nil {
			if pk := c.disks[region]; pk != nil && pk.price > 0 {
				return pk.price, SourceCatalog
			}
		}
	}
	return tableDisk(region), SourceTable
}

// PriceInfo says where the prices of a location come from.
type PriceInfo struct {
	// Servers is SourceCatalog, SourceTable, or "catalog+table" when the
	// catalog lacks some families of the region.
	Servers string
	// Volumes is SourceCatalog or SourceTable.
	Volumes string
	// Reason says why the table was used, or is empty.
	Reason string
	// TableDate is the day of the prices in the table.
	TableDate string
}

// PriceInfo reports which source gave the prices of a location. It reads the
// catalog when this Provider has not tried yet.
func (p *Provider) PriceInfo(ctx context.Context, location string) (PriceInfo, error) {
	zone, err := zoneOf(location)
	if err != nil {
		return PriceInfo{}, err
	}
	b, err := p.priceBook(ctx, regionOf(zone))
	if err != nil {
		return PriceInfo{}, err
	}
	return PriceInfo{Servers: b.source(), Volumes: b.diskSource, Reason: b.reason, TableDate: tableDate}, nil
}
