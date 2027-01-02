package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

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
// psTail ends it with the completion line, or the error's text as data
// after the step the script had named, if it named one.
const (
	psHead = `Microsoft.PowerShell.Core\Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$u = [System.Text.Encoding]::UTF8
$t = [char]9
$step = ''
try {
`
	psHostHead = psHead + `foreach ($m in 'Hyper-V', 'NetAdapter', 'NetNat', 'NetTCPIP') {
    Microsoft.PowerShell.Core\Import-Module -Name ($env:BWHVS_MODULES + '\' + $m)
}
`
	psTail = `'` + psDone + `'
} catch {
    if ($step -ne '') { 'STEP=' + $step }
    'ERROR=' + [System.Convert]::ToBase64String($u.GetBytes([string]$_.Exception.Message))
    exit 1
}
`
	// psSwitchLine prints the switch $s: its Id, its type and its name.
	psSwitchLine = `'SWITCH=' + [string]$s.Id + $t + [string]$s.SwitchType + $t + ` +
		`[System.Convert]::ToBase64String($u.GetBytes([string]$s.Name))`

	// psNATLines prints every NAT on the host: its name and its prefix.
	psNATLines = `foreach ($n in @(NetNat\Get-NetNat)) {
    'NAT=' + [System.Convert]::ToBase64String($u.GetBytes([string]$n.Name)) + $t + ` +
		`[System.Convert]::ToBase64String(` +
		`$u.GetBytes([string]$n.InternalIPInterfaceAddressPrefix))
}
`
	// psHostAdapters collects in $found the host's own network adapters on
	// the switch whose Id is $id: the switch's management vNIC, found by
	// the switch's Id, and the adapter with that vNIC's device Id.
	psHostAdapters = `$found = @()
foreach ($a in @(Hyper-V\Get-VMNetworkAdapter -ManagementOS)) {
    if ([string]$a.SwitchId -eq $id) {
        foreach ($n in @(NetAdapter\Get-NetAdapter -IncludeHidden)) {
            if ($n.DeviceID -eq $a.DeviceId) { $found += $n }
        }
    }
}
`
	// psFailed ends a try block around a removal: the removal's error is
	// printed as data and the script goes on to read the host again.
	psFailed = `} catch {
    'FAILED=' + [System.Convert]::ToBase64String($u.GetBytes([string]$_.Exception.Message))
}
`
	// psSwitchAfter prints the switch whose Id is BWHVS_ID when the host
	// still has it, from a new read of the host's switches.
	psSwitchAfter = `$step = '` + StepRead + `'
foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ([string]$s.Id -eq $env:BWHVS_ID) { ` + psSwitchLine + ` }
}
`
)

// The host scripts, one for each call of Host.
const (
	// One read of everything ensure_network judges. Every switch is
	// printed with how the host matched its name: to the build switch's
	// (BWHVS_BUILD), to the NAT's (BWHVS_NAT), or to neither. The count is
	// of the names of a build switch's form. The addresses are those of
	// the host's vNIC on each switch of the NAT's name, each printed with
	// that switch's Id.
	scriptReadNetwork = psHostHead + `$step = '` + StepSwitches + `'
$c = 0
$ids = @()
foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    $m = 'none'
    if ($s.Name -eq $env:BWHVS_BUILD) {
        $m = 'build'
    } elseif ($s.Name -eq $env:BWHVS_NAT) {
        $m = 'nat'
        $ids += [string]$s.Id
    }
    if ($s.Name -match '` + protocol.BuildSwitchPattern + `') { $c++ }
    ` + psSwitchLine + ` + $t + $m
}
'COUNT=' + $c
$step = '` + StepNATs + `'
` + psNATLines + `$step = '` + StepAddresses + `'
foreach ($id in $ids) {
` + psHostAdapters + `foreach ($n in $found) {
    foreach ($ip in @(NetTCPIP\Get-NetIPAddress -InterfaceIndex $n.ifIndex ` +
		`-AddressFamily IPv4 -ErrorAction SilentlyContinue)) {
        'ADDR=' + $id + $t + [string]$ip.IPAddress
    }
}
}
` + psTail

	scriptSwitchesNamed = psHostHead + `foreach ($s in @(Hyper-V\Get-VMSwitch)) {
    if ($s.Name -eq $env:BWHVS_NAME) { ` + psSwitchLine + ` }
}
` + psTail

	scriptNATs = psHostHead + psNATLines + psTail

	scriptCreateSwitch = psHostHead +
		`$s = Hyper-V\New-VMSwitch -Name $env:BWHVS_NAME -SwitchType $env:BWHVS_TYPE
` + psSwitchLine + `
` + psTail

	scriptAddHostAddress = psHostHead + `$id = $env:BWHVS_ID
` + psHostAdapters + `if ($found.Count -ne 1) {
    throw ('the switch has ' + $found.Count + ' host network adapters, expected 1')
}
$null = NetTCPIP\New-NetIPAddress -InterfaceIndex $found[0].ifIndex ` +
		`-IPAddress $env:BWHVS_ADDRESS -PrefixLength ([int]$env:BWHVS_PREFIXLEN)
` + psTail

	scriptCreateNAT = psHostHead + `$null = NetNat\New-NetNat -Name $env:BWHVS_NAME ` +
		`-InternalIPInterfaceAddressPrefix $env:BWHVS_PREFIX
` + psTail

	// The NAT is removed and the host's NATs are read again in this one
	// script.
	scriptRemoveNAT = psHostHead + `try {
    NetNat\Remove-NetNat -Name $env:BWHVS_NAME -Confirm:$false
` + psFailed + `$step = '` + StepRead + `'
` + psNATLines + psTail

	// The switch is removed and the host's switches are read again in this
	// one script.
	scriptRemoveSwitch = psHostHead + `try {
    foreach ($s in @(Hyper-V\Get-VMSwitch)) {
        if ([string]$s.Id -eq $env:BWHVS_ID) { Hyper-V\Remove-VMSwitch -VMSwitch $s -Force }
    }
` + psFailed + psSwitchAfter + psTail

	// The adapters of every VM, in any state, are counted, and for a count
	// of zero the switch is removed and the host's switches are read again,
	// in this one script. For any other count nothing is removed and the
	// script ends with the count.
	scriptRemoveSwitchIfFree = psHostHead + `$free = $true
try {
    foreach ($s in @(Hyper-V\Get-VMSwitch)) {
        if ([string]$s.Id -eq $env:BWHVS_ID) {
            $c = 0
            foreach ($a in @(Hyper-V\Get-VMNetworkAdapter -All)) {
                if ([string]$a.SwitchId -eq $env:BWHVS_ID) { $c++ }
            }
            'ATTACHED=' + $c
            if ($c -eq 0) { Hyper-V\Remove-VMSwitch -VMSwitch $s -Force } else { $free = $false }
        }
    }
` + psFailed + `if ($free) {
` + psSwitchAfter + `}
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

// What is wrong with a script's output.
var (
	errStep        = errors.New("the script printed a step that is not one")
	errLine        = errors.New("the script printed a line that is not one of its own")
	errSwitchLine  = errors.New("the script printed a switch it could not describe")
	errOtherSwitch = errors.New("the script printed a switch that was not asked for")
)

// stepName is the form of a step a script names before its error.
var stepName = regexp.MustCompile(`^[a-z]{1,16}$`)

// output starts script with vars and returns the lines it printed before
// its completion line. A script that ended without that line failed: with
// the error it printed, which names the script's step when the script
// printed one, or else with what start returned. A failed script's lines
// are returned with its error.
func (p *PowerShell) output(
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
	for i, line := range lines {
		text, ok := strings.CutPrefix(line, "ERROR=")
		if !ok {
			continue
		}
		failure := errors.New(decode(text))
		if i > 0 {
			if step, ok := strings.CutPrefix(lines[i-1], "STEP="); ok {
				if !stepName.MatchString(step) {
					return nil, errStep
				}
				return lines[:i-1], &StepError{Step: step, Err: failure}
			}
		}
		return lines[:i], failure
	}
	if err != nil {
		return lines, err
	}
	if len(lines) == 0 || lines[len(lines)-1] != psDone {
		return lines, errors.New("the script stopped before its end")
	}
	return lines[:len(lines)-1], nil
}

// run is output for a call that uses nothing of a failed script.
func (p *PowerShell) run(
	ctx context.Context, script string, vars map[string]string,
) ([]string, error) {
	lines, err := p.output(ctx, script, vars)
	if err != nil {
		return nil, err
	}
	return lines, nil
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

// keyed sorts lines by their keys, each line being a key, "=" and a value.
// A line that is not of that form, or whose key is not one of keys, is an
// error: a script's output is used only when every line of it is one the
// script is written to print.
func keyed(lines []string, keys ...string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if !ok || !slices.Contains(keys, key) {
			return nil, errLine
		}
		out[key] = append(out[key], value)
	}
	return out, nil
}

// text reads one string a script printed in base64, strictly.
func text(field string) (string, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(field)
	if err != nil || !utf8.Valid(raw) {
		return "", errors.New("the script printed text that could not be read")
	}
	return string(raw), nil
}

// switchType is the form of the host's word for a switch's type.
var switchType = regexp.MustCompile(`^[A-Za-z]{1,32}$`)

// strictSwitch reads a switch a script printed as fields: an Id that is a
// GUID, a type that is one word, and a name.
func strictSwitch(fields []string) (Switch, error) {
	if len(fields) != 3 || !protocol.ValidSwitchID(fields[0]) ||
		!switchType.MatchString(fields[1]) {
		return Switch{}, errSwitchLine
	}
	name, err := text(fields[2])
	if err != nil {
		return Switch{}, err
	}
	return Switch{ID: fields[0], Type: fields[1], Name: name}, nil
}

// strictNATs reads the NATs a script printed.
func strictNATs(vals []string) ([]NAT, error) {
	var out []NAT
	for _, v := range vals {
		f := strings.Split(v, "\t")
		if len(f) != 2 {
			return nil, errors.New("the script printed a NAT it could not describe")
		}
		name, err := text(f[0])
		if err != nil {
			return nil, err
		}
		prefix, err := text(f[1])
		if err != nil {
			return nil, err
		}
		out = append(out, NAT{Name: name, Prefix: prefix})
	}
	return out, nil
}

// switchesAfter reads the switches a removing script printed from its read
// after the removal: each must be the switch with the Id that was asked.
func switchesAfter(vals []string, id string) ([]Switch, error) {
	var out []Switch
	for _, v := range vals {
		sw, err := strictSwitch(strings.Split(v, "\t"))
		if err != nil {
			return nil, err
		}
		if sw.ID != id {
			return nil, errOtherSwitch
		}
		out = append(out, sw)
	}
	return out, nil
}

// removalFailed is the error a removing script printed for its removal,
// nil when it printed none.
func removalFailed(vals []string) (error, error) {
	switch len(vals) {
	case 0:
		return nil, nil
	case 1:
		msg, err := text(vals[0])
		if err != nil {
			return nil, err
		}
		return errors.New(msg), nil
	}
	return nil, errors.New("the script printed more than one failure")
}

// parseReading reads what scriptReadNetwork printed. Every line must be
// one of its four kinds and well formed, exactly one count is printed, and
// an address is taken only for a switch the same output matched to the
// NAT's name.
func parseReading(lines []string) (Reading, error) {
	by, err := keyed(lines, "SWITCH", "COUNT", "NAT", "ADDR")
	if err != nil {
		return Reading{}, err
	}
	reading := Reading{Addresses: map[string][]string{}}
	if err := reading.switches(by["SWITCH"]); err != nil {
		return Reading{}, err
	}
	if n := len(by["COUNT"]); n != 1 {
		return Reading{}, fmt.Errorf("the script printed %d counts, expected 1", n)
	}
	if reading.BuildSwitches, err = count(by["COUNT"][0]); err != nil {
		return Reading{}, err
	}
	if reading.NATs, err = strictNATs(by["NAT"]); err != nil {
		return Reading{}, err
	}
	if err := reading.addresses(by["ADDR"]); err != nil {
		return Reading{}, err
	}
	return reading, nil
}

// switches reads the switches of a read: each once, with the name the
// host matched it to, if any.
func (reading *Reading) switches(vals []string) error {
	seen := map[string]bool{}
	for _, v := range vals {
		f := strings.Split(v, "\t")
		if len(f) != 4 {
			return errSwitchLine
		}
		sw, err := strictSwitch(f[:3])
		if err != nil {
			return err
		}
		if seen[sw.ID] {
			return errors.New("the script printed one switch Id twice")
		}
		seen[sw.ID] = true
		reading.Switches = append(reading.Switches, sw)
		switch f[3] {
		case "none":
		case "build":
			reading.Build = append(reading.Build, sw)
		case "nat":
			reading.NAT = append(reading.NAT, sw)
			reading.Addresses[sw.ID] = nil
		default:
			return errSwitchLine
		}
	}
	return nil
}

// addresses reads the addresses of a read: each is an address, under the
// Id of a switch the read matched to the NAT's name.
func (reading *Reading) addresses(vals []string) error {
	for _, v := range vals {
		id, addr, ok := strings.Cut(v, "\t")
		if _, known := reading.Addresses[id]; !ok || !known {
			return errors.New("the script printed an address of no switch of the NAT")
		}
		if _, err := netip.ParseAddr(addr); err != nil {
			return errors.New("the script printed an address that is not one")
		}
		reading.Addresses[id] = append(reading.Addresses[id], addr)
	}
	return nil
}

// digits is the form of a count: no sign, no space, at most nine digits.
var digits = regexp.MustCompile(`^[0-9]{1,9}$`)

func count(v string) (int, error) {
	if !digits.MatchString(v) {
		return 0, errors.New("the script printed a count that is not a number")
	}
	return strconv.Atoi(v)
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

// ReadNetwork implements Host.
func (p *PowerShell) ReadNetwork(ctx context.Context, build, nat string) (Reading, error) {
	lines, err := p.run(ctx, scriptReadNetwork, map[string]string{"BUILD": build, "NAT": nat})
	if err != nil {
		return Reading{}, err
	}
	return parseReading(lines)
}

// SwitchesNamed implements Host.
func (p *PowerShell) SwitchesNamed(ctx context.Context, name string) ([]Switch, error) {
	lines, err := p.run(ctx, scriptSwitchesNamed, map[string]string{"NAME": name})
	if err != nil {
		return nil, err
	}
	return parseSwitches(lines)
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
func (p *PowerShell) RemoveNAT(ctx context.Context, name string) ([]NAT, error) {
	lines, err := p.run(ctx, scriptRemoveNAT, map[string]string{"NAME": name})
	if err != nil {
		return nil, err
	}
	by, err := keyed(lines, "FAILED", "NAT")
	if err != nil {
		return nil, err
	}
	if _, err := removalFailed(by["FAILED"]); err != nil {
		return nil, err
	}
	return strictNATs(by["NAT"])
}

// RemoveSwitch implements Host.
func (p *PowerShell) RemoveSwitch(ctx context.Context, id string) ([]Switch, error) {
	lines, err := p.run(ctx, scriptRemoveSwitch, map[string]string{"ID": id})
	if err != nil {
		return nil, err
	}
	by, err := keyed(lines, "FAILED", "SWITCH")
	if err != nil {
		return nil, err
	}
	if _, err := removalFailed(by["FAILED"]); err != nil {
		return nil, err
	}
	return switchesAfter(by["SWITCH"], id)
}

// RemoveSwitchIfFree implements Host. A switch that is already gone prints
// no count, and nothing is attached to it. When the script failed after
// its count or after its removal failed, the count and the removal's error
// are returned beside the script's.
func (p *PowerShell) RemoveSwitchIfFree(ctx context.Context, id string) (Removal, error) {
	lines, scriptErr := p.output(ctx, scriptRemoveSwitchIfFree, map[string]string{"ID": id})
	if ctx.Err() != nil {
		return Removal{}, ctx.Err()
	}
	by, err := keyed(lines, "ATTACHED", "FAILED", "SWITCH")
	if err != nil {
		return Removal{}, errors.Join(scriptErr, err)
	}
	var removal Removal
	if removal.Failed, err = removalFailed(by["FAILED"]); err != nil {
		return Removal{}, errors.Join(scriptErr, err)
	}
	switch len(by["ATTACHED"]) {
	case 0:
	case 1:
		if removal.Attached, err = count(by["ATTACHED"][0]); err != nil {
			return Removal{}, errors.Join(scriptErr, err)
		}
	default:
		return Removal{}, errors.Join(scriptErr,
			errors.New("the script printed more than one count"))
	}
	if scriptErr != nil {
		return removal, scriptErr
	}
	if removal.After, err = switchesAfter(by["SWITCH"], id); err != nil {
		return Removal{}, err
	}
	return removal, nil
}
