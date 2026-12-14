package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The host is reached through PowerShell. Every script is a constant of
// the program; each value a script needs is handed to that one PowerShell
// process in an environment variable named BWHVS_..., which the script
// reads as data. No value is ever written into a script's text.

// envPrefix starts the name of every variable a script reads.
const envPrefix = "BWHVS_"

// psDone is the line a script prints last: a script that did not print it
// stopped early.
const psDone = "DONE"

// psHead begins every script: strict mode and stop-on-error, the modules
// by their full paths. psHostHead adds the modules the host scripts use.
// psTail ends it with the completion line, or the error's text as data.
const (
	psHead = `Microsoft.PowerShell.Core\Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$u = [System.Text.Encoding]::UTF8
$t = [char]9
try {
`
	psHostHead = psHead + `foreach ($m in 'Hyper-V', 'NetAdapter', 'NetNat', 'NetTCPIP') {
    Microsoft.PowerShell.Core\Import-Module -Name ($env:BWHVS_MODULES + '\' + $m)
}
`
	psTail = `'` + psDone + `'
} catch {
    'ERROR=' + [System.Convert]::ToBase64String($u.GetBytes([string]$_.Exception.Message))
    exit 1
}
`
	// psSwitchLine prints the switch $s: its Id, its type and its name.
	psSwitchLine = `'SWITCH=' + [string]$s.Id + $t + [string]$s.SwitchType + $t + ` +
		`[System.Convert]::ToBase64String($u.GetBytes([string]$s.Name))`

	// psHostAdapters collects in $found the host's own network adapters on
	// the switch whose Id is BWHVS_ID: the switch's management vNIC, found
	// by the switch's Id, and the adapter with that vNIC's device Id.
	psHostAdapters = `$found = @()
foreach ($a in @(Hyper-V\Get-VMNetworkAdapter -ManagementOS)) {
    if ([string]$a.SwitchId -eq $env:BWHVS_ID) {
        foreach ($n in @(NetAdapter\Get-NetAdapter -IncludeHidden)) {
            if ($n.DeviceID -eq $a.DeviceId) { $found += $n }
        }
    }
}
`
)

// The host scripts, one for each call of Host.
const (
	scriptSwitchesNamed = psHostHead + `foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ($s.Name -eq $env:BWHVS_NAME) { ` + psSwitchLine + ` }
}
` + psTail

	scriptSwitchByID = psHostHead + `foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ([string]$s.Id -eq $env:BWHVS_ID) { ` + psSwitchLine + ` }
}
` + psTail

	scriptCountBuildSwitches = psHostHead + `$c = 0
foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ($s.Name -match '` + protocol.BuildSwitchPattern + `') { $c++ }
}
'COUNT=' + $c
` + psTail

	scriptNATs = psHostHead + `foreach ($n in @(NetNat\Get-NetNat)) {
    'NAT=' + [System.Convert]::ToBase64String($u.GetBytes([string]$n.Name)) + $t + ` +
		`[System.Convert]::ToBase64String(` +
		`$u.GetBytes([string]$n.InternalIPInterfaceAddressPrefix))
}
` + psTail

	scriptHostAddresses = psHostHead + psHostAdapters + `foreach ($n in $found) {
    foreach ($ip in @(NetTCPIP\Get-NetIPAddress -InterfaceIndex $n.ifIndex ` +
		`-AddressFamily IPv4 -ErrorAction SilentlyContinue)) {
        'ADDR=' + [string]$ip.IPAddress
    }
}
` + psTail

	scriptCreateSwitch = psHostHead +
		`$s = Hyper-V\New-VMSwitch -Name $env:BWHVS_NAME -SwitchType $env:BWHVS_TYPE
` + psSwitchLine + `
` + psTail

	scriptAddHostAddress = psHostHead + psHostAdapters + `if ($found.Count -ne 1) {
    throw ('the switch has ' + $found.Count + ' host network adapters, expected 1')
}
$null = NetTCPIP\New-NetIPAddress -InterfaceIndex $found[0].ifIndex ` +
		`-IPAddress $env:BWHVS_ADDRESS -PrefixLength ([int]$env:BWHVS_PREFIXLEN)
` + psTail

	scriptCreateNAT = psHostHead + `$null = NetNat\New-NetNat -Name $env:BWHVS_NAME ` +
		`-InternalIPInterfaceAddressPrefix $env:BWHVS_PREFIX
` + psTail

	scriptRemoveNAT = psHostHead +
		`NetNat\Remove-NetNat -Name $env:BWHVS_NAME -Confirm:$false
` + psTail

	scriptRemoveSwitch = psHostHead + `foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ([string]$s.Id -eq $env:BWHVS_ID) { Hyper-V\Remove-VMSwitch -VMSwitch $s -Force }
}
` + psTail

	// The adapters of every VM, in any state, are counted and the switch
	// removed in this one script.
	scriptRemoveSwitchIfFree = psHostHead + `foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ([string]$s.Id -eq $env:BWHVS_ID) {
        $c = 0
        foreach ($a in @(Hyper-V\Get-VMNetworkAdapter -All)) {
            if ([string]$a.SwitchId -eq $env:BWHVS_ID) { $c++ }
        }
        'ATTACHED=' + $c
        if ($c -eq 0) { Hyper-V\Remove-VMSwitch -VMSwitch $s -Force }
    }
}
` + psTail
)

// psCommand is how one script is started: the program by its full path,
// its arguments, the whole of its environment and its working directory.
type psCommand struct {
	Program string
	Args    []string
	Env     []string
	Dir     string
}

// PowerShell is the Host of a Windows machine. root, system and computer
// are the system root, the system directory and the computer's name, asked
// of Windows; start runs a command and returns its standard output.
type PowerShell struct {
	root     string
	system   string
	computer string
	start    func(ctx context.Context, c psCommand) (string, error)
}

// command is the fixed way a script is started: Windows PowerShell by its
// full path under the system directory, with -NoProfile and
// -NonInteractive, the script as an encoded command, and an environment
// built here, not inherited: the system root, a PATH of the system
// directory only, a PSModulePath of its module directory only, the
// computer's name, and the script's values. The Hyper-V module needs
// COMPUTERNAME: it takes its default -ComputerName from it, and without it
// Get-VMSwitch and Get-VMNetworkAdapter fail with "Value cannot be null.
// Parameter name: name".
func (p *PowerShell) command(script string, vars map[string]string) psCommand {
	shell := p.system + `\WindowsPowerShell\v1.0`
	modules := shell + `\Modules`
	env := []string{
		"SystemRoot=" + p.root,
		"windir=" + p.root,
		"PATH=" + p.system,
		"PSModulePath=" + modules,
		"COMPUTERNAME=" + p.computer,
		envPrefix + "MODULES=" + modules,
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		env = append(env, envPrefix+name+"="+vars[name])
	}
	return psCommand{
		Program: shell + `\powershell.exe`,
		Args: []string{"-NoProfile", "-NonInteractive", "-OutputFormat", "Text",
			"-EncodedCommand", encodeScript(script)},
		Env: env,
		Dir: p.system,
	}
}

// encodeScript is script as -EncodedCommand takes it: UTF-16LE in base64.
func encodeScript(script string) string {
	units := utf16.Encode([]rune(script))
	raw := make([]byte, 2*len(units))
	for i, u := range units {
		raw[2*i], raw[2*i+1] = byte(u), byte(u>>8)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// run starts script with vars and returns the lines it printed before its
// completion line. A script that ended without that line failed: with the
// error it printed, or else with what start returned.
func (p *PowerShell) run(
	ctx context.Context, script string, vars map[string]string,
) ([]string, error) {
	out, err := p.start(ctx, p.command(script, vars))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			lines = append(lines, line)
		}
	}
	for _, line := range lines {
		if text, ok := strings.CutPrefix(line, "ERROR="); ok {
			return nil, errors.New(decode(text))
		}
	}
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 || lines[len(lines)-1] != psDone {
		return nil, errors.New("the script stopped before its end")
	}
	return lines[:len(lines)-1], nil
}

// decode reads text a script printed in base64, as it prints every string
// the host chose.
func decode(text string) string {
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return "(text the script printed could not be read)"
	}
	return string(raw)
}

// values returns the values of the lines that start with key and "=".
func values(lines []string, key string) []string {
	var out []string
	for _, line := range lines {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func parseSwitches(lines []string) ([]Switch, error) {
	var out []Switch
	for _, v := range values(lines, "SWITCH") {
		f := strings.Split(v, "\t")
		if len(f) != 3 {
			return nil, errors.New("the script printed a switch it could not describe")
		}
		out = append(out, Switch{ID: f[0], Type: f[1], Name: decode(f[2])})
	}
	return out, nil
}

func parseCount(lines []string, key string) (int, error) {
	v := values(lines, key)
	if len(v) != 1 {
		return 0, fmt.Errorf("the script printed %d counts, expected 1", len(v))
	}
	n, err := strconv.Atoi(v[0])
	if err != nil || n < 0 {
		return 0, errors.New("the script printed a count that is not a number")
	}
	return n, nil
}

// SwitchesNamed implements Host.
func (p *PowerShell) SwitchesNamed(ctx context.Context, name string) ([]Switch, error) {
	lines, err := p.run(ctx, scriptSwitchesNamed, map[string]string{"NAME": name})
	if err != nil {
		return nil, err
	}
	return parseSwitches(lines)
}

// SwitchByID implements Host.
func (p *PowerShell) SwitchByID(ctx context.Context, id string) ([]Switch, error) {
	lines, err := p.run(ctx, scriptSwitchByID, map[string]string{"ID": id})
	if err != nil {
		return nil, err
	}
	return parseSwitches(lines)
}

// CountBuildSwitches implements Host.
func (p *PowerShell) CountBuildSwitches(ctx context.Context) (int, error) {
	lines, err := p.run(ctx, scriptCountBuildSwitches, nil)
	if err != nil {
		return 0, err
	}
	return parseCount(lines, "COUNT")
}

// NATs implements Host.
func (p *PowerShell) NATs(ctx context.Context) ([]NAT, error) {
	lines, err := p.run(ctx, scriptNATs, nil)
	if err != nil {
		return nil, err
	}
	var out []NAT
	for _, v := range values(lines, "NAT") {
		name, prefix, ok := strings.Cut(v, "\t")
		if !ok {
			return nil, errors.New("the script printed a NAT it could not describe")
		}
		out = append(out, NAT{Name: decode(name), Prefix: decode(prefix)})
	}
	return out, nil
}

// HostAddresses implements Host.
func (p *PowerShell) HostAddresses(ctx context.Context, switchID string) ([]string, error) {
	lines, err := p.run(ctx, scriptHostAddresses, map[string]string{"ID": switchID})
	if err != nil {
		return nil, err
	}
	return values(lines, "ADDR"), nil
}

// CreateSwitch implements Host.
func (p *PowerShell) CreateSwitch(ctx context.Context, name, typ string) (Switch, error) {
	lines, err := p.run(ctx, scriptCreateSwitch,
		map[string]string{"NAME": name, "TYPE": typ})
	if err != nil {
		return Switch{}, err
	}
	sws, err := parseSwitches(lines)
	if err != nil {
		return Switch{}, err
	}
	if len(sws) != 1 {
		return Switch{}, fmt.Errorf("the script printed %d switches, expected 1", len(sws))
	}
	return sws[0], nil
}

// AddHostAddress implements Host.
func (p *PowerShell) AddHostAddress(
	ctx context.Context, switchID, address string, prefixLen int,
) error {
	_, err := p.run(ctx, scriptAddHostAddress, map[string]string{
		"ID": switchID, "ADDRESS": address, "PREFIXLEN": strconv.Itoa(prefixLen)})
	return err
}

// CreateNAT implements Host.
func (p *PowerShell) CreateNAT(ctx context.Context, name, prefix string) error {
	_, err := p.run(ctx, scriptCreateNAT, map[string]string{"NAME": name, "PREFIX": prefix})
	return err
}

// RemoveNAT implements Host.
func (p *PowerShell) RemoveNAT(ctx context.Context, name string) error {
	_, err := p.run(ctx, scriptRemoveNAT, map[string]string{"NAME": name})
	return err
}

// RemoveSwitch implements Host.
func (p *PowerShell) RemoveSwitch(ctx context.Context, id string) error {
	_, err := p.run(ctx, scriptRemoveSwitch, map[string]string{"ID": id})
	return err
}

// RemoveSwitchIfFree implements Host. A switch that is already gone prints
// no count, and nothing is attached to it.
func (p *PowerShell) RemoveSwitchIfFree(ctx context.Context, id string) (int, error) {
	lines, err := p.run(ctx, scriptRemoveSwitchIfFree, map[string]string{"ID": id})
	if err != nil {
		return 0, err
	}
	if len(values(lines, "ATTACHED")) == 0 {
		return 0, nil
	}
	return parseCount(lines, "ATTACHED")
}
