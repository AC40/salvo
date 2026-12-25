package azure

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/AC40/salvo/internal/provider"
)

// catalogTTL is how long the sizes and prices of a region stay in memory.
// Azure changes prices at most once a month. Quota is read fresh every time.
const catalogTTL = time.Hour

// size is one virtual machine size of a region, as the Resource SKUs API
// describes it.
type size struct {
	Name string
	// Family is the short name of the series, for example "Dsv5".
	Family string
	// QuotaFamily is the name under which the Usage API counts the CPUs of
	// this size, for example "standardDSv5Family".
	QuotaFamily string
	Series      string // B, D, E or F
	Arch        string
	CPUs        int
	MemGB       float64
	// NVMeOnly is true when the size has no SCSI disk controller. Such a
	// server must be created with the NVMe controller.
	NVMeOnly bool
	// Spot is true when the size can run as a Spot machine.
	Spot bool
	// FastNetwork is true when the size supports accelerated networking.
	FastNetwork bool
	// Restricted is true when Azure does not sell the size to this
	// subscription in the region.
	Restricted bool
}

// price is the pay-as-you-go price of a size per hour, in US dollars.
type price struct {
	Hourly float64
	Spot   float64
}

// quota is how many CPUs the subscription may still start in a region, by
// the lower-case name of the counter. A counter that is missing has no limit
// that Salvo knows about.
type quota map[string]int64

const (
	quotaRegion = "cores"            // all CPUs of the region
	quotaSpot   = "lowprioritycores" // all Spot CPUs of the region
)

func (q quota) allows(counter string, cpus int) bool {
	free, ok := q[strings.ToLower(counter)]
	return !ok || free >= int64(cpus)
}

// catalog is what Salvo knows about the sizes of one region.
type catalog struct {
	fetched time.Time
	sizes   map[string]size // by lower-case name
	prices  map[string]price
}

// sizeNameRE splits a size name: Standard_ + series letters + CPU count +
// an optional constrained CPU count + feature letters + an optional
// accelerator + the version. Sizes without a version are old generations.
var sizeNameRE = regexp.MustCompile(`^Standard_([A-Z]+)(\d+)(-\d+)?([a-z]*)(?:_([A-Za-z0-9]+))?_v(\d+)$`)

// minVersion is the oldest generation of each series that Salvo offers.
// B is the burstable series (cheap, good for a machine that waits a lot),
// D is general purpose, E has twice the memory per CPU, F is compute
// optimized. Older generations cost the same or more for slower processors.
var minVersion = map[string]int{"B": 2, "D": 5, "E": 5, "F": 2}

// allowedFeatures are the feature letters of sizes that make sense for
// coding and build work: a = AMD, p = ARM, d = local temp disk, l = low
// memory, m = more memory, t = tiny memory, s = Premium SSD support.
// Left out on purpose: b (storage optimized), n (network optimized),
// i (isolated), c (confidential), x and others.
const allowedFeatures = "apdlmts"

// parsedSize is the result of parseSizeName.
type parsedSize struct {
	Series   string
	Features string
	Version  int
	// Family is the series name as Azure writes it in its price list,
	// for example "Dsv5", "Dpldsv6", "Basv2".
	Family string
}

// parseSizeName reads a size name and reports whether Salvo offers that kind
// of size. It drops promo sizes, confidential sizes (DC, EC), sizes with a
// constrained CPU count (E4-2s_v5), sizes with an accelerator, sizes without
// Premium SSD support and old generations.
func parseSizeName(name string) (parsedSize, bool) {
	m := sizeNameRE.FindStringSubmatch(name)
	if m == nil {
		return parsedSize{}, false
	}
	series, constrained, features, accel := m[1], m[3], m[4], m[5]
	version, err := strconv.Atoi(m[6])
	if err != nil {
		return parsedSize{}, false
	}
	min, ok := minVersion[series]
	if !ok || version < min || constrained != "" || accel != "" {
		return parsedSize{}, false
	}
	if !strings.Contains(features, "s") {
		return parsedSize{}, false
	}
	for _, f := range features {
		if !strings.ContainsRune(allowedFeatures, f) {
			return parsedSize{}, false
		}
	}
	return parsedSize{Series: series, Features: features, Version: version, Family: series + features + "v" + m[6]}, true
}

// toSize maps one entry of the Resource SKUs API. It returns false for
// everything that Salvo does not offer.
func toSize(sku *armcompute.ResourceSKU) (size, bool) {
	if sku == nil || !strings.EqualFold(deref(sku.ResourceType), "virtualMachines") {
		return size{}, false
	}
	name := deref(sku.Name)
	parsed, ok := parseSizeName(name)
	if !ok {
		return size{}, false
	}
	caps := map[string]string{}
	for _, c := range sku.Capabilities {
		if c != nil {
			caps[deref(c.Name)] = deref(c.Value)
		}
	}
	s := size{Name: name, Family: parsed.Family, QuotaFamily: deref(sku.Family), Series: parsed.Series}
	switch strings.ToLower(caps["CpuArchitectureType"]) {
	case "x64":
		s.Arch = provider.ArchAMD64
	case "arm64":
		s.Arch = provider.ArchARM64
	default:
		return size{}, false
	}
	// Salvo starts Generation 2 images only.
	if !listHas(caps["HyperVGenerations"], "V2") {
		return size{}, false
	}
	// The home volume is a Premium SSD.
	if !strings.EqualFold(caps["PremiumIO"], "True") {
		return size{}, false
	}
	s.CPUs, _ = strconv.Atoi(caps["vCPUs"])
	s.MemGB, _ = strconv.ParseFloat(caps["MemoryGB"], 64)
	if s.CPUs <= 0 || s.MemGB <= 0 {
		return size{}, false
	}
	// A size with no list of disk controllers has SCSI only.
	if ctl := caps["DiskControllerTypes"]; ctl != "" && !listHas(ctl, "SCSI") {
		s.NVMeOnly = true
	}
	s.Spot = strings.EqualFold(caps["LowPriorityCapable"], "True")
	s.FastNetwork = strings.EqualFold(caps["AcceleratedNetworkingEnabled"], "True")
	for _, r := range sku.Restrictions {
		// A restriction of type Zone only closes some zones. Salvo makes
		// servers without a zone, so only a Location restriction counts.
		if r != nil && r.Type != nil && *r.Type == armcompute.ResourceSKURestrictionsTypeLocation {
			s.Restricted = true
		}
	}
	return s, true
}

func listHas(list, want string) bool {
	for _, v := range strings.Split(list, ",") {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// buildOffers joins sizes, prices and quota. It leaves out:
//
//   - a size without a price, because Salvo cannot say what it costs;
//   - a size that has only the NVMe disk controller. A machine starts from
//     the Salvo image, the image is a managed image, and Azure refuses to
//     start a managed image with NVMe ("Disk controller type 'NVMe' not
//     supported for user VM image"). In 2026 that rules out the x86 sizes of
//     the generations v6 and v7. docs/notes/azure.md says how to get them.
func buildOffers(sizes map[string]size, prices map[string]price, q quota) []provider.Offer {
	out := make([]provider.Offer, 0, len(sizes))
	for key, s := range sizes {
		pr, ok := prices[key]
		if !ok || pr.Hourly <= 0 || s.NVMeOnly {
			continue
		}
		o := provider.Offer{
			Type:     s.Name,
			Arch:     s.Arch,
			CPUs:     s.CPUs,
			MemGB:    s.MemGB,
			DiskGB:   osDiskGB,
			Hourly:   pr.Hourly,
			Currency: "USD",
			Family:   s.Family,
			// The B series shares its processors and works with CPU
			// credits. D, E and F have their CPUs to themselves.
			Dedicated: s.Series != "B",
			Available: !s.Restricted && q.allows(quotaRegion, s.CPUs) && (s.QuotaFamily == "" || q.allows(s.QuotaFamily, s.CPUs)),
		}
		if s.Spot && pr.Spot > 0 && q.allows(quotaSpot, s.CPUs) {
			o.SpotHourly = pr.Spot
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hourly != out[j].Hourly {
			return out[i].Hourly < out[j].Hourly
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// Offers lists the sizes of a region with prices and stock.
func (p *Provider) Offers(ctx context.Context, location string) ([]provider.Offer, error) {
	location, err := needLocation(location)
	if err != nil {
		return nil, err
	}
	var (
		wg   sync.WaitGroup
		cat  *catalog
		q    quota
		cerr error
		qerr error
	)
	wg.Add(2)
	go func() { defer wg.Done(); cat, cerr = p.catalog(ctx, location) }()
	go func() { defer wg.Done(); q, qerr = p.quota(ctx, location) }()
	wg.Wait()
	if cerr != nil {
		return nil, cerr
	}
	if qerr != nil {
		return nil, qerr
	}
	offers := buildOffers(cat.sizes, cat.prices, q)
	if len(offers) == 0 {
		return nil, userErr(nil, "Azure lists no server sizes for the region "+location+". Check the name of the region, or choose another one.")
	}
	return offers, nil
}

// catalog returns the sizes and prices of a region, from memory when they
// are fresh.
func (p *Provider) catalog(ctx context.Context, location string) (*catalog, error) {
	p.mu.Lock()
	c := p.catalogs[location]
	p.mu.Unlock()
	if c != nil && c.prices != nil && time.Since(c.fetched) < catalogTTL {
		return c, nil
	}
	var (
		wg     sync.WaitGroup
		sizes  map[string]size
		prices map[string]price
		serr   error
		perr   error
	)
	wg.Add(2)
	go func() { defer wg.Done(); sizes, serr = p.sizes(ctx, location) }()
	go func() { defer wg.Done(); prices, perr = p.vmPrices(ctx, location) }()
	wg.Wait()
	if serr != nil {
		return nil, serr
	}
	if perr != nil {
		return nil, perr
	}
	c = &catalog{fetched: time.Now(), sizes: sizes, prices: prices}
	p.mu.Lock()
	p.catalogs[location] = c
	p.mu.Unlock()
	return c, nil
}

// sizes returns the sizes of a region without prices. CreateServer uses it
// to learn the disk controller of a size.
func (p *Provider) sizes(ctx context.Context, location string) (map[string]size, error) {
	p.mu.Lock()
	c := p.catalogs[location]
	p.mu.Unlock()
	if c != nil && time.Since(c.fetched) < catalogTTL {
		return c.sizes, nil
	}
	sizes := map[string]size{}
	pager := p.skus.NewListPager(&armcompute.ResourceSKUsClientListOptions{Filter: ptr("location eq '" + location + "'")})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, translate(err, "list the server sizes of "+location)
		}
		for _, sku := range page.Value {
			if s, ok := toSize(sku); ok {
				sizes[strings.ToLower(s.Name)] = s
			}
		}
	}
	p.mu.Lock()
	if cur := p.catalogs[location]; cur == nil || time.Since(cur.fetched) >= catalogTTL {
		p.catalogs[location] = &catalog{fetched: time.Now(), sizes: sizes}
	}
	p.mu.Unlock()
	return sizes, nil
}

// quota reads how many CPUs the subscription may still start in a region.
func (p *Provider) quota(ctx context.Context, location string) (quota, error) {
	q := quota{}
	pager := p.usage.NewListPager(location, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, translate(err, "read the quota of "+location)
		}
		for _, u := range page.Value {
			if u == nil || u.Name == nil || u.Name.Value == nil || u.Limit == nil {
				continue
			}
			q[strings.ToLower(*u.Name.Value)] = *u.Limit - int64(deref(u.CurrentValue))
		}
	}
	return q, nil
}
