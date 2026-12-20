package hyperv

import (
	"context"
	"net/netip"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/buildlink"
	"github.com/buildwarden/buildwarden/driver/winguest"
)

// groupFix is the remedy of a token without Hyper-V Administrators.
const groupFix = "add your account to the Hyper-V Administrators group (from an " +
	"elevated shell: Add-LocalGroupMember -Group 'Hyper-V Administrators' -Member " +
	"<account>), then sign out and in again"

// relayVisibleFix is the remedy for a relay disk Hyper-V cannot see.
const relayVisibleFix = "move the driver and its relay boot disk to a folder outside " +
	"AppData, or run from a terminal that is not started by a packaged app"

// buildPlan is what a build's checks found: everything Run needs that can
// be read before anything of the build exists.
type buildPlan struct {
	// network is the configured durable network, "" for none.
	network string
	vm      sharedVM
	link    buildlink.Link
	store   store
	// relayDisk is the relay boot disk, used in place.
	relayDisk string
	executor  []byte
	image     buildImage
	// refreshAfter and minGrace are the two image ages of the request.
	refreshAfter, minGrace time.Duration
	// facts is the one read of the host.
	facts hostFacts
	// nat is the NAT the build is expected to get; the service decides.
	nat natPlan
	// dns is the relay's upstream resolvers.
	dns []netip.Addr
}

// Preflight is run's probe: the checks a build makes before any work,
// cheapest first, and nothing else. The first check that fails is the
// refusal; doctor shows all of them. It creates nothing.
func (d *Driver) Preflight(ctx context.Context, start *driver.Start) error {
	_, err := d.plan(ctx, start)
	return err
}

// plan makes a build's checks in order: the settings, the files, the token,
// an --image's chain, the network service, then the one read of the host.
func (d *Driver) plan(ctx context.Context, start *driver.Start) (*buildPlan, error) {
	p := &buildPlan{}
	var err error
	if p.vm, err = vmSettings(start.VM); err != nil {
		return nil, err
	}
	p.link = p.vm.link.OrDefault()
	if start.Settings != nil {
		p.network = networkOf(start.Settings)
		p.refreshAfter, _ = start.Settings.Age("image-refresh-after")
		p.minGrace, _ = start.Settings.Age("image-min-grace")
	}
	if err := checkNetworkName(p.network); err != nil {
		return nil, err
	}
	if start.Image != "" {
		if p.image, err = explicitImage(start.Image); err != nil {
			return nil, err
		}
	}
	if err := d.planFiles(ctx, start, p); err != nil {
		return nil, err
	}
	if !d.token().canRunVMs() {
		return nil, driver.Fixable(groupFix,
			"this account's token does not carry Hyper-V Administrators, which "+
				"every VM operation of a build needs")
	}
	if start.Image != "" {
		if err := checkImageChain(ctx, d.prov, p.image.Chain[0]); err != nil {
			return nil, err
		}
	}
	if err := d.serviceState(ctx).err(); err != nil {
		return nil, err
	}
	facts, err := d.readHost(ctx, p.network, false)
	if err != nil {
		return nil, err
	}
	if err := facts.platformRefusal(); err != nil {
		return nil, err
	}
	p.facts = facts
	if p.nat, p.dns, err = planNetwork(facts, p.network, p.link, p.vm.dns); err != nil {
		return nil, err
	}
	return p, nil
}

// planFiles checks the files of a build: the relay disk and its stamp, the
// executor, the cache directory, the prepared chain and its grace, and
// that Hyper-V can open each disk where it is.
func (d *Driver) planFiles(ctx context.Context, start *driver.Start, p *buildPlan) error {
	var err error
	if p.relayDisk, err = relayDisk(ctx, d.relay, d.relayDir); err != nil {
		return err
	}
	if err := driver.CheckHostLink(p.link); err != nil {
		return err
	}
	if p.executor, err = d.executor(); err != nil {
		return err
	}
	var set driver.Settings = noSettings{}
	if start.Settings != nil {
		set = start.Settings
	}
	if p.store, err = d.storeOf(set); err != nil {
		return err
	}
	if start.Image == "" {
		if p.image, err = p.store.preparedImage(); err != nil {
			return err
		}
		pb, _, _ := p.store.activePrepared()
		if _, err := winguest.CheckFreshness(pb.freshness(), d.now(), p.refreshAfter,
			p.minGrace, prepareFix); err != nil {
			return err
		}
	}
	if err := checkFilesVisible(relayVisibleFix, p.relayDisk); err != nil {
		return err
	}
	return checkFilesVisible(cacheVisibleFix, p.image.Chain...)
}

// planNetwork predicts the build's NAT from the host read and makes the
// checks a build's network takes before any VM: the NAT's prefix against
// the build link, and the relay's resolvers.
func planNetwork(f hostFacts, network string, link buildlink.Link,
	vmDNS []netip.Addr) (natPlan, []netip.Addr, error) {
	nat, err := predictNAT(f, network)
	if err != nil {
		return natPlan{}, nil, err
	}
	if err := checkNATOverlap(nat.Name, nat.Prefix, link); err != nil {
		return nat, nil, err
	}
	dns, _, err := f.resolvers(nat, link, vmDNS)
	return nat, dns, err
}

// resolvers is the relay's upstream resolvers and where they came from.
func (f hostFacts) resolvers(nat natPlan, link buildlink.Link,
	vmDNS []netip.Addr) ([]netip.Addr, string, error) {
	host, err := hostAddrs()
	if err != nil {
		return nil, "", driver.Fixable(doctorFix,
			"could not read this host's addresses: %v", err)
	}
	return relayResolvers(func() ([]netip.Addr, string, error) {
		return f.DNS, f.DNSSource, f.DNSErr
	}, host, nat.Prefix, link, vmDNS)
}

// noSettings is a request with no settings: every value is not set.
type noSettings struct{ driver.Settings }

func (noSettings) String(string) (string, bool)     { return "", false }
func (noSettings) Age(string) (time.Duration, bool) { return 0, false }
func (noSettings) Bool(string) (value, ok bool)     { return false, false }
