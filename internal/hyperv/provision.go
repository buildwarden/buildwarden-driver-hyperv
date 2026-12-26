package hyperv

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// relayVMPrefix and buildVMPrefix name a build's two VMs, warden-relay-<id>
// and warden-build-<id>.
const (
	relayVMPrefix = "warden-relay-"
	buildVMPrefix = "warden-build-"
)

// Provisioner is every Hyper-V operation on a VM or a disk that the driver
// makes. All of them are within what a member of Hyper-V Administrators may
// do. It makes and removes no switch and no NAT: a build's switch is the
// network service's. Tests replace it with an in-memory host.
type Provisioner interface {
	// CreateRelayVM creates the relay VM, connects its two adapters to the
	// switches with the given Ids, reads each adapter's switch Id back,
	// records its Notes and starts it, in one start.
	CreateRelayVM(ctx context.Context, spec RelayVMSpec) error
	// CreateVM creates a VM with no network.
	CreateVM(ctx context.Context, spec VMSpec) error
	// HostChannels reads back a VM's integration services that are on and
	// its COM ports that are wired to a host path.
	HostChannels(ctx context.Context, name string) (HostChannels, error)
	// DiskChain is a disk and each parent of it, in the order Hyper-V
	// opens them: the disk first.
	DiskChain(ctx context.Context, disk string) ([]string, error)
	// StartOnSegment connects the build VM's one adapter to the build
	// switch, found by Id, and starts the VM, only when that Id is exactly
	// one Private switch and, once connected, the switch's adapters are
	// exactly the relay VM's and the build VM's, one each.
	StartOnSegment(ctx context.Context, buildVM, relayVM, switchID string) error
	StartVM(ctx context.Context, name string) error
	// RemoveVM turns a VM off and removes it; a VM that is not there is
	// removed already.
	RemoveVM(ctx context.Context, name string) error
	// StopVM turns a VM off without removing it.
	StopVM(ctx context.Context, name string) error
	CreateDiffDisk(ctx context.Context, overlay, base string) error
	// VMState is the VM's state, "" when there is no such VM.
	VMState(ctx context.Context, name string) (string, error)
	// GuestKVP reads the key-value items the guest publishes.
	GuestKVP(ctx context.Context, name string) (map[string]string, error)
	// DisksInUse is every disk a VM on the host has attached, with the
	// parents of each.
	DisksInUse(ctx context.Context) ([]string, error)
	// ListVMs names the VMs whose names start with prefix.
	ListVMs(ctx context.Context, prefix string) ([]string, error)
	// RelayNotes is every relay VM's Notes, by VM name.
	RelayNotes(ctx context.Context) (map[string]string, error)
}

// VMSpec describes a build VM or a prepare VM.
type VMSpec struct {
	Name       string
	Generation int
	MemoryMB   int
	CPUs       int
	// VHDXPath is the VM's disk, a differencing overlay.
	VHDXPath string
	// SeedISO and SeedVHDX are the seed media, either or both.
	SeedISO  string
	SeedVHDX string
	// NoIntegrationServices disables every integration service Hyper-V
	// lists for the VM: a build VM's, whose guest uses none of them.
	NoIntegrationServices bool
	// Adapter keeps the one adapter New-VM adds, not connected, for
	// StartOnSegment; without it the VM has no adapter at all.
	Adapter bool
}

// RelayVMSpec describes a build's relay VM.
type RelayVMSpec struct {
	Name string
	// MemoryMiB and CPUs are the VM's size, both required: the caller has
	// them from relayChoice.size.
	MemoryMiB int
	CPUs      int
	// BootVHDX is the relay release's disk, the read-only parent of
	// OverlayVHDX.
	BootVHDX    string
	OverlayVHDX string
	// BuildSwitchID and NATSwitchID are the Ids the service read back: the
	// first adapter (eth0 in the guest) is the build link, the second
	// (eth1) the relay's upstream.
	BuildSwitchID string
	NATSwitchID   string
	COMPipePath   string
	SeedISO       string
	// Notes record the relay's address and build switch for other builds'
	// allocations.
	Notes string
}

// psProvisioner is the Provisioner over PowerShell.
type psProvisioner struct{ ps psRunner }

// ps1 runs a script that must print psDone last, with the default limit.
func (p psProvisioner) ps1(ctx context.Context, step, script string,
	values psValues) (string, error) {
	out, err := p.ps.done(ctx, step, psLimit, script, values)
	if err != nil {
		return out, fmt.Errorf("%s: %w", step, err)
	}
	return out, nil
}

// psStop makes every error of a script end it, so a start that could not
// read or change the host exits with that error and is never read as a
// host with nothing on it.
const psStop = "$ErrorActionPreference = 'Stop'\n"

// vmsNamed is the expression for every VM of exactly one name, the name
// read with the expression ref. It lists the host's VMs and filters them:
// Get-VM -Name fails for a name that is not there, which would make "no
// such VM" and "the host could not be read" one answer. Under psStop a
// failed listing ends the script, and an empty result is a VM that is not
// there.
func vmsNamed(ref string) string {
	return "@(Get-VM | Where-Object Name -eq " + ref + ")"
}

// timeSyncService ends the Id of a VM's Time Synchronization integration
// service. The service is found by it, since its name is in the host's
// language.
const timeSyncService = "2497F4DE-E9FA-4204-80E4-4B75C46419C0"

// relayVMScript is the relay VM's one start. The VM boots a differencing
// overlay off the relay release's disk with Secure Boot off, since the disk's
// UKI carries no Microsoft signature. Its two adapters are connected by
// switch Id, never by name, and each adapter's switch Id is read back
// before the VM starts: a mismatch stops the script. So does a Time
// Synchronization service that does not read back on: the relay judges
// certificates by the clock it sets (HYPERVVM-10).
func relayVMScript(spec RelayVMSpec) (string, psValues, error) {
	switch {
	case spec.Name == "" || spec.BootVHDX == "" || spec.OverlayVHDX == "" ||
		spec.COMPipePath == "" || spec.SeedISO == "" || spec.Notes == "":
		return "", nil, fmt.Errorf("relay VM %q: an empty field in its description",
			spec.Name)
	case spec.MemoryMiB < 1 || spec.CPUs < 1:
		return "", nil, fmt.Errorf("relay VM %q: no size in its description", spec.Name)
	case !protocol.ValidSwitchID(spec.BuildSwitchID) ||
		!protocol.ValidSwitchID(spec.NATSwitchID):
		return "", nil, fmt.Errorf("relay VM %q: a switch Id that is not one", spec.Name)
	}
	var v psValues
	var b strings.Builder
	b.WriteString(psStop)
	fmt.Fprintf(&b, "$name = %s\n$overlay = %s\n", v.add(spec.Name), v.add(spec.OverlayVHDX))
	fmt.Fprintf(&b, "$build = @(Get-VMSwitch -Id '%s')\n", spec.BuildSwitchID)
	fmt.Fprintf(&b, "$nat = @(Get-VMSwitch -Id '%s')\n", spec.NATSwitchID)
	b.WriteString("if ($build.Count -ne 1 -or $nat.Count -ne 1) " +
		"{ throw 'a switch the service named is not on the host' }\n")
	fmt.Fprintf(&b, "New-VHD -Path $overlay -ParentPath %s -Differencing | Out-Null\n",
		v.add(spec.BootVHDX))
	fmt.Fprintf(&b, "New-VM -Name $name -Generation 2 -MemoryStartupBytes %dMB "+
		"-VHDPath $overlay | Out-Null\n", spec.MemoryMiB)
	b.WriteString("Set-VM -Name $name -AutomaticCheckpointsEnabled $false " +
		"-CheckpointType Disabled\n")
	fmt.Fprintf(&b, "Set-VMProcessor -VMName $name -Count %d\n", spec.CPUs)
	// The adapter New-VM added is the build link; the second is the upstream.
	b.WriteString("$first = @(Get-VMNetworkAdapter -VMName $name)[0]\n")
	b.WriteString("Connect-VMNetworkAdapter -VMNetworkAdapter $first -VMSwitch $build[0]\n")
	b.WriteString("$second = Add-VMNetworkAdapter -VMName $name -Passthru\n")
	b.WriteString("Connect-VMNetworkAdapter -VMNetworkAdapter $second -VMSwitch $nat[0]\n")
	b.WriteString("$read = @(Get-VMNetworkAdapter -VMName $name | " +
		"ForEach-Object { ([string]$_.SwitchId).ToLower() })\n")
	fmt.Fprintf(&b, "if ($read.Count -ne 2 -or $read[0] -ne '%s' -or $read[1] -ne '%s') "+
		"{ throw \"the relay VM's adapters read back on $($read -join ', ')\" }\n",
		spec.BuildSwitchID, spec.NATSwitchID)
	b.WriteString("$drive = Get-VMHardDiskDrive -VMName $name\n")
	b.WriteString("Set-VMFirmware -VMName $name -EnableSecureBoot Off " +
		"-FirstBootDevice $drive\n")
	fmt.Fprintf(&b, "Set-VMComPort -VMName $name -Number 1 -Path %s\n",
		v.add(spec.COMPipePath))
	fmt.Fprintf(&b, "Add-VMDvdDrive -VMName $name -Path %s\n", v.add(spec.SeedISO))
	fmt.Fprintf(&b, "Set-VM -Name $name -Notes %s\n", v.add(spec.Notes))
	fmt.Fprintf(&b, "function Read-TimeSync { @(Get-VMIntegrationService -VMName $name | "+
		"Where-Object { $_.Id -like '*\\%s' }) }\n", timeSyncService)
	b.WriteString("Read-TimeSync | Enable-VMIntegrationService\n")
	b.WriteString("$sync = @(Read-TimeSync)\n")
	b.WriteString("if ($sync.Count -ne 1 -or -not $sync[0].Enabled) " +
		"{ throw \"the relay VM's Time Synchronization service is not on\" }\n")
	b.WriteString("Start-VM -Name $name\n")
	fmt.Fprintf(&b, "'%s'\n", psDone)
	return b.String(), v, nil
}

func (p psProvisioner) CreateRelayVM(ctx context.Context, spec RelayVMSpec) error {
	script, values, err := relayVMScript(spec)
	if err != nil {
		return err
	}
	_, err = p.ps1(ctx, "creating and starting the relay VM "+spec.Name, script, values)
	return err
}

// vmScript creates a VM with its disk and seed media, with automatic
// checkpoints off (a checkpoint would add a layer on the overlay). It wires
// no COM port to the host.
func vmScript(spec VMSpec) (string, psValues, error) {
	if spec.Name == "" || spec.VHDXPath == "" {
		return "", nil, fmt.Errorf("VM %q: an empty field in its description", spec.Name)
	}
	gen, mem, cpus := spec.Generation, spec.MemoryMB, spec.CPUs
	if gen == 0 {
		gen = 2
	}
	if mem == 0 {
		mem = 2048
	}
	if cpus == 0 {
		cpus = 2
	}
	var v psValues
	var b strings.Builder
	b.WriteString(psStop)
	fmt.Fprintf(&b, "$name = %s\n", v.add(spec.Name))
	fmt.Fprintf(&b, "New-VM -Name $name -Generation %d -MemoryStartupBytes %dMB "+
		"-VHDPath %s | Out-Null\n", gen, mem, v.add(spec.VHDXPath))
	if !spec.Adapter {
		b.WriteString("Get-VMNetworkAdapter -VMName $name | Remove-VMNetworkAdapter\n")
	}
	b.WriteString("Set-VM -Name $name -AutomaticCheckpointsEnabled $false " +
		"-CheckpointType Disabled\n")
	fmt.Fprintf(&b, "Set-VMProcessor -VMName $name -Count %d\n", cpus)
	if spec.SeedVHDX != "" {
		fmt.Fprintf(&b, "Add-VMHardDiskDrive -VMName $name -Path %s\n",
			v.add(spec.SeedVHDX))
	}
	if spec.SeedISO != "" {
		fmt.Fprintf(&b, "Add-VMDvdDrive -VMName $name -Path %s\n", v.add(spec.SeedISO))
	}
	if spec.NoIntegrationServices {
		b.WriteString("Get-VMIntegrationService -VMName $name | " +
			"Disable-VMIntegrationService\n")
	}
	if gen == 2 {
		b.WriteString("Set-VMFirmware -VMName $name -SecureBootTemplate " +
			"'MicrosoftWindows'\n")
	}
	fmt.Fprintf(&b, "'%s'\n", psDone)
	return b.String(), v, nil
}

func (p psProvisioner) CreateVM(ctx context.Context, spec VMSpec) error {
	script, values, err := vmScript(spec)
	if err != nil {
		return err
	}
	_, err = p.ps1(ctx, "creating the VM "+spec.Name, script, values)
	return err
}

// HostChannels is what a VM has of the host beyond its network: the
// integration services that are on and the COM ports wired to a host path,
// each by name.
type HostChannels struct {
	Services []string
	COMPorts []string
}

// hostChannelsScript prints every integration service of the VM with
// whether it is on, and every COM port with its host path.
func hostChannelsScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+`$name = %s
Get-VMIntegrationService -VMName $name | ForEach-Object { "SERVICE=$($_.Name)|$($_.Enabled)" }
Get-VMComPort -VMName $name | ForEach-Object { "COM=$($_.Name)|$($_.Path)" }
'%s'
`, v.add(name), psDone)
	return script, v
}

// parseHostChannels reads hostChannelsScript's lines.
func parseHostChannels(out string) HostChannels {
	var h HostChannels
	for _, kv := range keyValues(out) {
		name, value, _ := strings.Cut(kv[1], "|")
		switch {
		case kv[0] == "SERVICE" && strings.EqualFold(strings.TrimSpace(value), "True"):
			h.Services = append(h.Services, name)
		case kv[0] == "COM" && strings.TrimSpace(value) != "":
			h.COMPorts = append(h.COMPorts, name+" -> "+strings.TrimSpace(value))
		}
	}
	return h
}

func (p psProvisioner) HostChannels(ctx context.Context, name string) (HostChannels,
	error) {
	script, values := hostChannelsScript(name)
	out, err := p.ps1(ctx, "reading the host channels of the VM "+name, script, values)
	if err != nil {
		return HostChannels{}, err
	}
	return parseHostChannels(out), nil
}

// diskChainLimit bounds a chain's read: Hyper-V nests no deeper in practice,
// and a loop of parents would never end.
const diskChainLimit = 64

// diskChainScript prints the disk and each parent of it, as Get-VHD reads
// them, one DISK line each. A disk that cannot be read ends the script.
func diskChainScript(disk string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+`$p = %s
$n = 0
while ($p) {
    "DISK=$p"
    $n++
    if ($n -gt %d) { throw "the chain is deeper than %d disks" }
    $p = (Get-VHD -Path $p).ParentPath
}
'%s'
`, v.add(disk), diskChainLimit, diskChainLimit, psDone)
	return script, v
}

func (p psProvisioner) DiskChain(ctx context.Context, disk string) ([]string, error) {
	script, values := diskChainScript(disk)
	out, err := p.ps1(ctx, "reading the chain of "+disk, script, values)
	if err != nil {
		return nil, err
	}
	var chain []string
	for _, kv := range keyValues(out) {
		if kv[0] == "DISK" {
			chain = append(chain, kv[1])
		}
	}
	return chain, nil
}

// segmentScript is the build VM's attach, read and start. It prints what it
// read, and starts the VM only when the segment is the build's own: one
// Private switch of that Id, holding the two VMs once each.
func segmentScript(buildVM, relayVM, switchID string) (string, psValues, error) {
	if !protocol.ValidSwitchID(switchID) {
		return "", nil, fmt.Errorf("build VM %q: a switch Id that is not one", buildVM)
	}
	var v psValues
	script := fmt.Sprintf(psStop+`$buildVM = %[1]s
$relayVM = %[2]s
$sw = @(Get-VMSwitch -Id '%[3]s' -ErrorAction SilentlyContinue)
"SWITCHES=$($sw.Count)"
if ($sw.Count -eq 1) {
    "TYPE=$($sw[0].SwitchType)"
    if ([string]$sw[0].SwitchType -eq 'Private') {
        Connect-VMNetworkAdapter -VMName $buildVM -VMSwitch $sw[0]
        $on = @(Get-VMNetworkAdapter -All |
            Where-Object { ([string]$_.SwitchId).ToLower() -eq '%[3]s' } |
            ForEach-Object { $_.VMName })
        $on | ForEach-Object { "ADAPTER=$_" }
        $want = @($buildVM, $relayVM) | Sort-Object
        if (-not (Compare-Object @($on | Sort-Object) $want) -and $on.Count -eq 2) {
            Start-VM -Name $buildVM
            'STARTED=1'
        }
    }
}
'%[4]s'
`, v.add(buildVM), v.add(relayVM), switchID, psDone)
	return script, v, nil
}

// segmentVerdict reads segmentScript's lines: nil only for a started VM on
// a segment that is the build's own.
func segmentVerdict(out, buildVM, relayVM string) error {
	var switches, typ string
	var adapters []string
	started := false
	for _, kv := range keyValues(out) {
		switch kv[0] {
		case "SWITCHES":
			switches = kv[1]
		case "TYPE":
			typ = kv[1]
		case "ADAPTER":
			adapters = append(adapters, kv[1])
		case "STARTED":
			started = kv[1] == "1"
		}
	}
	sw := protocol.BuildSwitch(strings.TrimPrefix(buildVM, buildVMPrefix))
	switch {
	case switches != "1":
		return fmt.Errorf("the build's switch %s is no longer on the host under the Id "+
			"the service gave (found %s); the build VM was not started", sw, switches)
	case typ != "Private":
		return fmt.Errorf("the build's switch %s is %s, not Private; the build VM was "+
			"not started", sw, typ)
	}
	want := map[string]int{buildVM: 1, relayVM: 1}
	for _, a := range adapters {
		want[a]--
	}
	if len(adapters) != 2 || want[buildVM] != 0 || want[relayVM] != 0 || !started {
		return fmt.Errorf("the build's switch %s must hold exactly %s and %s; it holds: "+
			"%s; the build VM was not started", sw, relayVM, buildVM,
			joinOrNone(adapters))
	}
	return nil
}

func joinOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func (p psProvisioner) StartOnSegment(ctx context.Context, buildVM, relayVM,
	switchID string) error {
	script, values, err := segmentScript(buildVM, relayVM, switchID)
	if err != nil {
		return err
	}
	out, err := p.ps1(ctx, "attaching and starting the build VM "+buildVM, script, values)
	if err != nil {
		return err
	}
	return segmentVerdict(out, buildVM, relayVM)
}

func startVMScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+"Start-VM -Name %s\n'%s'\n", v.add(name), psDone)
	return script, v
}

func (p psProvisioner) StartVM(ctx context.Context, name string) error {
	script, values := startVMScript(name)
	_, err := p.ps1(ctx, "starting the VM "+name, script, values)
	return err
}

// removeVMScript turns off and removes every VM of the name. A VM that is
// not there is removed already; a host that cannot be read is an error.
func removeVMScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+`foreach ($vm in %s) {
    Stop-VM -VM $vm -Force -TurnOff -ErrorAction SilentlyContinue
    Remove-VM -VM $vm -Force
}
'%s'
`, vmsNamed(v.add(name)), psDone)
	return script, v
}

func (p psProvisioner) RemoveVM(ctx context.Context, name string) error {
	script, values := removeVMScript(name)
	_, err := p.ps1(ctx, "removing the VM "+name, script, values)
	return err
}

func diffDiskScript(overlay, base string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+"New-VHD -Path %s -ParentPath %s -Differencing | Out-Null\n"+
		"'%s'\n", v.add(overlay), v.add(base), psDone)
	return script, v
}

func (p psProvisioner) CreateDiffDisk(ctx context.Context, overlay, base string) error {
	script, values := diffDiskScript(overlay, base)
	_, err := p.ps1(ctx, "creating the overlay "+overlay, script, values)
	return err
}

// vmStateScript prints the state of the VM of the name on a STATE line,
// with nothing after the "=" when there is no such VM.
func vmStateScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+`$vm = %s
if ($vm.Count -gt 0) { "STATE=$($vm[0].State)" } else { 'STATE=' }
'%s'
`, vmsNamed(v.add(name)), psDone)
	return script, v
}

// vmStateOf reads vmStateScript's output. Output with no STATE line is not
// a VM that is gone: it is a read that cannot be used.
func vmStateOf(out string) (string, error) {
	for _, kv := range keyValues(out) {
		if kv[0] == "STATE" {
			return kv[1], nil
		}
	}
	return "", fmt.Errorf("the read printed no state: %s", psTail(out))
}

func (p psProvisioner) VMState(ctx context.Context, name string) (string, error) {
	script, values := vmStateScript(name)
	out, err := p.ps.done(ctx, "reading the state of the VM "+name, psLimit, script,
		values)
	if err != nil {
		return "", fmt.Errorf("the state of the VM %s: %w", name, err)
	}
	state, err := vmStateOf(out)
	if err != nil {
		return "", fmt.Errorf("the state of the VM %s: %w", name, err)
	}
	return state, nil
}

// guestWait bounds a read of a guest's key-value items when the caller has
// no deadline of its own.
const guestWait = psLimit

func guestKVPScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(`
$cs = Get-CimInstance -Namespace root\virtualization\v2 -ClassName Msvm_ComputerSystem |
  Where-Object ElementName -eq %s
if (-not $cs) { return }
$kvp = Get-CimAssociatedInstance -InputObject $cs -ResultClassName Msvm_KvpExchangeComponent
foreach ($item in $kvp.GuestExchangeItems) {
  $x = [xml]$item
  $n = ($x.INSTANCE.PROPERTY | Where-Object NAME -eq 'Name').VALUE
  $d = ($x.INSTANCE.PROPERTY | Where-Object NAME -eq 'Data').VALUE
  "$n=$d"
}`, v.add(name))
	return script, v
}

func (p psProvisioner) GuestKVP(ctx context.Context, name string) (map[string]string,
	error) {
	limit := guestWait
	if deadline, ok := ctx.Deadline(); ok {
		limit = time.Until(deadline)
	}
	script, values := guestKVPScript(name)
	out, err := p.ps(ctx, "reading what the guest of "+name+" published", limit, script,
		values)
	if err != nil {
		return nil, fmt.Errorf("the guest's items of the VM %s: %w", name, err)
	}
	return parseKVPLines(out), nil
}

// diskUsersScript prints every disk a VM of the host has attached, and each
// parent of it, with the VM's name. A VM listing or a drive listing that
// fails ends the script. A parent that cannot be read ends that disk's
// chain: a disk whose file is gone has no parent to name.
const diskUsersScript = psStop + `foreach ($vm in @(Get-VM)) {
  foreach ($d in @(Get-VMHardDiskDrive -VM $vm)) {
    $p = $d.Path
    while ($p) {
      "DISK=$($vm.Name)|$p"
      $p = (Get-VHD -Path $p -ErrorAction SilentlyContinue).ParentPath
    }
  }
}
'` + psDone + `'
`

// diskUser is one line of diskUsersScript.
type diskUser struct{ VM, Disk string }

// diskUsers runs diskUsersScript.
func diskUsers(ctx context.Context, ps psRunner) ([]diskUser, error) {
	out, err := ps.done(ctx, "reading the disks the host's VMs use", psLimit,
		diskUsersScript, nil)
	if err != nil {
		return nil, err
	}
	var users []diskUser
	for _, kv := range keyValues(out) {
		if vm, disk, ok := strings.Cut(kv[1], "|"); kv[0] == "DISK" && ok {
			users = append(users, diskUser{VM: vm, Disk: disk})
		}
	}
	return users, nil
}

func (p psProvisioner) DisksInUse(ctx context.Context) ([]string, error) {
	users, err := diskUsers(ctx, p.ps)
	if err != nil {
		return nil, fmt.Errorf("reading the disks the host's VMs use: %w", err)
	}
	disks := make([]string, len(users))
	for i, u := range users {
		disks[i] = u.Disk
	}
	return disks, nil
}

// listVMsScript names the VMs whose names start with prefix. A listing
// that fails ends the script: it is never a host with no such VM.
func listVMsScript(prefix string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+"$prefix = %s\n"+
		"Get-VM | Where-Object { $_.Name.StartsWith($prefix, "+
		"[System.StringComparison]::OrdinalIgnoreCase) } | ForEach-Object { $_.Name }\n"+
		"'%s'\n", v.add(prefix), psDone)
	return script, v
}

func (p psProvisioner) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	script, values := listVMsScript(prefix)
	out, err := p.ps1(ctx, "listing the VMs named "+prefix+"*", script, values)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(strings.TrimSuffix(strings.TrimSpace(out), psDone)), nil
}

// relayNotesScript prints every relay VM's name and Notes; like
// listVMsScript, it ends on a listing that fails.
func relayNotesScript() string {
	return fmt.Sprintf(psStop+"Get-VM | Where-Object { $_.Name.StartsWith('%s', "+
		"[System.StringComparison]::OrdinalIgnoreCase) } | "+
		"ForEach-Object { $_.Name + \"`t\" + ($_.Notes -replace '[\\r\\n]+', ' ') }\n"+
		"'%s'\n", relayVMPrefix, psDone)
}

func (p psProvisioner) RelayNotes(ctx context.Context) (map[string]string, error) {
	out, err := p.ps1(ctx, "reading the relay VMs' Notes", relayNotesScript(), nil)
	if err != nil {
		return nil, err
	}
	return parseRelayNotes(strings.TrimSuffix(strings.TrimSpace(out), psDone)), nil
}

// parseRelayNotes reads RelayNotes' lines, "<VM name>\t<Notes>" each.
func parseRelayNotes(out string) map[string]string {
	notes := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, n, _ := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if name = strings.TrimSpace(name); name != "" {
			notes[name] = strings.TrimSpace(n)
		}
	}
	return notes
}

func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// stopVMScript turns off every VM of the name. A VM that is not there, or
// is off already, is left as it is; a host that cannot be read is an error.
func stopVMScript(name string) (string, psValues) {
	var v psValues
	script := fmt.Sprintf(psStop+`foreach ($vm in %s) {
    Stop-VM -VM $vm -Force -TurnOff -ErrorAction Continue
}
'%s'
`, vmsNamed(v.add(name)), psDone)
	return script, v
}

func (p psProvisioner) StopVM(ctx context.Context, name string) error {
	script, values := stopVMScript(name)
	_, err := p.ps1(ctx, "turning off the VM "+name, script, values)
	return err
}
