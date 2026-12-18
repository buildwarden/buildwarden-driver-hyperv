// Package relaydisk holds the text tests of the relay disk recipe.
package relaydisk

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The relay VM's init and build-uki.sh are shell, checked here as text:
// these tests run neither. Their boot paths are exercised on native hosts.

func readTool(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// code drops the comment lines, so a check reads only what the shell runs.
func code(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// seedModules are the relay seed's storage, SCSI CD-ROM and ISO 9660
// modules, dependencies first, as build-uki.sh copies and the init loads them.
var seedModules = []string{"scsi_common", "scsi_mod", "scsi_transport_fc", "hv_storvsc",
	"cdrom", "sr_mod", "isofs"}

func TestRelayInitKeyReader(t *testing.T) {
	s := code(readTool(t, "init"))
	// One reader for both sources, and no other loop over the command line.
	if n := strings.Count(s, "\nread_keys() {"); n != 1 {
		t.Errorf("the init defines read_keys %d times, want once", n)
	}
	for _, call := range []string{"read_keys /proc/cmdline < /proc/cmdline",
		`read_keys "the relay seed" < /tmp/warden-relay.conf`} {
		if !strings.Contains(s, call) {
			t.Errorf("the init lacks %q", call)
		}
	}
	// read_keys over the command line, and the Hyper-V refusal's scan.
	if n := strings.Count(s, "/proc/cmdline"); n != 3 {
		t.Errorf("the init reads /proc/cmdline outside read_keys and the Hyper-V "+
			"refusal (%d mentions)", n)
	}
	for _, banned := range []string{"eval ", ". /", "source ", "UPSTREAM_DNS",
		"NAT_IP=1", "NAT_IP=2", "NAT_IP=9"} {
		if strings.Contains(s, banned) {
			t.Errorf("the init contains %q", banned)
		}
	}
	if !strings.Contains(s, "set -f") {
		t.Error("the init does not turn off glob expansion of the words it reads")
	}
	// Each value is checked, and warden.dns stops the init naming the claim
	// field that replaced it.
	for _, want := range []string{
		"dhcp|static) ;;",
		`is_quad "$v" || stop "warden.nat_ip=`,
		`is_quad "$v" || stop "warden.nat_gw=`,
		"[1-9]|[12][0-9]|30) ;;",
		"*[!0-9a-f]*)",
		`[ "${#v}" -eq 64 ]`,
		`[ "$v" = 1 ] ||`,
		"no relay seed (WARDENRELAY)",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the init lacks the check %q", want)
		}
	}
	if !regexp.MustCompile(`warden\.dns=\*\)\s*\n\s*stop "[^"]*" \\\n\s*"[^"]*upstream_dns`).
		MatchString(s) {
		t.Error("warden.dns does not stop the init naming upstream_dns")
	}
	// A static upstream needs all three values, and a failed lease stops.
	if !strings.Contains(s, "warden.net=static needs warden.nat_ip, warden.nat_prefix "+
		"and warden.nat_gw") ||
		!regexp.MustCompile(`udhcpc [^\n]*\|\|\s*stop "no DHCP lease on`).MatchString(s) {
		t.Error("the init does not stop on a partial static upstream or a failed lease")
	}
}

func TestRelayInitSeedOnlyOnHyperV(t *testing.T) {
	s := code(readTool(t, "init"))
	block := regexp.MustCompile(`(?s)\nif \[ "\$HYPERV" = 1 \]; then\n(.*?)\nfi\n`).
		FindAllStringSubmatch(s, -1)
	seed := ""
	for _, m := range block {
		if strings.Contains(m[1], "read_seed") {
			seed = m[1]
		}
	}
	if seed == "" {
		t.Fatal("no HYPERV block reads the seed")
	}
	if n := strings.Count(s, "\n    read_seed\n"); n != 1 ||
		!strings.Contains(seed, "\n    read_seed\n") {
		t.Errorf("read_seed is called %d times, or outside the HYPERV block", n)
	}
	for _, m := range seedModules {
		if !strings.Contains(seed, m) {
			t.Errorf("the HYPERV block does not load %s before reading the seed", m)
		}
	}
	for _, want := range []string{"-lt 100", "mount -t iso9660 -o ro /dev/sr0",
		"cp /run/seed/warden-relay.conf /tmp/warden-relay.conf", "umount /run/seed"} {
		if !strings.Contains(s, want) {
			t.Errorf("read_seed lacks %q", want)
		}
	}
}

// TestRelayInitHyperVSeedAlone: on Hyper-V the seed and the command line never
// both supply a key.
func TestRelayInitHyperVSeedAlone(t *testing.T) {
	s := code(readTool(t, "init"))
	// The seed alone supplies the keys (the design's Defaults and overrides):
	// the command line is read only in the other branch, and a warden.* word
	// on it stops the init, naming the key, before the seed is read.
	branches := regexp.MustCompile(
		`(?s)\nif \[ "\$HYPERV" = 1 \]; then\n(.*?)\nelse\n(.*?)\nfi\n`).
		FindStringSubmatch(s)
	if branches == nil || strings.Contains(branches[1], "\nfi\n") ||
		!strings.Contains(branches[1], "\n    read_seed\n") {
		t.Fatal("the seed-reading HYPERV block has no else branch")
	}
	if strings.Contains(branches[1], "read_keys /proc/cmdline") ||
		strings.TrimSpace(branches[2]) != "read_keys /proc/cmdline < /proc/cmdline" {
		t.Error("the command line's keys are read on Hyper-V, or not only off it")
	}
	refuse := regexp.MustCompile(`(?s)for kv in \$\(cat /proc/cmdline\); do\s*` +
		`case "\$kv" in warden\.\*\)\s*stop "\$\{kv%%=\*\} on the kernel command line`)
	if loc := refuse.FindStringIndex(branches[1]); loc == nil ||
		loc[0] > strings.Index(branches[1], "read_seed") {
		t.Error("a warden.* word on the Hyper-V command line does not stop the init, " +
			"naming the key, before the seed is read")
	}
}

func TestRelayInitWritesNoNetworkValue(t *testing.T) {
	s := readTool(t, "init")
	// The udhcpc lease script writes the lease's resolvers, which the relay's
	// absent-field default reads; nothing else writes resolv.conf.
	lease := regexp.MustCompile(`(?s)<< 'DHCP'\n.*?\nDHCP\n`)
	if !lease.MatchString(s) {
		t.Fatal("no udhcpc lease script heredoc")
	}
	if strings.Contains(lease.ReplaceAllString(s, ""), "resolv.conf") {
		t.Error("the init writes resolv.conf outside the udhcpc lease script")
	}
	if m := regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`).
		FindAllString(s, -1); len(m) > 0 {
		t.Errorf("the init carries IPv4 literals %v", m)
	}
	// Console lines name keys, never the token.
	for i, l := range strings.Split(code(s), "\n") {
		if regexp.MustCompile(`\b(say|stop|echo)\b`).MatchString(l) &&
			strings.Contains(l, "CLAIM_TOKEN") {
			t.Errorf("line %d prints the token: %s", i+1, l)
		}
	}
	tok := regexp.MustCompile(`(?s)warden\.claim_token=\*\)(.*?);;`).FindStringSubmatch(s)
	if tok == nil {
		t.Fatal("no claim_token case")
	}
	if regexp.MustCompile(`stop "[^"]*\$v`).MatchString(tok[1]) {
		t.Error("the claim_token check prints the value it refuses")
	}
}

// TestRelayInitUpstreamInput: on the upstream interface the init accepts
// established traffic and new TCP 8301 (the claim), and drops every other
// inbound flow, in that order and before the relay starts.
func TestRelayInitUpstreamInput(t *testing.T) {
	s := code(readTool(t, "init"))
	rules := []string{
		`iptables -A INPUT -i "$NAT_IF" -m state --state ESTABLISHED,RELATED -j ACCEPT`,
		`iptables -A INPUT -i "$NAT_IF" -p tcp --dport 8301 -m state --state NEW -j ACCEPT`,
		`iptables -A INPUT -i "$NAT_IF" -j DROP`,
	}
	last := -1
	for _, r := range rules {
		i := strings.Index(s, r)
		if i < 0 {
			t.Fatalf("the init does not run %s", r)
		}
		if i < last {
			t.Errorf("the init runs %s before the rule above it", r)
		}
		last = i
	}
	if start := strings.Index(s, "/sbin/relay -mode vm"); start < last {
		t.Error("the relay starts before the upstream INPUT rules are set")
	}
	if n := strings.Count(s, `INPUT -i "$NAT_IF"`); n != len(rules) {
		t.Errorf("the init has %d INPUT rules on the upstream interface, want exactly %d",
			n, len(rules))
	}
}

func TestRelayBuildShipsSeedModules(t *testing.T) {
	s := code(readTool(t, "build-uki.sh"))
	for _, m := range []string{"drivers/scsi/scsi_common", "drivers/scsi/scsi_mod",
		"drivers/scsi/scsi_transport_fc", "drivers/scsi/hv_storvsc",
		"drivers/cdrom/cdrom", "drivers/scsi/sr_mod", "fs/isofs/isofs"} {
		if !strings.Contains(s, m+".ko.gz") {
			t.Errorf("build-uki.sh does not copy %s.ko.gz", m)
		}
	}
	// Dependencies first, in the order the init loads them.
	last := -1
	for _, m := range seedModules {
		i := strings.Index(s, "/"+m+".ko.gz")
		if i < last {
			t.Errorf("build-uki.sh lists %s before a module it depends on", m)
		}
		last = i
	}
}

// inputNames are the nine inputs build-uki.sh requires, in the lock's order.
var inputNames = []string{"alpine-minirootfs.tar.gz", "linux-virt.apk", "iptables.apk",
	"iptables-legacy.apk", "libxtables.apk", "libip4tc.apk", "libip6tc.apk",
	"libmnl.apk", "libnftnl.apk"}

// TestInputsLock: one line per input build-uki.sh requires, each with a
// SHA-256 and a URL under the Alpine branch lock-inputs.sh names.
func TestInputsLock(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(readTool(t, "inputs.lock"), "\n"), "\n")
	if len(lines) != len(inputNames) {
		t.Fatalf("inputs.lock has %d lines, want %d", len(lines), len(inputNames))
	}
	branch := regexp.MustCompile(`\nalpine=([0-9.]+)\n`).
		FindStringSubmatch(readTool(t, "lock-inputs.sh"))
	if branch == nil {
		t.Fatal("lock-inputs.sh names no Alpine branch")
	}
	under := "https://dl-cdn.alpinelinux.org/alpine/v" + branch[1] + "/"
	uki := code(readTool(t, "build-uki.sh"))
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for i, l := range lines {
		f := strings.Split(l, " ")
		if len(f) != 3 {
			t.Errorf("line %d has %d fields, want name, SHA-256, URL", i+1, len(f))
			continue
		}
		if f[0] != inputNames[i] {
			t.Errorf("line %d names %s, want %s", i+1, f[0], inputNames[i])
		}
		if !strings.Contains(uki, strings.TrimSuffix(f[0], ".apk")) {
			t.Errorf("build-uki.sh does not use %s", f[0])
		}
		if !digest.MatchString(f[1]) {
			t.Errorf("line %d: %q is not 64 lowercase hex digits", i+1, f[1])
		}
		if !strings.HasPrefix(f[2], under) {
			t.Errorf("line %d: %s is not under %s", i+1, f[2], under)
		}
	}
}

// TestBuildNeedsRelayBinary: build-uki.sh stops when the relay program is
// missing, at its one fixed path, and reads no other.
func TestBuildNeedsRelayBinary(t *testing.T) {
	s := code(readTool(t, "build-uki.sh"))
	for _, want := range []string{`RELAY_BIN="$CACHE_DIR/warden-relay"`,
		"no relay binary at tools/relay-disk/.cache/warden-relay", "fix: make relay"} {
		if !strings.Contains(s, want) {
			t.Errorf("build-uki.sh lacks %q", want)
		}
	}
	if strings.Contains(s, "${RELAY_BIN") {
		t.Error("build-uki.sh reads RELAY_BIN from the environment")
	}
	if !strings.Contains(s, `cp "$SCRIPT_DIR/init" "$ROOTFS_DIR/init"`) {
		t.Error("build-uki.sh does not install the init beside it")
	}
}
