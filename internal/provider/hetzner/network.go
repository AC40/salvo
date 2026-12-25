package hetzner

import (
	"context"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"golang.org/x/crypto/ssh"

	"github.com/AC40/salvo/internal/provider"
)

// sharedLabels are on the things that all machines share: the firewall and
// the SSH keys. They belong to no machine and have no role.
func sharedLabels() map[string]string {
	return map[string]string{provider.LabelManaged: provider.ManagedValue}
}

// Prepare makes the firewall that all Salvo servers share. It is free.
// Hetzner needs no network and no resource group, so the location does not
// matter.
func (p *Provider) Prepare(ctx context.Context, _ string) error {
	_, err := p.ensureFirewall(ctx)
	return err
}

// firewallRules lets in SSH, Tailscale and ping from everywhere, and nothing else.
func firewallRules() []hcloud.FirewallRule {
	everywhere := []net.IPNet{
		{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)},
		{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
	}
	return []hcloud.FirewallRule{
		{Direction: hcloud.FirewallRuleDirectionIn, Protocol: hcloud.FirewallRuleProtocolTCP, Port: hcloud.Ptr("22"), SourceIPs: everywhere, Description: hcloud.Ptr("SSH")},
		{Direction: hcloud.FirewallRuleDirectionIn, Protocol: hcloud.FirewallRuleProtocolUDP, Port: hcloud.Ptr("41641"), SourceIPs: everywhere, Description: hcloud.Ptr("Tailscale")},
		{Direction: hcloud.FirewallRuleDirectionIn, Protocol: hcloud.FirewallRuleProtocolICMP, SourceIPs: everywhere, Description: hcloud.Ptr("Ping")},
	}
}

// ruleSet writes rules in a fixed form, so that two sets can be compared.
// The description of a rule does not count.
func ruleSet(rules []hcloud.FirewallRule) string {
	lines := make([]string, 0, len(rules))
	for _, r := range rules {
		port := ""
		if r.Port != nil {
			port = *r.Port
		}
		lines = append(lines, string(r.Direction)+" "+string(r.Protocol)+" "+port+" from "+nets(r.SourceIPs)+" to "+nets(r.DestinationIPs))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func nets(in []net.IPNet) string {
	out := make([]string, 0, len(in))
	for _, n := range in {
		out = append(out, n.String())
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// ensureFirewall returns the firewall "salvo". It makes the firewall when it
// is missing, and puts the rules right when somebody changed them.
func (p *Provider) ensureFirewall(ctx context.Context) (*hcloud.Firewall, error) {
	doing := "prepare the firewall " + firewallName
	for attempt := 0; ; attempt++ {
		fw, _, err := p.c.Firewall.GetByName(ctx, firewallName)
		if err != nil {
			return nil, explain(err, doing)
		}
		if fw == nil {
			res, _, err := p.c.Firewall.Create(ctx, hcloud.FirewallCreateOpts{
				Name:   firewallName,
				Labels: sharedLabels(),
				Rules:  firewallRules(),
			})
			if hcloud.IsError(err, hcloud.ErrorCodeUniquenessError) && attempt == 0 {
				// Another Salvo made it between the two calls.
				continue
			}
			if err != nil {
				return nil, explain(err, doing)
			}
			if err := p.wait(ctx, res.Actions...); err != nil {
				return nil, explain(err, doing)
			}
			return res.Firewall, nil
		}
		if !provider.IsManaged(fw.Labels) {
			return nil, &apiError{msg: "A firewall with the name " + strconv.Quote(firewallName) + " is in this Hetzner project, but Salvo did not make it: it does not have the label " +
				managedSelector + ". Salvo does not change it. Rename or delete it in the Hetzner console and try again."}
		}
		if ruleSet(fw.Rules) != ruleSet(firewallRules()) {
			actions, _, err := p.c.Firewall.SetRules(ctx, fw, hcloud.FirewallSetRulesOpts{Rules: firewallRules()})
			if err != nil {
				return nil, explain(err, "set the rules of the firewall "+firewallName)
			}
			if err := p.wait(ctx, actions...); err != nil {
				return nil, explain(err, "set the rules of the firewall "+firewallName)
			}
		}
		return fw, nil
	}
}

// ensureKeys returns one Hetzner key object for each public key.
//
// Hetzner takes key objects at the creation of a server, not key text. A
// project can hold a public key only once, so a key that the user uploaded
// before is found by its fingerprint and used as it is: Salvo never changes
// or deletes it. A key that is missing gets the name salvo-<fingerprint
// start> and the Salvo label.
func (p *Provider) ensureKeys(ctx context.Context, authorizedKeys []string) ([]*hcloud.SSHKey, error) {
	type entry struct{ fp, text string }
	var want []entry
	seen := map[string]bool{}
	for n, block := range authorizedKeys {
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			pub, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				// The text is not shown: it can be a private key that was given by mistake.
				return nil, &apiError{msg: "SSH public key number " + strconv.Itoa(n+1) + " is not valid. A public key is one line that looks like \"ssh-ed25519 AAAA... name\"."}
			}
			fp := ssh.FingerprintLegacyMD5(pub)
			if seen[fp] {
				continue
			}
			seen[fp] = true
			text := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
			if comment != "" {
				text += " " + comment
			}
			want = append(want, entry{fp, text})
		}
	}
	out := make([]*hcloud.SSHKey, len(want))
	work := make([]func() error, len(want))
	for i, w := range want {
		work[i] = func() (err error) {
			out[i], err = p.ensureKey(ctx, w.fp, w.text)
			return err
		}
	}
	if err := together(work...); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Provider) ensureKey(ctx context.Context, fingerprint, publicKey string) (*hcloud.SSHKey, error) {
	const doing = "store the SSH public key at Hetzner"
	hexFP := strings.ReplaceAll(fingerprint, ":", "")
	// The second name is for the rare case that another key has the first one.
	names := []string{namePrefix + hexFP[:8], namePrefix + hexFP[:16]}
	for attempt := 0; ; attempt++ {
		key, _, err := p.c.SSHKey.GetByFingerprint(ctx, fingerprint)
		if err != nil {
			return nil, explain(err, doing)
		}
		if key != nil {
			return key, nil
		}
		key, _, err = p.c.SSHKey.Create(ctx, hcloud.SSHKeyCreateOpts{
			Name:      names[attempt%len(names)],
			PublicKey: publicKey,
			Labels:    sharedLabels(),
		})
		if err == nil {
			return key, nil
		}
		// uniqueness_error: the name is taken, or another Salvo stored the
		// same key between the two calls. Look again.
		if !hcloud.IsError(err, hcloud.ErrorCodeUniquenessError) || attempt >= 2 {
			return nil, explain(err, doing)
		}
	}
}
