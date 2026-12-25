package azure

import (
	"context"
	"sort"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions"

	"github.com/AC40/salvo/internal/provider"
)

type place struct {
	city    string
	country string // ISO 3166-1 alpha-2
	group   string
}

// places gives each known region a city, a country and a group. Azure itself
// names a city for some regions and only a state or a country for others
// ("Netherlands", "Virginia"), and it gives no country code. A region that is
// not in this table still works: see toLocation.
var places = map[string]place{
	"swedencentral":      {"Gävle", "SE", "eu"},
	"westeurope":         {"Amsterdam", "NL", "eu"},
	"northeurope":        {"Dublin", "IE", "eu"},
	"germanywestcentral": {"Frankfurt", "DE", "eu"},
	"germanynorth":       {"Berlin", "DE", "eu"},
	"francecentral":      {"Paris", "FR", "eu"},
	"francesouth":        {"Marseille", "FR", "eu"},
	"uksouth":            {"London", "GB", "eu"},
	"ukwest":             {"Cardiff", "GB", "eu"},
	"switzerlandnorth":   {"Zurich", "CH", "eu"},
	"switzerlandwest":    {"Geneva", "CH", "eu"},
	"norwayeast":         {"Oslo", "NO", "eu"},
	"norwaywest":         {"Stavanger", "NO", "eu"},
	"polandcentral":      {"Warsaw", "PL", "eu"},
	"italynorth":         {"Milan", "IT", "eu"},
	"spaincentral":       {"Madrid", "ES", "eu"},
	"austriaeast":        {"Vienna", "AT", "eu"},
	"belgiumcentral":     {"Brussels", "BE", "eu"},
	"denmarkeast":        {"Copenhagen", "DK", "eu"},

	"eastus":         {"Virginia", "US", "us"},
	"eastus2":        {"Virginia", "US", "us"},
	"centralus":      {"Iowa", "US", "us"},
	"northcentralus": {"Illinois", "US", "us"},
	"southcentralus": {"Texas", "US", "us"},
	"westcentralus":  {"Wyoming", "US", "us"},
	"westus":         {"California", "US", "us"},
	"westus2":        {"Washington", "US", "us"},
	"westus3":        {"Phoenix", "US", "us"},
	"canadacentral":  {"Toronto", "CA", "us"},
	"canadaeast":     {"Quebec", "CA", "us"},
	"mexicocentral":  {"Querétaro", "MX", "us"},

	"brazilsouth":     {"São Paulo", "BR", "sa"},
	"brazilsoutheast": {"Rio de Janeiro", "BR", "sa"},
	"chilecentral":    {"Santiago", "CL", "sa"},

	"eastasia":           {"Hong Kong", "HK", "asia"},
	"southeastasia":      {"Singapore", "SG", "asia"},
	"southeastasia3":     {"Senai", "MY", "asia"},
	"japaneast":          {"Tokyo", "JP", "asia"},
	"japanwest":          {"Osaka", "JP", "asia"},
	"koreacentral":       {"Seoul", "KR", "asia"},
	"koreasouth":         {"Busan", "KR", "asia"},
	"centralindia":       {"Pune", "IN", "asia"},
	"southindia":         {"Chennai", "IN", "asia"},
	"westindia":          {"Mumbai", "IN", "asia"},
	"indiasouthcentral":  {"Hyderabad", "IN", "asia"},
	"jioindiacentral":    {"Nagpur", "IN", "asia"},
	"jioindiawest":       {"Jamnagar", "IN", "asia"},
	"indonesiacentral":   {"Jakarta", "ID", "asia"},
	"malaysiawest":       {"Kuala Lumpur", "MY", "asia"},
	"taiwannorth":        {"Taipei", "TW", "asia"},
	"taiwannorthwest":    {"Taoyuan", "TW", "asia"},
	"australiaeast":      {"Sydney", "AU", "oceania"},
	"australiasoutheast": {"Melbourne", "AU", "oceania"},
	"australiacentral":   {"Canberra", "AU", "oceania"},
	"australiacentral2":  {"Canberra", "AU", "oceania"},
	"newzealandnorth":    {"Auckland", "NZ", "oceania"},

	"uaenorth":         {"Dubai", "AE", "me"},
	"uaecentral":       {"Abu Dhabi", "AE", "me"},
	"qatarcentral":     {"Doha", "QA", "me"},
	"israelcentral":    {"Tel Aviv", "IL", "me"},
	"saudiarabiaeast":  {"Dammam", "SA", "me"},
	"southafricanorth": {"Johannesburg", "ZA", "africa"},
	"southafricawest":  {"Cape Town", "ZA", "africa"},
}

// commonFirst is the order of the regions that most people choose: wide
// stock and low prices first, Europe before the United States, because the
// first users of Salvo are in Europe. Regions that are not listed follow,
// sorted by group and name.
var commonFirst = []string{
	"swedencentral", "westeurope", "germanywestcentral", "northeurope", "uksouth", "francecentral", "switzerlandnorth",
	"eastus2", "eastus", "centralus", "westus2", "westus3", "southcentralus", "canadacentral",
	"southeastasia", "japaneast", "centralindia", "australiaeast", "koreacentral", "brazilsouth",
}

// countryByGeography covers regions that are newer than the table above.
var countryByGeography = map[string]string{
	"australia": "AU", "austria": "AT", "belgium": "BE", "brazil": "BR", "canada": "CA", "chile": "CL",
	"denmark": "DK", "finland": "FI", "france": "FR", "germany": "DE", "greece": "GR", "india": "IN",
	"indonesia": "ID", "israel": "IL", "italy": "IT", "japan": "JP", "korea": "KR", "malaysia": "MY",
	"mexico": "MX", "new zealand": "NZ", "norway": "NO", "poland": "PL", "qatar": "QA",
	"saudi arabia": "SA", "south africa": "ZA", "spain": "ES", "sweden": "SE", "switzerland": "CH",
	"taiwan": "TW", "uae": "AE", "united kingdom": "GB", "united states": "US",
}

var groupByGeographyGroup = map[string]string{
	"europe": "eu", "uk": "eu", "us": "us", "canada": "us", "mexico": "us", "south america": "sa",
	"asia pacific": "asia", "middle east": "me", "africa": "africa",
}

// toLocation maps one region of the subscription. It returns false for a
// region that is not a real place where anybody can make a server: a logical
// region, a canary region or a stage region.
func toLocation(name, regionType, physicalLocation, geography, geographyGroup string) (provider.Location, bool) {
	name = normLocation(name)
	if name == "" || !strings.EqualFold(regionType, "Physical") {
		return provider.Location{}, false
	}
	if strings.HasSuffix(name, "euap") || strings.HasSuffix(name, "stg") {
		return provider.Location{}, false
	}
	if pl, ok := places[name]; ok {
		return provider.Location{ID: name, City: pl.city, Country: pl.country, Group: pl.group}, true
	}
	loc := provider.Location{
		ID:      name,
		City:    strings.TrimSpace(physicalLocation),
		Country: countryByGeography[strings.ToLower(strings.TrimSpace(geography))],
		Group:   groupByGeographyGroup[strings.ToLower(strings.TrimSpace(geographyGroup))],
	}
	if loc.City == "" {
		loc.City = name
	}
	return loc, true
}

// sortLocations puts the common regions first.
func sortLocations(locs []provider.Location) {
	rank := make(map[string]int, len(commonFirst))
	for i, id := range commonFirst {
		rank[id] = i
	}
	groupRank := map[string]int{"eu": 0, "us": 1, "asia": 2, "oceania": 3, "sa": 4, "me": 5, "africa": 6}
	key := func(l provider.Location) (int, int) {
		if r, ok := rank[l.ID]; ok {
			return 0, r
		}
		if g, ok := groupRank[l.Group]; ok {
			return 1, g
		}
		return 1, 99
	}
	sort.SliceStable(locs, func(i, j int) bool {
		a1, a2 := key(locs[i])
		b1, b2 := key(locs[j])
		if a1 != b1 {
			return a1 < b1
		}
		if a2 != b2 {
			return a2 < b2
		}
		return locs[i].ID < locs[j].ID
	})
}

// Locations lists the regions where the subscription can make servers.
func (p *Provider) Locations(ctx context.Context) ([]provider.Location, error) {
	var out []provider.Location
	pager := p.subs.NewListLocationsPager(p.sub, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, translate(err, "list the regions")
		}
		for _, l := range page.Value {
			if l == nil {
				continue
			}
			var regionType, physical, geography, geoGroup string
			if l.Type != nil && *l.Type != armsubscriptions.LocationTypeRegion {
				continue
			}
			if m := l.Metadata; m != nil {
				if m.RegionType != nil {
					regionType = string(*m.RegionType)
				}
				physical, geography, geoGroup = deref(m.PhysicalLocation), deref(m.Geography), deref(m.GeographyGroup)
			}
			if loc, ok := toLocation(deref(l.Name), regionType, physical, geography, geoGroup); ok {
				out = append(out, loc)
			}
		}
	}
	sortLocations(out)
	return out, nil
}
