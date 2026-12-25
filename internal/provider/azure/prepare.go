package azure

import (
	"context"
	"crypto/sha1"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/authorization/armauthorization/v2"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/msi/armmsi"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v6"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources"

	"github.com/AC40/salvo/internal/provider"
)

// The built-in role that the self-destruct identity gets on the resource
// group: Virtual Machine Contributor. It is the narrowest built-in role with
// which a server can delete itself together with its network interface,
// public address and system disk (verified on a real subscription, see
// docs/notes/azure.md). It cannot change the network, cannot read secrets
// and cannot give roles.
const (
	selfDestructRoleName = "Virtual Machine Contributor"
	selfDestructRoleGUID = "9980e02c-c2be-4d73-94e8-173b1dc7cf3c"

	// Roles that include everything the role above allows. When the
	// identity has one of them, self-destruct works too.
	roleContributorGUID = "b24988ac-6180-42a0-ab88-20f7382dd24c"
	roleOwnerGUID       = "8e3af657-a8ff-443c-a75c-2fe8c4bcb635"
)

// resourceProviders are the Azure services that a subscription must turn on
// before Salvo can use them. A new subscription has none of them.
var resourceProviders = []string{"Microsoft.Compute", "Microsoft.Network", "Microsoft.ManagedIdentity"}

// SetProgress gives the provider a function that receives short messages
// about slow steps of Prepare, for example the one-time registration of the
// resource providers. It is optional.
func (p *Provider) SetProgress(fn func(msg string)) {
	p.mu.Lock()
	p.progress = fn
	p.mu.Unlock()
}

func (p *Provider) say(msg string) {
	p.mu.Lock()
	fn := p.progress
	p.mu.Unlock()
	if fn != nil {
		fn(msg)
	}
}

// Prepare makes what servers in the region need: the resource group, the
// network, the firewall and the identity for self-destruct. All of it is
// free. It is safe to call again: it changes only what is missing or wrong.
//
// The engine calls Prepare at every `salvo up`, so the common case, where
// everything is in place, must be quick: it is five read calls, four of them
// at the same time.
func (p *Provider) Prepare(ctx context.Context, location string) error {
	location, err := needLocation(location)
	if err != nil {
		return err
	}
	var groupMissing, networkOK, identityOK, roleOK bool
	err = inParallel(
		func() error {
			err := p.groupIsOurs(ctx)
			if err == provider.ErrNotFound {
				groupMissing = true
				return nil
			}
			return err
		},
		func() error {
			var err error
			networkOK, err = p.networkReady(ctx, location)
			return err
		},
		func() error {
			id, err := p.getIdentity(ctx)
			if err == provider.ErrNotFound {
				return nil
			}
			if err != nil {
				return err
			}
			identityOK = true
			if id.Properties != nil && deref(id.Properties.PrincipalID) != "" {
				_, rerr := p.roles.Get(ctx, p.groupID(), roleAssignmentName(p.groupID(), *id.Properties.PrincipalID, selfDestructRoleGUID), nil)
				roleOK = rerr == nil
			}
			return nil
		},
	)
	if err != nil {
		return err
	}
	if !groupMissing && networkOK && identityOK && roleOK {
		return nil
	}
	if groupMissing || !networkOK || !identityOK {
		// Something must be made. The services and the group come first,
		// side by side, because everything else needs both.
		if err := inParallel(
			func() error { return p.ensureRegistered(ctx) },
			func() error { return p.ensureGroup(ctx, location) },
		); err != nil {
			return err
		}
	}
	return inParallel(
		func() error {
			if networkOK {
				return nil
			}
			return p.ensureNetwork(ctx, location)
		},
		func() error { return p.ensureIdentity(ctx, location) },
	)
}

// networkReady reports whether the firewall and the virtual network of a
// region exist and are as Salvo wants them. It makes nothing.
func (p *Provider) networkReady(ctx context.Context, location string) (bool, error) {
	name := networkName(location)
	var nsgOK, vnetOK bool
	err := inParallel(
		func() error {
			nsg, err := p.nsgs.Get(ctx, GroupName, name, nil)
			if err != nil {
				if isNotFound(err) {
					return nil
				}
				return translate(err, "read the firewall `"+name+"`")
			}
			if !managed(nsg.Tags) {
				return foreignResourceErr("network security group", name)
			}
			nsgOK = nsg.Properties != nil && rulesMatch(nsg.Properties.SecurityRules)
			return nil
		},
		func() error {
			vnet, err := p.vnets.Get(ctx, GroupName, name, nil)
			if err != nil {
				if isNotFound(err) {
					return nil
				}
				return translate(err, "read the virtual network `"+name+"`")
			}
			if !managed(vnet.Tags) {
				return foreignResourceErr("virtual network", name)
			}
			vnetOK = subnetGuarded(&vnet.VirtualNetwork, p.groupID()+"/providers/Microsoft.Network/networkSecurityGroups/"+name)
			return nil
		},
	)
	return nsgOK && vnetOK, err
}

// subnetGuarded reports whether the network has Salvo's subnet and the
// subnet has the firewall.
func subnetGuarded(vnet *armnetwork.VirtualNetwork, nsgID string) bool {
	if vnet.Properties == nil {
		return false
	}
	for _, s := range vnet.Properties.Subnets {
		if s != nil && strings.EqualFold(deref(s.Name), subnetName) && s.Properties != nil &&
			s.Properties.NetworkSecurityGroup != nil && strings.EqualFold(deref(s.Properties.NetworkSecurityGroup.ID), nsgID) {
			return true
		}
	}
	return false
}

// inParallel runs the functions at the same time and returns the first error.
func inParallel(fns ...func() error) error {
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// ensureRegistered turns on the Azure services that Salvo uses. This is a
// setting of the subscription. It is free, it changes no existing resource,
// and the Azure portal does the same without asking when somebody makes
// their first virtual machine.
func (p *Provider) ensureRegistered(ctx context.Context) error {
	fns := make([]func() error, len(resourceProviders))
	for i, ns := range resourceProviders {
		fns[i] = func() error { return p.ensureProvider(ctx, ns) }
	}
	return inParallel(fns...)
}

func (p *Provider) ensureProvider(ctx context.Context, namespace string) error {
	state := func() (string, error) {
		res, err := p.rps.Get(ctx, namespace, nil)
		if err != nil {
			return "", translate(err, "read whether the service "+namespace+" is turned on")
		}
		return deref(res.RegistrationState), nil
	}
	st, err := state()
	if err != nil {
		return err
	}
	if strings.EqualFold(st, "Registered") {
		return nil
	}
	if !strings.EqualFold(st, "Registering") {
		p.say("Turning on the Azure service " + namespace + " for this subscription. This happens once and takes a minute or two.")
		if _, err := p.rps.Register(ctx, namespace, nil); err != nil {
			if c, ok := readCloudError(err); ok && isAuth(c) {
				return &Error{Kind: provider.ErrUnauthorized, Code: c.code(),
					Message: "The subscription has not turned on the Azure service " + namespace + " yet, and your login may not do it. Ask an owner of the subscription to run `az provider register -n " + namespace + "` (it needs the permission " + namespace + "/register/action, which the roles Contributor and Owner have), then try again."}
			}
			return translate(err, "turn on the service "+namespace)
		}
	}
	deadline := time.Now().Add(10 * time.Minute)
	for {
		if err := sleep(ctx, 4*time.Second); err != nil {
			return err
		}
		st, err := state()
		if err != nil {
			return err
		}
		if strings.EqualFold(st, "Registered") {
			return nil
		}
		if time.Now().After(deadline) {
			return userErr(nil, "Azure is still turning on the service "+namespace+" after 10 minutes. Try again in a few minutes.")
		}
	}
}

// ensureGroup makes the resource group. A group with the same name that
// Salvo did not make is never adopted.
func (p *Provider) ensureGroup(ctx context.Context, location string) error {
	res, err := p.groups.Get(ctx, GroupName, nil)
	if err == nil {
		if !managed(res.Tags) {
			return foreignGroupErr()
		}
		return nil
	}
	if !isNotFound(err) {
		return translate(err, "read the resource group `"+GroupName+"`")
	}
	_, err = p.groups.CreateOrUpdate(ctx, GroupName, armresources.ResourceGroup{
		Location: ptr(location),
		Tags:     tagsIn(map[string]string{provider.LabelManaged: provider.ManagedValue}),
	}, nil)
	if err != nil {
		return translate(err, "make the resource group `"+GroupName+"`")
	}
	return nil
}

func foreignGroupErr() error {
	return userErr(nil, "The subscription already has a resource group named `"+GroupName+"` that Salvo did not make, and Salvo does not touch it. "+
		"If the group is for Salvo, give it the tag "+provider.LabelManaged+"="+provider.ManagedValue+
		" (`az group update -n "+GroupName+" --set tags."+provider.LabelManaged+"="+provider.ManagedValue+"`). If it is not, rename or remove it, or use another subscription.")
}

// groupIsOurs reports whether the resource group exists and carries the tag.
// It returns ErrNotFound when the group is missing.
func (p *Provider) groupIsOurs(ctx context.Context) error {
	res, err := p.groups.Get(ctx, GroupName, nil)
	if err != nil {
		if isNotFound(err) {
			return provider.ErrNotFound
		}
		return translate(err, "read the resource group `"+GroupName+"`")
	}
	if !managed(res.Tags) {
		return foreignGroupErr()
	}
	return nil
}

func foreignResourceErr(kind, name string) error {
	return userErr(nil, "The resource group `"+GroupName+"` holds a "+kind+" named `"+name+"` that Salvo did not make (it has no tag "+provider.LabelManaged+"="+provider.ManagedValue+"). Salvo does not change it. Rename or remove it, then try again.")
}

// firewallRule is one inbound rule of the network security group.
type firewallRule struct {
	Name     string
	Priority int32
	Protocol armnetwork.SecurityRuleProtocol
	Port     string
	Access   armnetwork.SecurityRuleAccess
}

// firewallRules lets in SSH, Tailscale and ping, and nothing else. The last
// rule is needed because Azure adds rules of its own that let in everything
// from the same virtual network and from its load balancers; a rule with a
// lower number wins over them.
var firewallRules = []firewallRule{
	{"salvo-ssh", 100, armnetwork.SecurityRuleProtocolTCP, "22", armnetwork.SecurityRuleAccessAllow},
	{"salvo-tailscale", 110, armnetwork.SecurityRuleProtocolUDP, "41641", armnetwork.SecurityRuleAccessAllow},
	{"salvo-ping", 120, armnetwork.SecurityRuleProtocolIcmp, "*", armnetwork.SecurityRuleAccessAllow},
	{"salvo-deny-the-rest", 4096, armnetwork.SecurityRuleProtocolAsterisk, "*", armnetwork.SecurityRuleAccessDeny},
}

func desiredRules() []*armnetwork.SecurityRule {
	out := make([]*armnetwork.SecurityRule, 0, len(firewallRules))
	for _, r := range firewallRules {
		out = append(out, &armnetwork.SecurityRule{
			Name: ptr(r.Name),
			Properties: &armnetwork.SecurityRulePropertiesFormat{
				Priority:                 ptr(r.Priority),
				Direction:                ptr(armnetwork.SecurityRuleDirectionInbound),
				Access:                   ptr(r.Access),
				Protocol:                 ptr(r.Protocol),
				SourceAddressPrefix:      ptr("*"),
				SourcePortRange:          ptr("*"),
				DestinationAddressPrefix: ptr("*"),
				DestinationPortRange:     ptr(r.Port),
			},
		})
	}
	return out
}

// rulesMatch reports whether the firewall has exactly the wanted rules.
func rulesMatch(have []*armnetwork.SecurityRule) bool {
	if len(have) != len(firewallRules) {
		return false
	}
	byName := map[string]*armnetwork.SecurityRulePropertiesFormat{}
	for _, r := range have {
		if r != nil && r.Properties != nil {
			byName[strings.ToLower(deref(r.Name))] = r.Properties
		}
	}
	for _, want := range firewallRules {
		pr, ok := byName[want.Name]
		if !ok {
			return false
		}
		if deref(pr.Priority) != want.Priority || deref(pr.Direction) != armnetwork.SecurityRuleDirectionInbound ||
			deref(pr.Access) != want.Access || !strings.EqualFold(string(deref(pr.Protocol)), string(want.Protocol)) ||
			deref(pr.DestinationPortRange) != want.Port || deref(pr.SourceAddressPrefix) != "*" ||
			deref(pr.SourcePortRange) != "*" || deref(pr.DestinationAddressPrefix) != "*" ||
			len(pr.SourceAddressPrefixes) != 0 || len(pr.DestinationPortRanges) != 0 || len(pr.DestinationAddressPrefixes) != 0 {
			return false
		}
	}
	return true
}

// ensureNetwork makes the firewall and the virtual network of a region.
func (p *Provider) ensureNetwork(ctx context.Context, location string) error {
	name := networkName(location)
	tags := tagsIn(map[string]string{provider.LabelManaged: provider.ManagedValue})

	var nsgID string
	nsg, err := p.nsgs.Get(ctx, GroupName, name, nil)
	if err != nil && !isNotFound(err) {
		return translate(err, "read the firewall `"+name+"`")
	}
	if err == nil {
		if !managed(nsg.Tags) {
			return foreignResourceErr("network security group", name)
		}
		if nsg.Properties != nil && rulesMatch(nsg.Properties.SecurityRules) {
			nsgID = deref(nsg.ID)
		}
	}
	if nsgID == "" {
		poller, err := p.nsgs.BeginCreateOrUpdate(ctx, GroupName, name, armnetwork.SecurityGroup{
			Location:   ptr(location),
			Tags:       tags,
			Properties: &armnetwork.SecurityGroupPropertiesFormat{SecurityRules: desiredRules()},
		}, nil)
		res, err := wait(ctx, poller, err)
		if err != nil {
			return translate(err, "make the firewall `"+name+"`")
		}
		nsgID = deref(res.ID)
	}

	vnet, err := p.vnets.Get(ctx, GroupName, name, nil)
	if err == nil {
		if !managed(vnet.Tags) {
			return foreignResourceErr("virtual network", name)
		}
		if subnetGuarded(&vnet.VirtualNetwork, nsgID) {
			return nil
		}
	} else if !isNotFound(err) {
		return translate(err, "read the virtual network `"+name+"`")
	}
	poller, err := p.vnets.BeginCreateOrUpdate(ctx, GroupName, name, armnetwork.VirtualNetwork{
		Location: ptr(location),
		Tags:     tags,
		Properties: &armnetwork.VirtualNetworkPropertiesFormat{
			// Each region has its own network and they are not connected,
			// so all of them can use the same private range.
			AddressSpace: &armnetwork.AddressSpace{AddressPrefixes: []*string{ptr("10.77.0.0/16")}},
			Subnets: []*armnetwork.Subnet{{
				Name: ptr(subnetName),
				Properties: &armnetwork.SubnetPropertiesFormat{
					AddressPrefix:        ptr("10.77.0.0/20"),
					NetworkSecurityGroup: &armnetwork.SecurityGroup{ID: ptr(nsgID)},
				},
			}},
		},
	}, nil)
	if _, err := wait(ctx, poller, err); err != nil {
		return translate(err, "make the virtual network `"+name+"`")
	}
	return nil
}

// getIdentity returns the self-destruct identity, or ErrNotFound.
func (p *Provider) getIdentity(ctx context.Context) (*armmsi.Identity, error) {
	res, err := p.ids.Get(ctx, GroupName, IdentityName, nil)
	if err != nil {
		if isNotFound(err) {
			return nil, provider.ErrNotFound
		}
		return nil, translate(err, "read the managed identity `"+IdentityName+"`")
	}
	if !managed(res.Tags) {
		return nil, foreignResourceErr("managed identity", IdentityName)
	}
	return &res.Identity, nil
}

// ensureIdentity makes the identity that a server uses to delete itself and
// gives it the role on the resource group. One identity serves all regions.
// A caller that may not give roles still gets a nil error: everything else
// works, and SelfDestructReady says what is missing.
func (p *Provider) ensureIdentity(ctx context.Context, location string) error {
	id, err := p.getIdentity(ctx)
	if err == provider.ErrNotFound {
		res, cerr := p.ids.CreateOrUpdate(ctx, GroupName, IdentityName, armmsi.Identity{
			Location: ptr(location),
			Tags:     tagsIn(map[string]string{provider.LabelManaged: provider.ManagedValue}),
		}, nil)
		if cerr != nil {
			return translate(cerr, "make the managed identity `"+IdentityName+"`")
		}
		id, err = &res.Identity, nil
	}
	if err != nil {
		return err
	}
	if id.Properties == nil || deref(id.Properties.PrincipalID) == "" {
		return userErr(nil, "Azure made the managed identity `"+IdentityName+"` but did not say who it is. Try again in a minute.")
	}
	principal := *id.Properties.PrincipalID
	name := roleAssignmentName(p.groupID(), principal, selfDestructRoleGUID)
	if _, err := p.roles.Get(ctx, p.groupID(), name, nil); err == nil {
		return nil
	}
	params := armauthorization.RoleAssignmentCreateParameters{Properties: &armauthorization.RoleAssignmentProperties{
		PrincipalID:      ptr(principal),
		RoleDefinitionID: ptr(p.roleDefinitionID(selfDestructRoleGUID)),
		// Without the type, Azure looks the identity up in the directory,
		// and a new identity is not there for the first seconds.
		PrincipalType: ptr(armauthorization.PrincipalTypeServicePrincipal),
	}}
	for attempt := 0; ; attempt++ {
		_, err := p.roles.Create(ctx, p.groupID(), name, params, nil)
		if err == nil || hasCode(err, "RoleAssignmentExists") {
			return nil
		}
		if c, ok := readCloudError(err); ok && isAuth(c) {
			// The caller may not give roles. That is allowed.
			return nil
		}
		if hasCode(err, "PrincipalNotFound") && attempt < 10 {
			if serr := sleep(ctx, 3*time.Second); serr != nil {
				return serr
			}
			continue
		}
		return translate(err, "give the managed identity `"+IdentityName+"` the role "+selfDestructRoleName)
	}
}

func (p *Provider) roleDefinitionID(guid string) string {
	return "/subscriptions/" + p.sub + "/providers/Microsoft.Authorization/roleDefinitions/" + guid
}

// roleAssignmentName builds the name of the role assignment. Azure wants a
// GUID. Salvo derives it from what the assignment says, so that a second
// Prepare finds the first assignment and makes no duplicate.
func roleAssignmentName(scope, principal, role string) string {
	sum := sha1.Sum([]byte(strings.ToLower("salvo|" + scope + "|" + principal + "|" + role)))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x50 // version 5: a name-based GUID
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// SelfDestructReady reports whether a server in the region can delete
// itself. When it cannot, the text says in plain words what is missing and
// who can fix it. The error is for a failure of the check itself.
//
// This method is not part of provider.Provider. The engine can reach it with
// a type assertion.
func (p *Provider) SelfDestructReady(ctx context.Context, location string) (bool, string, error) {
	if err := p.groupIsOurs(ctx); err != nil {
		if err == provider.ErrNotFound {
			return false, "Salvo has not prepared this Azure subscription yet. Start a machine once, and Salvo makes what it needs.", nil
		}
		return false, "", err
	}
	id, err := p.getIdentity(ctx)
	if err == provider.ErrNotFound {
		return false, "The managed identity `" + IdentityName + "` is missing. Start a machine once, and Salvo makes it again.", nil
	}
	if err != nil {
		return false, "", err
	}
	principal := ""
	if id.Properties != nil {
		principal = deref(id.Properties.PrincipalID)
	}
	missing := "A server in Azure deletes itself with the managed identity `" + IdentityName + "`. That identity needs the role " + selfDestructRoleName +
		" on the resource group `" + GroupName + "`, and your login may not give roles. " +
		"Ask an owner of the subscription to give that role to the identity, or to give you the role User Access Administrator on the resource group `" + GroupName + "`; then start a machine again. " +
		"Until then an idle server keeps running until you run `salvo down`."

	// The assignment that Prepare makes has a known name.
	if _, err := p.roles.Get(ctx, p.groupID(), roleAssignmentName(p.groupID(), principal, selfDestructRoleGUID), nil); err == nil {
		return true, "", nil
	}
	// Somebody may have given the role by hand, or a wider one.
	enough := map[string]bool{selfDestructRoleGUID: true, roleContributorGUID: true, roleOwnerGUID: true}
	pager := p.roles.NewListForScopePager(p.groupID(), &armauthorization.RoleAssignmentsClientListForScopeOptions{Filter: ptr("atScope()")})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			if c, ok := readCloudError(err); ok && isAuth(c) {
				return false, missing, nil
			}
			return false, "", translate(err, "read the roles on the resource group `"+GroupName+"`")
		}
		for _, a := range page.Value {
			if a == nil || a.Properties == nil || !strings.EqualFold(deref(a.Properties.PrincipalID), principal) {
				continue
			}
			if enough[strings.ToLower(lastSegment(deref(a.Properties.RoleDefinitionID)))] {
				return true, "", nil
			}
		}
	}
	return false, missing, nil
}
