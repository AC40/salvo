package engine

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

// SizeClass is a named amount of compute that means the same on every cloud.
type SizeClass struct {
	Name  string  `json:"name"`
	CPUs  int     `json:"cpus"`
	MemGB float64 `json:"mem_gb"`
	// For is a short hint for people.
	For string `json:"for"`
}

// Sizes are the named classes, smallest first.
var Sizes = []SizeClass{
	{"xs", 2, 4, "one light agent, scripts"},
	{"s", 4, 8, "one or two agents"},
	{"m", 8, 16, "several agents, tests, a dev stack"},
	{"l", 16, 32, "many agents, heavy builds"},
	{"xl", 32, 64, "big builds, renders, large test suites"},
}

// Need is what a machine asks of a server type.
type Need struct {
	// Type is set when the user named an exact server type.
	Type  string
	CPUs  int
	MemGB float64
	Label string
}

// ParseSize reads a size: a class name, "CPUsxGB", or a server type.
func ParseSize(s string) Need {
	s = strings.TrimSpace(s)
	for _, c := range Sizes {
		if strings.EqualFold(s, c.Name) {
			return Need{CPUs: c.CPUs, MemGB: c.MemGB, Label: c.Name}
		}
	}
	if a, b, ok := strings.Cut(strings.ToLower(s), "x"); ok {
		cpus, err1 := strconv.Atoi(a)
		mem, err2 := strconv.ParseFloat(b, 64)
		if err1 == nil && err2 == nil && cpus > 0 && mem > 0 {
			return Need{CPUs: cpus, MemGB: mem, Label: s}
		}
	}
	return Need{Type: s, Label: s}
}

var azureBurstable = regexp.MustCompile(`(?i)^Standard_B\d`)

// burstable reports whether a type gives full speed only for a short time.
// Such types are the cheapest on Azure, and they are a bad surprise for
// builds and agents, so Salvo picks them only when the user names one.
func burstable(kind provider.Kind, o provider.Offer) bool {
	return kind == provider.Azure && azureBurstable.MatchString(o.Type)
}

// price is what an offer costs per hour for this machine.
func price(o provider.Offer, spot bool) float64 {
	if spot && o.SpotHourly > 0 {
		return o.SpotHourly
	}
	return o.Hourly
}

// Candidates returns the offers that fit a need, best first. The engine tries
// them in order until the cloud has stock for one.
//
// "Best" is the cheapest. A class asks for a minimum, so a type with a little
// more memory for less money wins over an exact match. Memory may be up to
// 6 % under the asked amount, because clouds sell "16 GB" types with 15.6.
func Candidates(kind provider.Kind, offers []provider.Offer, need Need, arch string, spot bool) []provider.Offer {
	var out []provider.Offer
	for _, o := range offers {
		if need.Type != "" {
			if strings.EqualFold(o.Type, need.Type) {
				out = append(out, o)
			}
			continue
		}
		if !o.Available || o.GPU != "" || o.Hourly <= 0 {
			continue
		}
		if arch != "" && o.Arch != arch {
			continue
		}
		if spot && o.SpotHourly <= 0 {
			continue
		}
		if o.CPUs < need.CPUs || o.MemGB < need.MemGB*0.94 {
			continue
		}
		if burstable(kind, o) {
			continue
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := price(out[i], spot), price(out[j], spot)
		if pi != pj {
			return pi < pj
		}
		if out[i].CPUs != out[j].CPUs {
			return out[i].CPUs > out[j].CPUs
		}
		return out[i].Type < out[j].Type
	})
	// Do not walk up to types that cost far more than the best one. The
	// limit is wide, because on some clouds the cheapest family is often sold
	// out and the next one costs three to four times as much. The engine
	// tells the user when it had to take a much more expensive type.
	if need.Type == "" && len(out) > 0 {
		limit := price(out[0], spot) * 5
		n := 0
		for _, o := range out {
			if price(o, spot) <= limit && n < 6 {
				out[n] = o
				n++
			}
		}
		out = out[:n]
	}
	return out
}

// noOfferError explains why nothing fits.
func noOfferError(m *config.Machine, need Need, offers []provider.Offer) error {
	if need.Type != "" {
		return config.Errf("See what the location has: salvo sizes --provider "+m.Provider,
			"The server type %q does not exist in %s.", need.Type, m.Location)
	}
	fits, stock := 0, 0
	for _, o := range offers {
		if o.CPUs >= need.CPUs && o.MemGB >= need.MemGB*0.94 && o.Arch == m.Arch {
			fits++
			if o.Available {
				stock++
			}
		}
	}
	if fits == 0 {
		return config.Errf("Try a smaller size, or another location.",
			"%s has no %s server type with %d CPUs and %.0f GB.", m.Location, m.Arch, need.CPUs, need.MemGB)
	}
	if stock == 0 {
		return config.Errf(fmt.Sprintf("Try again in a few minutes, try another size (salvo up --size l), or move the machine: salvo set <name> location=<other>"),
			"All %d server types with %d CPUs and %.0f GB are sold out in %s right now.", fits, need.CPUs, need.MemGB, m.Location)
	}
	return config.Errf("Try without --spot.", "No spot server with %d CPUs and %.0f GB is on offer in %s.", need.CPUs, need.MemGB, m.Location)
}

// fitImage drops the offers whose system disk is too small for an image.
func fitImage(offers []provider.Offer, img *provider.Image) []provider.Offer {
	if img == nil || img.DiskGB == 0 {
		return offers
	}
	var out []provider.Offer
	for _, o := range offers {
		if o.DiskGB == 0 || o.DiskGB >= img.DiskGB {
			out = append(out, o)
		}
	}
	return out
}

// smallestDiskFirst orders build servers so that the image fits every server
// type: an image cannot start on a server with a smaller disk than the one it
// was built on. Among equal disks the cheapest type comes first.
func smallestDiskFirst(offers []provider.Offer) []provider.Offer {
	out := append([]provider.Offer(nil), offers...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].DiskGB != out[j].DiskGB {
			return out[i].DiskGB < out[j].DiskGB
		}
		return out[i].Hourly < out[j].Hourly
	})
	return out
}
