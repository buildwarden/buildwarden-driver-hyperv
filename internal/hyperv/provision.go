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
	// COMPipePath is the host pipe COM1 is wired to, "" for none.
	COMPipePath string
	// Adapter keeps the one adapter New-VM adds, not connected, for
	// StartOnSegment; without it the VM has no adapter at all.
	Adapter bool
}

// RelayVMSpec describes a build's relay VM.
type RelayVMSpec struct {
	Name     string
	MemoryMB int // default 512
	CPUs     int // default 2
	// BootVHDX is the relay boot disk, the read-only parent of OverlayVHDX.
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
func (p psProvisioner) ps1(ctx context.Context, step, script string) (string, error) {
	out, err := p.ps.done(ctx, step, psLimit, script)
	if err != nil {
		return out, fmt.Errorf("%s: %w", step, err)
	}
	return out, nil
}

// relayVMScript is the relay VM's one start. The VM boots a differencing
// overlay off the relay boot disk with Secure Boot off, since the disk's
// UKI carries no Microsoft signature. Its two adapters are connected by
// switch Id, never by name, and each adapter's switch Id is read back
// before the VM starts: a mismatch stops the script.
func relayVMScript(spec RelayVMSpec) (string, error) {
	switch {
	case spec.Name == "" || spec.BootVHDX == "" || spec.OverlayVHDX == "" ||
		spec.COMPipePath == "" || spec.SeedISO == "" || spec.Notes == "":
		return "", fmt.Errorf("relay VM %q: an empty field in its description", spec.Name)
	case !protocol.ValidSwitchID(spec.BuildSwitchID) ||
		!protocol.ValidSwitchID(spec.NATSwitchID):
		return "", fmt.Errorf("relay VM %q: a switch Id that is not one", spec.Name)
	}
	mem, cpus := spec.MemoryMB, spec.CPUs
	if mem == 0 {
		mem = 512
	}
	if cpus == 0 {
		cpus = 2
	}
	name := psEscapeSingle(spec.Name)
	var b strings.Builder
	b.WriteString("$ErrorActionPreference='Stop'\n")
	fmt.Fprintf(&b, "$build = @(Get-VMSwitch -Id '%s')\n", spec.BuildSwitchID)
	fmt.Fprintf(&b, "$nat = @(Get-VMSwitch -Id '%s')\n", spec.NATSwitchID)
	b.WriteString("if ($build.Count -ne 1 -or $nat.Count -ne 1) " +
		"{ throw 'a switch the service named is not on the host' }\n")
	fmt.Fprintf(&b, "New-VHD -Path '%s' -ParentPath '%s' -Differencing | Out-Null\n",
		psEscapeSingle(spec.OverlayVHDX), psEscapeSingle(spec.BootVHDX))
	fmt.Fprintf(&b, "New-VM -Name '%s' -Generation 2 -MemoryStartupBytes %dMB "+
		"-VHDPath '%s' | Out-Null\n", name, mem, psEscapeSingle(spec.OverlayVHDX))
	fmt.Fprintf(&b, "Set-VM -Name '%s' -AutomaticCheckpointsEnabled $false "+
		"-CheckpointType Disabled\n", name)
	fmt.Fprintf(&b, "Set-VMProcessor -VMName '%s' -Count %d\n", name, cpus)
	// The adapter New-VM added is the build link; the second is the upstream.
	fmt.Fprintf(&b, "$first = @(Get-VMNetworkAdapter -VMName '%s')[0]\n", name)
	b.WriteString("Connect-VMNetworkAdapter -VMNetworkAdapter $first -VMSwitch $build[0]\n")
	fmt.Fprintf(&b, "$second = Add-VMNetworkAdapter -VMName '%s' -Passthru\n", name)
	b.WriteString("Connect-VMNetworkAdapter -VMNetworkAdapter $second -VMSwitch $nat[0]\n")
	fmt.Fprintf(&b, "$read = @(Get-VMNetworkAdapter -VMName '%s' | "+
		"ForEach-Object { ([string]$_.SwitchId).ToLower() })\n", name)
	fmt.Fprintf(&b, "if ($read.Count -ne 2 -or $read[0] -ne '%s' -or $read[1] -ne '%s') "+
		"{ throw \"the relay VM's adapters read back on $($read -join ', ')\" }\n",
		spec.BuildSwitchID, spec.NATSwitchID)
	fmt.Fprintf(&b, "$drive = Get-VMHardDiskDrive -VMName '%s'\n", name)
	fmt.Fprintf(&b, "Set-VMFirmware -VMName '%s' -EnableSecureBoot Off "+
		"-FirstBootDevice $drive\n", name)
	fmt.Fprintf(&b, "Set-VMComPort -VMName '%s' -Number 1 -Path '%s'\n",
		name, psEscapeSingle(spec.COMPipePath))
	fmt.Fprintf(&b, "Add-VMDvdDrive -VMName '%s' -Path '%s'\n",
		name, psEscapeSingle(spec.SeedISO))
	fmt.Fprintf(&b, "Set-VM -Name '%s' -Notes '%s'\n", name, psEscapeSingle(spec.Notes))
	fmt.Fprintf(&b, "Start-VM -Name '%s'\n", name)
	fmt.Fprintf(&b, "'%s'\n", psDone)
	return b.String(), nil
}

func (p psProvisioner) CreateRelayVM(ctx context.Context, spec RelayVMSpec) error {
	script, err := relayVMScript(spec)
	if err != nil {
		return err
	}
	_, err = p.ps1(ctx, "creating and starting the relay VM "+spec.Name, script)
	return err
}

// vmScript creates a VM with its disk, seed media and COM1 pipe, with
// automatic checkpoints off (a checkpoint would add a layer on the overlay).
func vmScript(spec VMSpec) (string, error) {
	if spec.Name == "" || spec.VHDXPath == "" {
		return "", fmt.Errorf("VM %q: an empty field in its description", spec.Name)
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
	name := psEscapeSingle(spec.Name)
	var b strings.Builder
	b.WriteString("$ErrorActionPreference='Stop'\n")
	fmt.Fprintf(&b, "New-VM -Name '%s' -Generation %d -MemoryStartupBytes %dMB "+
		"-VHDPath '%s' | Out-Null\n", name, gen, mem, psEscapeSingle(spec.VHDXPath))
	if !spec.Adapter {
		fmt.Fprintf(&b,
			"Get-VMNetworkAdapter -VMName '%s' | Remove-VMNetworkAdapter\n", name)
	}
	fmt.Fprintf(&b, "Set-VM -Name '%s' -AutomaticCheckpointsEnabled $false "+
		"-CheckpointType Disabled\n", name)
	fmt.Fprintf(&b, "Set-VMProcessor -VMName '%s' -Count %d\n", name, cpus)
	if spec.SeedVHDX != "" {
		fmt.Fprintf(&b, "Add-VMHardDiskDrive -VMName '%s' -Path '%s'\n",
			name, psEscapeSingle(spec.SeedVHDX))
	}
	if spec.SeedISO != "" {
		fmt.Fprintf(&b, "Add-VMDvdDrive -VMName '%s' -Path '%s'\n",
			name, psEscapeSingle(spec.SeedISO))
	}
	if spec.COMPipePath != "" {
		fmt.Fprintf(&b, "Set-VMComPort -VMName '%s' -Number 1 -Path '%s'\n",
			name, psEscapeSingle(spec.COMPipePath))
	}
	if gen == 2 {
		fmt.Fprintf(&b, "Set-VMFirmware -VMName '%s' -SecureBootTemplate "+
			"'MicrosoftWindows'\n", name)
	}
	fmt.Fprintf(&b, "'%s'\n", psDone)
	return b.String(), nil
}

func (p psProvisioner) CreateVM(ctx context.Context, spec VMSpec) error {
	script, err := vmScript(spec)
	if err != nil {
		return err
	}
	_, err = p.ps1(ctx, "creating the VM "+spec.Name, script)
	return err
}

// segmentScript is the build VM's attach, read and start. It prints what it
// read, and starts the VM only when the segment is the build's own: one
// Private switch of that Id, holding the two VMs once each.
func segmentScript(buildVM, relayVM, switchID string) (string, error) {
	if !protocol.ValidSwitchID(switchID) {
		return "", fmt.Errorf("build VM %q: a switch Id that is not one", buildVM)
	}
	return fmt.Sprintf(`$ErrorActionPreference='Stop'
$sw = @(Get-VMSwitch -Id '%[3]s' -ErrorAction SilentlyContinue)
"SWITCHES=$($sw.Count)"
if ($sw.Count -eq 1) {
    "TYPE=$($sw[0].SwitchType)"
    if ([string]$sw[0].SwitchType -eq 'Private') {
        Connect-VMNetworkAdapter -VMName '%[1]s' -VMSwitch $sw[0]
        $on = @(Get-VMNetworkAdapter -All |
            Where-Object { ([string]$_.SwitchId).ToLower() -eq '%[3]s' } |
            ForEach-Object { $_.VMName })
        $on | ForEach-Object { "ADAPTER=$_" }
        $want = @('%[1]s', '%[2]s') | Sort-Object
        if (-not (Compare-Object @($on | Sort-Object) $want) -and $on.Count -eq 2) {
            Start-VM -Name '%[1]s'
            'STARTED=1'
        }
    }
}
'%[4]s'
`, psEscapeSingle(buildVM), psEscapeSingle(relayVM), switchID, psDone), nil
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
	script, err := segmentScript(buildVM, relayVM, switchID)
	if err != nil {
		return err
	}
	out, err := p.ps1(ctx, "attaching and starting the build VM "+buildVM, script)
	if err != nil {
		return err
	}
	return segmentVerdict(out, buildVM, relayVM)
}

func (p psProvisioner) StartVM(ctx context.Context, name string) error {
	_, err := p.ps1(ctx, "starting the VM "+name, fmt.Sprintf(
		"$ErrorActionPreference='Stop'\nStart-VM -Name '%s'\n'%s'\n",
		psEscapeSingle(name), psDone))
	return err
}

func (p psProvisioner) RemoveVM(ctx context.Context, name string) error {
	_, err := p.ps1(ctx, "removing the VM "+name, fmt.Sprintf(`
if (Get-VM -Name '%[1]s' -ErrorAction SilentlyContinue) {
    Stop-VM -Name '%[1]s' -Force -TurnOff -ErrorAction SilentlyContinue
    Remove-VM -Name '%[1]s' -Force
}
'%[2]s'
`, psEscapeSingle(name), psDone))
	return err
}

func (p psProvisioner) CreateDiffDisk(ctx context.Context, overlay, base string) error {
	_, err := p.ps1(ctx, "creating the overlay "+overlay, fmt.Sprintf(
		"$ErrorActionPreference='Stop'\n"+
			"New-VHD -Path '%s' -ParentPath '%s' -Differencing | Out-Null\n'%s'\n",
		psEscapeSingle(overlay), psEscapeSingle(base), psDone))
	return err
}

func (p psProvisioner) VMState(ctx context.Context, name string) (string, error) {
	out, err := p.ps(ctx, "reading the state of the VM "+name, psLimit, fmt.Sprintf(
		"$vm = Get-VM -Name '%s' -ErrorAction SilentlyContinue; "+
			"if ($vm) { [string]$vm.State } else { 'missing' }", psEscapeSingle(name)))
	if err != nil {
		return "", fmt.Errorf("the state of the VM %s: %w", name, err)
	}
	if state := strings.TrimSpace(out); state != "missing" {
		return state, nil
	}
	return "", nil
}

// guestWait bounds a read of a guest's key-value items when the caller has
// no deadline of its own.
const guestWait = psLimit

func (p psProvisioner) GuestKVP(ctx context.Context, name string) (map[string]string,
	error) {
	limit := guestWait
	if deadline, ok := ctx.Deadline(); ok {
		limit = time.Until(deadline)
	}
	out, err := p.ps(ctx, "reading what the guest of "+name+" published", limit,
		fmt.Sprintf(`
$cs = Get-CimInstance -Namespace root\virtualization\v2 -ClassName Msvm_ComputerSystem `+
			`-Filter "ElementName='%s'"
if (-not $cs) { return }
$kvp = Get-CimAssociatedInstance -InputObject $cs -ResultClassName Msvm_KvpExchangeComponent
foreach ($item in $kvp.GuestExchangeItems) {
  $x = [xml]$item
  $n = ($x.INSTANCE.PROPERTY | Where-Object NAME -eq 'Name').VALUE
  $d = ($x.INSTANCE.PROPERTY | Where-Object NAME -eq 'Data').VALUE
  "$n=$d"
}`, psEscapeSingle(name)))
	if err != nil {
		return nil, fmt.Errorf("the guest's items of the VM %s: %w", name, err)
	}
	return parseKVPLines(out), nil
}

func (p psProvisioner) DisksInUse(ctx context.Context) ([]string, error) {
	out, err := p.ps1(ctx, "reading the disks the host's VMs use", `
foreach ($d in (Get-VM | Get-VMHardDiskDrive)) {
  $p = $d.Path
  while ($p) {
    $p
    $p = (Get-VHD -Path $p -ErrorAction SilentlyContinue).ParentPath
  }
}
'`+psDone+`'
`)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(strings.TrimSuffix(strings.TrimSpace(out), psDone)), nil
}

// listVMsScript names the VMs whose names start with prefix.
func listVMsScript(prefix string) string {
	return fmt.Sprintf("Get-VM -Name '%s*' -ErrorAction SilentlyContinue | "+
		"ForEach-Object { $_.Name }\n'%s'\n", psEscapeSingle(prefix), psDone)
}

func (p psProvisioner) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	out, err := p.ps1(ctx, "listing the VMs named "+prefix+"*", listVMsScript(prefix))
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(strings.TrimSuffix(strings.TrimSpace(out), psDone)), nil
}

func (p psProvisioner) RelayNotes(ctx context.Context) (map[string]string, error) {
	out, err := p.ps1(ctx, "reading the relay VMs' Notes", fmt.Sprintf(
		"Get-VM -Name '%s*' -ErrorAction SilentlyContinue | "+
			"ForEach-Object { $_.Name + \"`t\" + "+
			"($_.Notes -replace '[\\r\\n]+', ' ') }\n"+
			"'%s'\n", relayVMPrefix, psDone))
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

func (p psProvisioner) StopVM(ctx context.Context, name string) error {
	_, err := p.ps1(ctx, "turning off the VM "+name, fmt.Sprintf(`
if (Get-VM -Name '%[1]s' -ErrorAction SilentlyContinue) {
    Stop-VM -Name '%[1]s' -Force -TurnOff
}
'%[2]s'
`, psEscapeSingle(name), psDone))
	return err
}
