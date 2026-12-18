package hyperv

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/resolvers"
)

// checkNATOverlap refuses a build whose NAT prefix overlaps the build link,
// before any VM boots: the relay's upstream and its build segment would
// share addresses. natName is the NAT read back from the host, "" when the
// host has none yet and nat is the default prefix a build would make one on;
// the refusal says which it checked.
func checkNATOverlap(natName string, nat netip.Prefix, link buildlink.Link) error {
	if !nat.Overlaps(link.Net) {
		return nil
	}
	which := fmt.Sprintf("the Hyper-V NAT %q on this host (%s)", natName, nat)
	if natName == "" {
		which = fmt.Sprintf("the Hyper-V default NAT prefix %s (this host has no "+
			"NAT yet; the network service would make one there)", nat)
	}
	return driver.Fixable(
		"set [vm] build_link in warden.toml (or pass --build-link) to a /30 outside "+
			nat.String()+", or put the NAT on another prefix: "+
			otherPrefixFix(natName, "<prefix>"),
		"%s overlaps the build link %s", which, link)
}

// otherPrefixFix is how builds get a NAT on another prefix: setup makes a
// durable network there, with the flags setup requires, and the network is
// configured. A host has one NAT, so the one it has is removed first: nat
// is its name, "" when the host has none. prefix is how the command names
// the new prefix.
func otherPrefixFix(nat, prefix string) string {
	fix := "run `warden setup --driver hyperv --network <name> --nat-prefix " + prefix +
		" --host-ip <an address in that prefix>` from an elevated shell and set " +
		`[driver.hyperv] network = "<name>" (or pass --network <name>)`
	if nat == "" {
		return fix
	}
	return "once nothing uses the NAT " + nat + ", remove it from an elevated shell " +
		"(Remove-NetNat -Name " + nat + "; Remove-VMSwitch -Name " + nat + "), then " + fix
}

// vmDNSFix is the remedy every host-resolver refusal also names.
const vmDNSFix = "or set [vm] dns in warden.toml to DNS servers the relay can reach"

// resolverRule is Hyper-V's reachability rule for the relay VM's upstream
// resolvers: a loopback or link-local address would be the relay VM's own; one
// assigned to the host, or inside the NAT prefix, is the host side of WinNAT,
// which forwards no DNS; and one inside the build link is routed to the build
// VM.
func resolverRule(host []netip.Addr, nat netip.Prefix, link buildlink.Link) resolvers.Rule {
	return resolvers.Rules(resolvers.Loopback, resolvers.LinkLocal,
		func(a netip.Addr) string {
			for _, h := range host {
				if h == a.Unmap() {
					return "assigned to this host"
				}
			}
			return ""
		},
		resolvers.InPrefix(nat, "the Hyper-V NAT prefix"), resolvers.BuildLink(link))
}

// hostDNSSource reads the host's resolvers and names where they came from.
type hostDNSSource func() (list []netip.Addr, source string, err error)

// relayResolvers is the relay's upstream resolvers and where they came from:
// [vm] dns when set, each entry checked by the rule and the host never read;
// otherwise the host's, from hostDNS, minus those the rule excludes. An
// unusable [vm] dns entry, or no usable host resolver, is a fixable error.
func relayResolvers(hostDNS hostDNSSource, host []netip.Addr, nat netip.Prefix,
	link buildlink.Link, vmDNS []netip.Addr) (list []netip.Addr, source string, err error) {
	rule := resolverRule(host, nat, link)
	if len(vmDNS) > 0 {
		list, err := resolvers.Check(vmDNS, rule)
		if err != nil {
			return nil, resolvers.VMDNS, vmDNSRefusal(err, link)
		}
		return list, resolvers.VMDNS, nil
	}
	found, source, err := hostDNS()
	if err != nil {
		return nil, source, err
	}
	use, excluded := resolvers.Select(found, rule)
	if len(use) > 0 {
		return use, source, nil
	}
	fix := "give the host an off-host DNS server (on " + source + "), " + vmDNSFix
	for _, e := range excluded {
		if resolvers.InLink(link, e.Addr) {
			fix = "give the host an off-host DNS server outside the build " +
				"link " + link.String() + " (on " + source + "), or set [vm] " +
				"build_link in warden.toml (or --build-link) to a /30 that " +
				"holds none of the host's resolvers, " + vmDNSFix
		}
	}
	what := "none on " + source
	if len(excluded) > 0 {
		what = "only resolvers it cannot reach on " + source + ": " +
			resolvers.JoinExcluded(excluded)
	}
	return nil, source, driver.Fixable(fix,
		"the relay VM needs an upstream DNS server it can reach through WinNAT, "+
			"and the host has %s", what)
}

// vmDNSRefusal is the fixable form of resolvers.Check's refusal.
func vmDNSRefusal(err error, link buildlink.Link) error {
	fix := "change or remove that entry in [vm] dns"
	var ue *resolvers.UnusableError
	if errors.As(err, &ue) && resolvers.InLink(link, ue.Addr) {
		fix += ", or set [vm] build_link in warden.toml (or --build-link) to a /30 " +
			"that holds none of [vm] dns"
	}
	return driver.Fixable(fix, "%v", err)
}

// hostAddrs is the host's interface addresses, the rule's "assigned to this
// host" set.
func hostAddrs() ([]netip.Addr, error) {
	prefixes, err := driver.HostPrefixes()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, len(prefixes))
	for i, p := range prefixes {
		out[i] = p.Addr()
	}
	return out, nil
}
