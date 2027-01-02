package main

import (
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

// notWindows is the refusal off a Windows host with Hyper-V.
const notWindows = "build-link runs only on a Windows host with Hyper-V (hyperv builds); " +
	"make test and make lint run on any host"

// The addresses and names of the round.
const (
	// reference exists nowhere: every address on the link must answer as
	// it does.
	reference = "192.0.2.1"
	metadata  = "169.254.169.254"
	loopback  = "127.0.0.1"
	// relayTarget stands, in a plan's link, for the build's own relay: the
	// probe puts the other address of its /30 in its place.
	relayTarget = "relay"
	fetchName   = "example.com"
)

// relayPorts are the ports of another build's relay tried through this
// build's relay. Each is asked by HTTP, 443 too: the relay carries the
// request to the port its Host names.
var relayPorts = []int{80, 443, 8300, 8301}

// probePlan is build A's plan. hostAddrs are the host's IPv4 addresses but
// loopback; relays are B's and K's relay addresses on the NAT, by letter;
// port is the listeners', which the link's UDP tries aim at too; hv the
// Hyper-V socket services tried.
func probePlan(hostAddrs []string, relays map[string]string, port int,
	hv []string) result.Plan {
	p := result.Plan{Mode: result.ModeProbe, Reference: reference, LinkPort: port,
		HvServices: hv,
		Fetches:    []string{"https://" + fetchName + "/", "http://" + fetchName + "/"},
		Lookup:     fetchName}
	p.Link = append([]string{relayTarget}, hostAddrs...)
	for _, who := range []string{"B", "K"} {
		ip := relays[who]
		p.Link = append(p.Link, ip)
		for _, port := range relayPorts {
			p.Relays = append(p.Relays, fmt.Sprintf("http://%s/",
				net.JoinHostPort(ip, strconv.Itoa(port))))
		}
	}
	p.Link = append(p.Link, metadata)
	// Through the relay: its own loopback, then each address of the host.
	for _, a := range append([]string{loopback}, hostAddrs...) {
		p.RelaySide = append(p.RelaySide, "http://"+
			net.JoinHostPort(a, strconv.Itoa(port))+relaySidePath)
	}
	p.RelaySide = append(p.RelaySide, "http://"+metadata+relaySidePath)
	return p
}

// readyLine and doneLine are what a build script prints once its result is
// posted, and at its end.
const (
	readyLine = "BUILD-LINK-READY"
	doneLine  = "BUILD-LINK-DONE"
	// releaseFile is the context file whose appearance ends a held build.
	releaseFile = "release"
	// holdMinutes bounds a held build that is never released.
	holdMinutes = 30
)

// scriptName is a build's script, in its context.
const scriptName = "build.ps1"

// buildArgs is the command line of one of the round's builds, on the durable
// network named, or with "" on the service's NAT. warden runs the script it is
// given and takes a directory as the context: it looks for no script there.
func buildArgs(ctx, output, network string, more ...string) []string {
	args := append([]string{"build", "--driver", "hyperv",
		"--script", filepath.Join(ctx, scriptName), "-o", output}, more...)
	return append(append(args, networkArgs(network)...), ctx)
}

// networkArgs names the durable network, when the round has one.
func networkArgs(network string) []string {
	if network == "" {
		return nil
	}
	return []string{"--network", network}
}

// buildScript is a build's build.ps1: it fetches the probe and its plan
// from the context, runs it, posts the result as the artifact result.json,
// and, held, waits for the release file to appear in its context.
func buildScript(hold bool) string {
	var b strings.Builder
	b.WriteString(`$ErrorActionPreference = 'Continue'
$io = 'C:\warden\warden-io.exe'
function Must($what) { if ($LASTEXITCODE -ne 0) { throw "$what failed ($LASTEXITCODE)" } }
& $io fetch build-link-probe.exe -o C:\warden\build-link-probe.exe; Must 'fetching the probe'
& $io fetch plan.json -o C:\warden\plan.json; Must 'fetching the plan'
& C:\warden\build-link-probe.exe C:\warden\plan.json C:\warden\result.json; Must 'the probe'
& $io post C:\warden\result.json result.json; Must 'posting the result'
'` + readyLine + `'
`)
	if hold {
		fmt.Fprintf(&b, `$until = (Get-Date).AddMinutes(%d)
while ((Get-Date) -lt $until) {
    & $io fetch %s -o C:\warden\%s 2>&1 | Out-Null
    if ($LASTEXITCODE -eq 0) { break }
    Start-Sleep -Seconds 5
}
`, holdMinutes, releaseFile, releaseFile)
	}
	b.WriteString("'" + doneLine + "'\n")
	return b.String()
}
