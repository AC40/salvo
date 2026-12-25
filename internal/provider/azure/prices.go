package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The Azure Retail Prices API is public and needs no login. It returns at
// most 1000 rows per page, it takes a few seconds per request, and it
// refuses clients that send many requests at once. Salvo therefore asks
// three narrow questions in parallel (B and F, D, E), and each answer fits
// in one page.
const retailPricesURL = "https://prices.azure.com/api/retail/prices"

const retailAPIVersion = "2023-01-01-preview"

// retailItem is one row of the price list.
type retailItem struct {
	RetailPrice   float64 `json:"retailPrice"`
	ArmRegionName string  `json:"armRegionName"`
	ArmSkuName    string  `json:"armSkuName"`
	ProductName   string  `json:"productName"`
	SkuName       string  `json:"skuName"`
	MeterName     string  `json:"meterName"`
	UnitOfMeasure string  `json:"unitOfMeasure"`
	Type          string  `json:"type"`
	CurrencyCode  string  `json:"currencyCode"`
	// EffectiveStartDate is in RFC 3339, so text order is time order.
	EffectiveStartDate string  `json:"effectiveStartDate"`
	TierMinimumUnits   float64 `json:"tierMinimumUnits"`
}

type retailPage struct {
	Items        []retailItem `json:"Items"`
	NextPageLink string       `json:"NextPageLink"`
}

// vmPriceFilters builds the three questions for a region. They leave out, on
// the side of Azure: Windows meters, the old Cloud Services meters, the old
// "Low Priority" meters, confidential sizes (DC, EC), sizes without Premium
// SSD support, and the generations before v5 of D and E.
func vmPriceFilters(location string) []string {
	base := "serviceName eq 'Virtual Machines' and armRegionName eq '" + location + "' and priceType eq 'Consumption'" +
		" and contains(productName,'Windows') eq false and contains(productName,'Cloud') eq false" +
		" and contains(meterName,'Low Priority') eq false and contains(armSkuName,'s_v')"
	old := " and contains(armSkuName,'_v2') eq false and contains(armSkuName,'_v3') eq false and contains(armSkuName,'_v4') eq false"
	return []string{
		base + " and (startswith(armSkuName,'Standard_B') or startswith(armSkuName,'Standard_F')) and startswith(armSkuName,'Standard_FX') eq false",
		base + " and startswith(armSkuName,'Standard_D') and startswith(armSkuName,'Standard_DC') eq false" + old,
		base + " and startswith(armSkuName,'Standard_E') and startswith(armSkuName,'Standard_EC') eq false" + old,
	}
}

// vmPriceRow reports whether a row is a Linux pay-as-you-go price per hour,
// and whether it is the Spot price.
func vmPriceRow(it retailItem) (spot, ok bool) {
	if it.ArmSkuName == "" || it.RetailPrice <= 0 || it.TierMinimumUnits != 0 {
		return false, false
	}
	if it.Type != "" && it.Type != "Consumption" {
		return false, false
	}
	if it.UnitOfMeasure != "1 Hour" {
		return false, false
	}
	if it.CurrencyCode != "" && it.CurrencyCode != "USD" {
		return false, false
	}
	product, meter := strings.ToLower(it.ProductName), strings.ToLower(it.MeterName+" "+it.SkuName)
	// "Windows" marks a price that includes the Windows licence. "Cloud
	// Services" is an old product with its own meters. "Low Priority" is the
	// old name of Spot for Batch, with another price. Promo sizes are sold
	// to old subscriptions only.
	for _, drop := range []string{"windows", "cloud services", "cloudservices"} {
		if strings.Contains(product, drop) {
			return false, false
		}
	}
	for _, drop := range []string{"low priority", "promo"} {
		if strings.Contains(meter, drop) {
			return false, false
		}
	}
	return strings.Contains(meter, "spot"), true
}

// mapVMPrices picks, for each size, the newest price row.
func mapVMPrices(items []retailItem) map[string]price {
	type dated struct {
		value float64
		since string
	}
	regular, spot := map[string]dated{}, map[string]dated{}
	put := func(m map[string]dated, key string, it retailItem) {
		cur, ok := m[key]
		// Two rows of the same date: keep the lower one. That happens when
		// a size has a row for its "Linux" product and one for the base
		// product, and they are equal in practice.
		if !ok || it.EffectiveStartDate > cur.since || (it.EffectiveStartDate == cur.since && it.RetailPrice < cur.value) {
			m[key] = dated{it.RetailPrice, it.EffectiveStartDate}
		}
	}
	for _, it := range items {
		isSpot, ok := vmPriceRow(it)
		if !ok {
			continue
		}
		if _, keep := parseSizeName(it.ArmSkuName); !keep {
			continue
		}
		key := strings.ToLower(it.ArmSkuName)
		if isSpot {
			put(spot, key, it)
		} else {
			put(regular, key, it)
		}
	}
	out := make(map[string]price, len(regular))
	for key, r := range regular {
		out[key] = price{Hourly: r.value, Spot: spot[key].value}
	}
	return out
}

// vmPrices reads the prices of all sizes of a region that Salvo offers.
func (p *Provider) vmPrices(ctx context.Context, location string) (map[string]price, error) {
	filters := vmPriceFilters(location)
	results := make([][]retailItem, len(filters))
	errs := make([]error, len(filters))
	var wg sync.WaitGroup
	for i, f := range filters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = p.retail(ctx, f)
		}()
	}
	wg.Wait()
	var all []retailItem
	for i := range filters {
		if errs[i] != nil {
			return nil, errs[i]
		}
		all = append(all, results[i]...)
	}
	prices := mapVMPrices(all)
	if len(prices) == 0 {
		return nil, userErr(nil, "The price list of Azure has no server prices for the region "+location+". Check the name of the region, or choose another one.")
	}
	return prices, nil
}

// retail runs one query against the price list and follows the pages.
func (p *Provider) retail(ctx context.Context, filter string) ([]retailItem, error) {
	next := p.priceURL + "?" + url.Values{"api-version": {retailAPIVersion}, "$filter": {filter}}.Encode()
	var items []retailItem
	for pages := 0; next != "" && pages < 30; pages++ {
		page, err := p.retailPage(ctx, next)
		if err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		next = page.NextPageLink
	}
	return items, nil
}

// retailPage gets one page. The price list is slow (a query that nobody
// asked for a while takes 5 to 6 seconds) and it answers 429 when one address
// asks too much. It then tells the client to wait a minute, but a new try
// after a few seconds often works. So Salvo tries again for up to half a
// minute, and then gives up with a message.
func (p *Provider) retailPage(ctx context.Context, pageURL string) (*retailPage, error) {
	ctx, cancel := context.WithTimeout(ctx, retailPatience)
	defer cancel()
	last := "no answer in time"
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, time.Duration(attempt)*time.Second); err != nil {
				break
			}
		}
		page, retry, err := p.retailTry(ctx, pageURL)
		if err == nil {
			return page, nil
		}
		if !retry {
			return nil, err
		}
		last = err.Error()
		if ctx.Err() != nil {
			break
		}
	}
	if perr := context.Cause(ctx); perr == context.Canceled {
		return nil, perr
	}
	return nil, userErr(nil, "The price list of Azure (prices.azure.com) does not answer: "+last+". Try again in a minute.")
}

// retailPatience is how long Salvo keeps trying to get one page of prices.
var retailPatience = 30 * time.Second

// retailTry makes one request. retry is true when a new try can help.
func (p *Provider) retailTry(ctx context.Context, pageURL string) (page *retailPage, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, false, userErr(nil, "Salvo could not build the request for the price list of Azure: "+firstLine(err.Error()))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "salvo")
	res, err := p.prices.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("no answer in time")
	}
	defer res.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		return nil, true, fmt.Errorf("it is limiting requests (status 429)")
	case res.StatusCode >= 500:
		return nil, true, fmt.Errorf("status %d", res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return nil, false, userErr(nil, "The price list of Azure refused the request (status "+strconv.Itoa(res.StatusCode)+"). This is a fault in Salvo; please report it.")
	case rerr != nil:
		return nil, true, fmt.Errorf("the answer broke off")
	}
	page = &retailPage{}
	if err := json.Unmarshal(body, page); err != nil {
		return nil, true, fmt.Errorf("the answer is not JSON")
	}
	return page, false, nil
}

// Managed disks are sold in size tiers, not by the gigabyte: a disk costs the
// price of the smallest tier that holds it. These are the Premium SSD tiers.
var diskTiers = []struct {
	Name string
	GB   int
}{
	{"P1", 4}, {"P2", 8}, {"P3", 16}, {"P4", 32}, {"P6", 64}, {"P10", 128}, {"P15", 256},
	{"P20", 512}, {"P30", 1024}, {"P40", 2048}, {"P50", 4096}, {"P60", 8192}, {"P70", 16384}, {"P80", 32767},
}

// diskTier is the tier that Azure bills for a disk of the given size.
func diskTier(sizeGB int) (name string, tierGB int) {
	for _, t := range diskTiers {
		if sizeGB <= t.GB {
			return t.Name, t.GB
		}
	}
	last := diskTiers[len(diskTiers)-1]
	return last.Name, last.GB
}

type diskPriceEntry struct {
	fetched time.Time
	// tiers maps a tier name (P6) to its price per month.
	tiers map[string]float64
}

func diskPriceFilter(location string) string {
	return "serviceName eq 'Storage' and armRegionName eq '" + location + "' and priceType eq 'Consumption'" +
		" and productName eq 'Premium SSD Managed Disks' and endswith(meterName,' LRS Disk')"
}

// mapDiskPrices reads the monthly price of each Premium SSD tier with local
// redundancy. It skips the "Disk Mount" rows, which are a fee for shared
// disks, and the bursting rows.
func mapDiskPrices(items []retailItem) map[string]float64 {
	out := map[string]float64{}
	since := map[string]string{}
	for _, it := range items {
		if it.ProductName != "Premium SSD Managed Disks" || it.UnitOfMeasure != "1/Month" || it.RetailPrice <= 0 {
			continue
		}
		tier, ok := strings.CutSuffix(it.MeterName, " LRS Disk")
		if !ok || strings.Contains(tier, " ") {
			continue
		}
		if _, seen := out[tier]; !seen || it.EffectiveStartDate > since[tier] {
			out[tier], since[tier] = it.RetailPrice, it.EffectiveStartDate
		}
	}
	return out
}

// diskTierPrices returns the monthly prices of the Premium SSD tiers of a region.
func (p *Provider) diskTierPrices(ctx context.Context, location string) (map[string]float64, error) {
	p.mu.Lock()
	e, ok := p.diskPrices[location]
	p.mu.Unlock()
	if ok && time.Since(e.fetched) < catalogTTL {
		return e.tiers, nil
	}
	items, err := p.retail(ctx, diskPriceFilter(location))
	if err != nil {
		return nil, err
	}
	tiers := mapDiskPrices(items)
	if len(tiers) == 0 {
		return nil, userErr(nil, "The price list of Azure has no disk prices for the region "+location+". Check the name of the region, or choose another one.")
	}
	p.mu.Lock()
	p.diskPrices[location] = diskPriceEntry{fetched: time.Now(), tiers: tiers}
	p.mu.Unlock()
	return tiers, nil
}

// referenceVolumeGB is the size of the home volume of a new machine.
const referenceVolumeGB = 64

// VolumeMonthly is the price of one GB of volume per month. Azure has no
// price per GB for a Premium SSD: a disk costs the price of its tier. Salvo
// takes the tier that holds 64 GB (P6), the size of a new home volume, and
// divides its price by 64. A volume of another size costs a little more or
// less per GB; Volume.Monthly has the exact price of each volume.
func (p *Provider) VolumeMonthly(ctx context.Context, location string) (float64, error) {
	location, err := needLocation(location)
	if err != nil {
		return 0, err
	}
	tiers, err := p.diskTierPrices(ctx, location)
	if err != nil {
		return 0, err
	}
	name, gb := diskTier(referenceVolumeGB)
	monthly, ok := tiers[name]
	if !ok {
		return 0, userErr(nil, "The price list of Azure has no price for the disk tier "+name+" in "+location+".")
	}
	return monthly / float64(gb), nil
}

// volumeMonthly is the price per month of one volume of the given size, or 0
// when the price list does not answer. A missing price must not break a
// call that works on a volume.
func (p *Provider) volumeMonthly(ctx context.Context, location string, sizeGB int) float64 {
	tiers, err := p.diskTierPrices(ctx, location)
	if err != nil {
		return 0
	}
	name, _ := diskTier(sizeGB)
	return tiers[name]
}
