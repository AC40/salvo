package gcp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	compute "google.golang.org/api/compute/v1"
)

// Prepare makes what servers in the zone need: a network and a firewall rule.
// Both are free. It is safe to call again.
//
// The rule salvo-allow lets in SSH (tcp 22), Tailscale (udp 41641) and ping
// (icmp) from everywhere, to instances with the network tag salvo only.
//
// The network is "salvo", which Prepare makes in auto mode: with a subnet in
// every region. The network "default" of a project is no choice, because its
// own rules let in more: remote desktop from everywhere, and everything from
// the other servers of the project.
//
// The first call also proves that the Compute Engine API is on. When it is
// off, the error holds the link to turn it on.
func (p *Provider) Prepare(ctx context.Context, location string) error {
	zone, err := zoneOf(location)
	if err != nil {
		return err
	}
	svc, err := p.compute(ctx)
	if err != nil {
		return err
	}
	if _, err := svc.Zones.Get(p.project, zone).Fields("name").Context(ctx).Do(); err != nil {
		if isNotFound(err) || isBadRequest(err) {
			return &userError{msg: fmt.Sprintf("Google Cloud has no zone with the name %s in the project %s. A zone looks like %s.", zone, p.project, DefaultZone)}
		}
		return p.fail(err, "read the zone "+zone)
	}
	net, made, err := p.ensureNetwork(ctx, svc)
	if err != nil {
		return err
	}
	if err := p.ensureFirewall(ctx, svc, net); err != nil {
		return err
	}
	if made {
		return p.waitSubnet(ctx, svc, net.Name, regionOf(zone))
	}
	return nil
}

// ensureNetwork returns the network for servers. The second result is true
// when this call made it.
func (p *Provider) ensureNetwork(ctx context.Context, svc *compute.Service) (*compute.Network, bool, error) {
	own, err := svc.Networks.Get(p.project, ownNetwork).Context(ctx).Do()
	if err == nil {
		if !own.AutoCreateSubnetworks || !strings.Contains(own.Description, marker) {
			return nil, false, &userError{msg: fmt.Sprintf(
				"The project %s has a network with the name %s that Salvo did not make, or that is not in auto mode any more. Delete that network, then try again. Better: use a project that is only for Salvo.",
				p.project, ownNetwork)}
		}
		return own, false, nil
	}
	if !isNotFound(err) {
		return nil, false, p.fail(err, "read the network "+ownNetwork)
	}
	what := "make the network " + ownNetwork
	op, err := svc.Networks.Insert(p.project, &compute.Network{
		Name:                  ownNetwork,
		Description:           "Network for Salvo servers. " + marker,
		AutoCreateSubnetworks: true,
		// A false value would be left out of the request, and then the API
		// makes a legacy network. True is sent, but say so twice.
		ForceSendFields: []string{"AutoCreateSubnetworks"},
	}).Context(ctx).Do()
	if err != nil && !isConflict(err) {
		return nil, false, p.fail(err, what)
	}
	if err == nil {
		if err := p.waitGlobal(ctx, svc, op, what); err != nil {
			return nil, false, err
		}
	}
	own, err = svc.Networks.Get(p.project, ownNetwork).Context(ctx).Do()
	if err != nil {
		return nil, false, p.fail(err, "read the network "+ownNetwork)
	}
	return own, true, nil
}

// waitSubnet waits until a new auto mode network has its subnet in the
// region. Google makes the subnets shortly after the network.
func (p *Provider) waitSubnet(ctx context.Context, svc *compute.Service, network, region string) error {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		n, err := svc.Networks.Get(p.project, network).Fields("subnetworks").Context(ctx).Do()
		if err != nil {
			return p.fail(err, "read the network "+network)
		}
		for _, s := range n.Subnetworks {
			if strings.Contains(s, "/regions/"+region+"/") {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return &userError{msg: fmt.Sprintf("The new network %s has no subnet in %s yet. Wait a minute and try again.", network, region)}
		}
		if err := sleep(ctx, p.poll); err != nil {
			return err
		}
	}
}

// wantFirewall is the rule that Salvo needs on a network.
func wantFirewall(network string) *compute.Firewall {
	return &compute.Firewall{
		Name:         firewallName,
		Description:  "SSH, Tailscale and ping for Salvo servers. " + marker,
		Network:      network,
		Direction:    "INGRESS",
		Priority:     1000,
		SourceRanges: []string{"0.0.0.0/0"},
		TargetTags:   []string{netTag},
		Allowed: []*compute.FirewallAllowed{
			{IPProtocol: "tcp", Ports: []string{"22"}},
			{IPProtocol: "udp", Ports: []string{"41641"}},
			{IPProtocol: "icmp"},
		},
	}
}

func (p *Provider) ensureFirewall(ctx context.Context, svc *compute.Service, net *compute.Network) error {
	// The API takes the URL of the network as it returns it.
	network := net.SelfLink
	if network == "" {
		network = p.global("networks", net.Name)
	}
	want := wantFirewall(network)
	what := "make the firewall rule " + firewallName
	have, err := svc.Firewalls.Get(p.project, firewallName).Context(ctx).Do()
	switch {
	case isNotFound(err):
		op, err := svc.Firewalls.Insert(p.project, want).Context(ctx).Do()
		if isConflict(err) {
			// Another run made it at the same moment.
			return nil
		}
		if err != nil {
			return p.fail(err, what)
		}
		return p.waitGlobal(ctx, svc, op, what)
	case err != nil:
		return p.fail(err, "read the firewall rule "+firewallName)
	}
	if firewallMatches(have, want) {
		return nil
	}
	if !strings.Contains(have.Description, marker) {
		return &userError{msg: fmt.Sprintf(
			"The project %s has a firewall rule with the name %s that Salvo did not make, and it does not open SSH, Tailscale and ping for the network tag %s on the network %s. Rename or delete that rule, then try again.",
			p.project, firewallName, netTag, net.Name)}
	}
	// Salvo made the rule and it is not what is needed any more, for example
	// because the network changed. Write it again in full.
	what = "update the firewall rule " + firewallName
	op, err := svc.Firewalls.Update(p.project, firewallName, want).Context(ctx).Do()
	if err != nil {
		return p.fail(err, what)
	}
	return p.waitGlobal(ctx, svc, op, what)
}

// firewallMatches reports whether a rule does what want does, and no more.
func firewallMatches(have, want *compute.Firewall) bool {
	if have.Disabled || last(have.Network) != last(want.Network) {
		return false
	}
	if have.Direction != "" && have.Direction != "INGRESS" {
		return false
	}
	if len(have.Denied) > 0 || len(have.SourceTags) > 0 || len(have.SourceServiceAccounts) > 0 || len(have.TargetServiceAccounts) > 0 {
		return false
	}
	return sameSet(have.SourceRanges, want.SourceRanges) &&
		sameSet(have.TargetTags, want.TargetTags) &&
		sameSet(allowedSet(have.Allowed), allowedSet(want.Allowed))
}

func allowedSet(in []*compute.FirewallAllowed) []string {
	var out []string
	for _, a := range in {
		proto := strings.ToLower(a.IPProtocol)
		if len(a.Ports) == 0 {
			out = append(out, proto)
			continue
		}
		for _, port := range a.Ports {
			out = append(out, proto+":"+port)
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// serverNetwork returns the URL of the network for a new server. It is the
// network of the firewall rule, so a server always sits behind the rule.
// When the rule is missing, Prepare runs first.
func (p *Provider) serverNetwork(ctx context.Context, svc *compute.Service, zone string) (string, error) {
	for try := 0; ; try++ {
		fw, err := svc.Firewalls.Get(p.project, firewallName).Fields("network").Context(ctx).Do()
		if err == nil && fw.Network != "" {
			return fw.Network, nil
		}
		if err != nil && !isNotFound(err) {
			return "", p.fail(err, "read the firewall rule "+firewallName)
		}
		if try > 0 {
			return "", &userError{msg: "The firewall rule " + firewallName + " is missing after it was made. Try again."}
		}
		if err := p.Prepare(ctx, zone); err != nil {
			return "", err
		}
	}
}
