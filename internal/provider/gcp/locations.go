package gcp

import (
	"context"
	"sort"

	"github.com/AC40/salvo/internal/provider"
	compute "google.golang.org/api/compute/v1"
)

// place is where a region is.
type place struct {
	city    string
	country string // ISO 3166-1 alpha-2
	group   string
}

// regionOrder lists the regions, common ones first: Europe, then North
// America, then the rest. A zone of a region that is not here sorts last.
//
// The table holds all regions of Compute Engine as of December 2026. Google
// names some regions after a country or a state. The city is the place of
// the data centre.
var regionOrder = []string{
	"europe-west4", "europe-west3", "europe-west1", "europe-north1", "europe-west2",
	"europe-west9", "europe-west6", "europe-west10", "europe-central2", "europe-southwest1",
	"europe-west8", "europe-west12", "europe-north2",
	"us-central1", "us-east1", "us-east4", "us-west1", "us-east5", "us-south1",
	"us-west2", "us-west3", "us-west4",
	"northamerica-northeast1", "northamerica-northeast2", "northamerica-south1",
	"asia-northeast1", "asia-southeast1", "asia-east1", "asia-south1", "asia-northeast3",
	"asia-northeast2", "asia-east2", "asia-south2", "asia-southeast2", "asia-southeast3",
	"australia-southeast1", "australia-southeast2",
	"southamerica-east1", "southamerica-west1",
	"me-west1", "me-central1", "me-central2",
	"africa-south1",
}

var regionPlaces = map[string]place{
	"europe-west4":      {"Eemshaven", "NL", "eu"},
	"europe-west3":      {"Frankfurt", "DE", "eu"},
	"europe-west1":      {"St. Ghislain", "BE", "eu"},
	"europe-north1":     {"Hamina", "FI", "eu"},
	"europe-west2":      {"London", "GB", "eu"},
	"europe-west9":      {"Paris", "FR", "eu"},
	"europe-west6":      {"Zurich", "CH", "eu"},
	"europe-west10":     {"Berlin", "DE", "eu"},
	"europe-central2":   {"Warsaw", "PL", "eu"},
	"europe-southwest1": {"Madrid", "ES", "eu"},
	"europe-west8":      {"Milan", "IT", "eu"},
	"europe-west12":     {"Turin", "IT", "eu"},
	"europe-north2":     {"Stockholm", "SE", "eu"},

	"us-central1": {"Council Bluffs, Iowa", "US", "us"},
	"us-east1":    {"Moncks Corner, South Carolina", "US", "us"},
	"us-east4":    {"Ashburn, Virginia", "US", "us"},
	"us-west1":    {"The Dalles, Oregon", "US", "us"},
	"us-east5":    {"Columbus, Ohio", "US", "us"},
	"us-south1":   {"Dallas, Texas", "US", "us"},
	"us-west2":    {"Los Angeles, California", "US", "us"},
	"us-west3":    {"Salt Lake City, Utah", "US", "us"},
	"us-west4":    {"Las Vegas, Nevada", "US", "us"},

	"northamerica-northeast1": {"Montréal", "CA", "us"},
	"northamerica-northeast2": {"Toronto", "CA", "us"},
	"northamerica-south1":     {"Querétaro", "MX", "us"},

	"asia-northeast1": {"Tokyo", "JP", "asia"},
	"asia-southeast1": {"Singapore", "SG", "asia"},
	"asia-east1":      {"Changhua County", "TW", "asia"},
	"asia-south1":     {"Mumbai", "IN", "asia"},
	"asia-northeast3": {"Seoul", "KR", "asia"},
	"asia-northeast2": {"Osaka", "JP", "asia"},
	"asia-east2":      {"Hong Kong", "HK", "asia"},
	"asia-south2":     {"Delhi", "IN", "asia"},
	"asia-southeast2": {"Jakarta", "ID", "asia"},
	"asia-southeast3": {"Bangkok", "TH", "asia"},

	"australia-southeast1": {"Sydney", "AU", "oceania"},
	"australia-southeast2": {"Melbourne", "AU", "oceania"},

	"southamerica-east1": {"São Paulo", "BR", "southamerica"},
	"southamerica-west1": {"Santiago", "CL", "southamerica"},

	"me-west1":    {"Tel Aviv", "IL", "me"},
	"me-central1": {"Doha", "QA", "me"},
	"me-central2": {"Dammam", "SA", "me"},

	"africa-south1": {"Johannesburg", "ZA", "africa"},
}

var regionRank = func() map[string]int {
	m := make(map[string]int, len(regionOrder))
	for i, r := range regionOrder {
		m[r] = i
	}
	return m
}()

// Locations lists the zones that are up, common regions first.
func (p *Provider) Locations(ctx context.Context) ([]provider.Location, error) {
	svc, err := p.compute(ctx)
	if err != nil {
		return nil, err
	}
	var out []provider.Location
	err = svc.Zones.List(p.project).Fields("items(name,status)", "nextPageToken").Pages(ctx, func(l *compute.ZoneList) error {
		for _, z := range l.Items {
			if z.Status != "UP" {
				continue
			}
			out = append(out, locationOf(z.Name))
		}
		return nil
	})
	if err != nil {
		return nil, p.fail(err, "list the zones")
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := regionRank[regionOf(out[i].ID)]
		rj, jok := regionRank[regionOf(out[j].ID)]
		if iok != jok {
			return iok
		}
		if ri != rj {
			return ri < rj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// locationOf describes a zone. A zone of a region that the table does not
// know gets the region name as its city and no country.
func locationOf(zone string) provider.Location {
	region := regionOf(zone)
	pl, ok := regionPlaces[region]
	if !ok {
		return provider.Location{ID: zone, City: region}
	}
	return provider.Location{ID: zone, City: pl.city, Country: pl.country, Group: pl.group}
}
