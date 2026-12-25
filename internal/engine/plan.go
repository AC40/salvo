package engine

import (
	"context"
	"sort"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/tools"
)

// SetupPlan is what the setup proposes for a first machine: good defaults,
// and what they cost. Nothing is made until the user says yes.
type SetupPlan struct {
	Account       string        `json:"account"`
	ProviderKind  provider.Kind `json:"provider_kind"`
	ProviderTitle string        `json:"provider_title"`
	Name          string        `json:"name"`
	// Location is the nearest one that has the size in stock.
	Location string `json:"location"`
	City     string `json:"city,omitempty"`
	Country  string `json:"country,omitempty"`
	// DistanceMS is the time of one round trip to the location, or 0 when
	// Salvo did not measure it.
	DistanceMS  float64 `json:"distance_ms,omitempty"`
	Size        string  `json:"size"`
	Type        string  `json:"type,omitempty"`
	CPUs        int     `json:"cpus,omitempty"`
	MemGB       float64 `json:"mem_gb,omitempty"`
	Hourly      float64 `json:"hourly,omitempty"` // with tax
	Currency    string  `json:"currency"`
	BillingUnit string  `json:"billing_unit"`
	IdleMinutes int     `json:"idle_minutes"`
	VolumeGB    int     `json:"volume_gb"`
	// VolumeMonthly is the price of the volume per month, with tax. It is
	// charged while the machine is off too.
	VolumeMonthly float64  `json:"volume_monthly,omitempty"`
	Tools         []string `json:"tools"`
	// SoldOut is true when no near location has the size right now.
	SoldOut bool `json:"sold_out,omitempty"`
}

// Machine is the config of the planned machine.
func (p *SetupPlan) Machine() config.Machine {
	return config.Machine{Provider: p.Account, Location: p.Location, Size: p.Size, VolumeGB: p.VolumeGB, IdleMinutes: p.IdleMinutes, Tools: p.Tools}
}

// PlanFirst proposes a machine for a connected account. An empty size means
// m. An empty location means the nearest one with stock; when the user chose
// a location for the account, that one.
func (e *Engine) PlanFirst(ctx context.Context, account, name, size, location string) (*SetupPlan, error) {
	acc, p, err := e.Account(account)
	if err != nil {
		return nil, err
	}
	desc, _ := provider.Describe(acc.Kind)
	m := config.Machine{Provider: account, Size: size, Tools: tools.Defaults()}
	m.Defaults()
	plan := &SetupPlan{
		Account: account, ProviderKind: acc.Kind, ProviderTitle: desc.Title, Name: name, Size: m.Size, Tools: m.Tools,
		Currency: desc.Currency, BillingUnit: string(desc.Billing.Unit), IdleMinutes: m.IdleMinutes, VolumeGB: m.VolumeGB,
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()

	// Which locations, the best first?
	locs, lerr := p.Locations(ctx)
	byID := map[string]provider.Location{}
	for _, l := range locs {
		byID[l.ID] = l
	}
	var order []string
	dist := map[string]time.Duration{}
	switch r, ok := p.(provider.Ranger); {
	case location != "":
		order = []string{location}
	case acc.Location != "" && acc.Location != desc.DefaultLocation:
		order = []string{acc.Location}
	case ok && lerr == nil:
		dist = r.Distances(ctx, locs)
		for id := range dist {
			order = append(order, id)
		}
		sort.Slice(order, func(i, j int) bool { return dist[order[i]] < dist[order[j]] })
		if len(order) > 3 {
			order = order[:3]
		}
	}
	if len(order) == 0 {
		order = []string{orText(acc.Location, desc.DefaultLocation)}
	}

	volume := async(func() (float64, error) { return p.VolumeMonthly(ctx, order[0]) })
	lists := make([]*future[[]provider.Offer], len(order))
	for i, l := range order {
		lists[i] = async(func() ([]provider.Offer, error) { return e.Offers(ctx, account, l, 10*time.Minute) })
	}
	plan.Location, plan.SoldOut = order[0], true
	var first error
	for i, l := range order {
		offers, err := lists[i].get()
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if c := Candidates(acc.Kind, offers, ParseSize(m.Size), m.Arch, false); len(c) > 0 {
			plan.Location, plan.SoldOut = l, false
			plan.Type, plan.CPUs, plan.MemGB, plan.Currency = c[0].Type, c[0].CPUs, c[0].MemGB, c[0].Currency
			plan.Hourly = e.WithTax(c[0].Hourly)
			break
		}
	}
	if plan.SoldOut && first != nil {
		return nil, first
	}
	if gb, err := volume.get(); err == nil {
		plan.VolumeMonthly = e.WithTax(gb * float64(plan.VolumeGB))
	}
	plan.City, plan.Country = byID[plan.Location].City, byID[plan.Location].Country
	plan.DistanceMS = float64(dist[plan.Location].Microseconds()) / 1000
	return plan, nil
}
