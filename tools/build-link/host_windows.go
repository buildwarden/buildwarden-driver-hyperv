package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/buildwarden/buildwarden-driver-hyperv/tools/build-link/result"
)

// The waits of a round.
const (
	// relayWait bounds how long a build takes to show its relay VM.
	relayWait = 15 * time.Minute
	// readyWait bounds how long a held build takes to post its result.
	readyWait = 30 * time.Minute
	// releaseWait bounds how long a released build takes to end before
	// its build VM is turned off.
	releaseWait = 3 * time.Minute
)

// host is a round on this machine.
type host struct {
	c      Config
	warden string
	probe  string
	log    *os.File
	stdout io.Writer
}

func runRound(c Config, stdout, stderr io.Writer) int {
	h := &host{c: c, stdout: stdout, warden: filepath.Join(c.Dist, "warden.exe"),
		probe: filepath.Join(c.Dist, "build-link-probe.exe")}
	if err := h.check(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var err error
	if h.log, err = os.Create(filepath.Join(c.Out, "round.log")); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer func() { _ = h.log.Close() }()
	first := configuration(c.Network)
	fmt.Fprintln(stdout, first)
	h.logf("%s", first)
	lines := h.round()
	report := first + "\n"
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
		report += l.String() + "\n"
	}
	h.save("report.txt", []byte(report))
	fmt.Fprintf(stdout, "evidence: %s\n", c.Out)
	return Exit(lines)
}

// check refuses a host the round cannot start on.
func (h *host) check() error {
	for _, f := range []string{h.warden, h.probe} {
		if _, err := os.Stat(f); err != nil {
			return fmt.Errorf(
				"%s: %w (make warden; make build-link builds the probe)",
				f,
				err,
			)
		}
	}
	if _, err := ps("Get-Command Get-VM | Out-Null"); err != nil {
		return errors.New(notWindows)
	}
	return nil
}

func (h *host) logf(format string, args ...any) {
	fmt.Fprintf(h.log, time.Now().UTC().Format(time.RFC3339)+" "+format+"\n", args...)
}

func (h *host) save(name string, b []byte) {
	if err := os.WriteFile(filepath.Join(h.c.Out, name), b, 0o644); err != nil {
		h.logf("saving %s: %v", name, err)
	}
}

func (h *host) saveJSON(name string, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	h.save(name, b)
}

// round runs the builds and reads what each case needs. It ends with
// warden clean, after a pass and after a failure.
func (h *host) round() []Line {
	var r Round
	defer h.clean()
	h.facts(&r)
	addrs, err := hostIPv4()
	if err != nil {
		h.logf("the host's addresses: %v", err)
	}
	ls, err := Listen(append([]string{"127.0.0.1"}, addrs...))
	if err != nil {
		why := "the host's listeners: " + err.Error()
		r.A.Why, r.B.Why, r.K.Why, r.S.Why, r.Image.Why = why, why, why, why, why
		return Lines(r)
	}
	h.builds(&r, addrs, ls.Port)
	_ = ls.Close()
	r.Received = ls.Received()
	h.saveJSON("listeners.json", r.Received)
	h.saveJSON("round.json", r)
	return Lines(r)
}

// facts records the host's Windows build, what doctor says of the driver, the
// relay release it runs among it, the prepared layer and the Hyper-V socket
// services, dated. Each build's own relay.log is in its output.
func (h *host) facts(r *Round) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nread %s\nwindows: %s\n", configuration(h.c.Network),
		time.Now().UTC().Format(time.RFC3339), windowsBuild())
	doctor, err := exec.Command(h.warden, append([]string{"doctor", "--driver", "hyperv"},
		h.networkArgs()...)...).CombinedOutput()
	fmt.Fprintf(&b, "warden doctor --driver hyperv:%v\n%s\n", errText(err), doctor)
	images, err := exec.Command(h.warden, "image", "list", "--driver", "hyperv").
		CombinedOutput()
	fmt.Fprintf(&b, "warden image list --driver hyperv:%v\n%s\n", errText(err), images)
	r.Hv, err = hvServices()
	if err != nil {
		r.HvErr = err.Error()
	}
	r.Unregistered = unregistered(r.Hv)
	fmt.Fprintf(&b, "hyper-v socket services (GuestCommunicationServices):%v\n", errText(err))
	for _, s := range r.Hv {
		fmt.Fprintf(&b, "  %s %s\n", s.GUID, s.Name)
	}
	fmt.Fprintf(&b, "  %s (registered nowhere, tried as well)\n", r.Unregistered)
	h.save("host.txt", []byte(b.String()))
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

// builds runs K, kept and running; B, held; A, the probe, held while the
// host reads its VM; B released; then S after K, and the --image try.
func (h *host) builds(r *Round, addrs []string, port int) {
	k := h.start("K", result.Plan{Mode: result.ModeWrite}, false, true)
	k.wait()
	r.K = k.build(h)
	if r.K.ID == "" {
		why := "build K did not run: " + r.K.Why
		r.A.Why, r.B.Why, r.S.Why, r.Image.Why = why, why, why, why
		return
	}
	b := h.start("B", result.Plan{Mode: result.ModeWrite}, true, false)
	defer b.release(h)
	if err := b.ready(); err != nil {
		b.release(h)
		r.B = b.build(h)
		r.A.Why = "build B was not held: " + err.Error()
	} else {
		h.runA(r, addrs, port, b.id)
		b.release(h)
		r.B = b.build(h)
	}
	s := h.start("S", result.Plan{Mode: result.ModeCheck}, false, false)
	s.wait()
	r.S = s.build(h)
	r.Image = h.imageTry(r.K.ID)
}

// runA runs build A while B is held and K kept, and reads its VM from the
// host while it runs.
func (h *host) runA(r *Round, addrs []string, port int, bID string) {
	r.Relays = map[string]string{}
	notes, err := relayAddrs()
	if err != nil {
		r.A.Why = "the relays' addresses: " + err.Error()
		return
	}
	r.Relays["B"], r.Relays["K"] = notes["warden-relay-"+bID], notes["warden-relay-"+r.K.ID]
	if r.Relays["B"] == "" || r.Relays["K"] == "" {
		r.A.Why = fmt.Sprintf("the relays' addresses: B %q, K %q in %v", r.Relays["B"],
			r.Relays["K"], notes)
		return
	}
	hv := []string{r.Unregistered}
	for _, s := range r.Hv {
		hv = append(hv, s.GUID)
	}
	r.Plan = probePlan(addrs, r.Relays, port, hv)
	a := h.start("A", r.Plan, true, false)
	defer a.release(h)
	if err := a.ready(); err != nil {
		a.release(h)
		r.A = a.build(h)
		r.A.Why = "build A did not post its result: " + err.Error()
		return
	}
	r.AVM = readVM(a.id)
	h.saveJSON("A-vm.json", r.AVM)
	a.release(h)
	r.A = a.build(h)
	h.inspect(r, a.output)
}

// inspect reads A's ledger with warden inspect --json.
func (h *host) inspect(r *Round, output string) {
	out, err := exec.Command(h.warden, "inspect", "--json", output).Output()
	h.save("A-inspect.json", out)
	if err != nil {
		r.LedgerErr = "warden inspect: " + err.Error()
		return
	}
	if r.Ledger, err = ParseLedger(out); err != nil {
		r.LedgerErr = err.Error()
	}
}

// imageTry builds with --image naming K's overlay, which must be refused.
func (h *host) imageTry(k string) ImageTry {
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "warden-hyperv-"+k+"-*",
		"build.vhd*"))
	if len(matches) == 0 {
		return ImageTry{Why: "no overlay of build " + k + " under " + os.TempDir()}
	}
	dir := filepath.Join(h.c.Out, "I")
	args := append([]string{"build", "--driver", "hyperv", "--image", matches[0],
		"-o", filepath.Join(dir, "output")}, h.networkArgs()...)
	ctx, err := h.context("I", result.Plan{Mode: result.ModeCheck}, false)
	if err != nil {
		return ImageTry{Why: err.Error()}
	}
	cmd := exec.Command(h.warden, append(args, filepath.Join(ctx, "build.ps1"))...)
	out, err := cmd.CombinedOutput()
	h.save("I-warden.log", out)
	t := ImageTry{Ran: true, Output: string(out)}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		t.Exit = ee.ExitCode()
	case err != nil:
		return ImageTry{Why: err.Error()}
	}
	return t
}

func (h *host) networkArgs() []string {
	if h.c.Network == "" {
		return nil
	}
	return []string{"--network", h.c.Network}
}

// clean removes K and anything a failed round left.
func (h *host) clean() {
	out, err := exec.Command(h.warden, "clean", "--driver", "hyperv").CombinedOutput()
	h.save("clean.log", out)
	h.logf("warden clean --driver hyperv:%s", errText(err))
}

// context writes a build's context: build.ps1, the probe and its plan.
func (h *host) context(name string, plan result.Plan, hold bool) (string, error) {
	dir := filepath.Join(h.c.Out, name, "context")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	probe, err := os.ReadFile(h.probe)
	if err != nil {
		return "", err
	}
	planJSON, _ := json.MarshalIndent(plan, "", "  ")
	for f, b := range map[string][]byte{"build.ps1": []byte(buildScript(hold)),
		"build-link-probe.exe": probe, "plan.json": planJSON} {
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// running is one build of the round.
type running struct {
	name, ctx, output string
	id                string
	why               string
	cmd               *exec.Cmd
	done              chan struct{}
	readyCh           chan struct{}
	once              sync.Once
}

// start starts a build; its ID is read from the relay VM that appears.
func (h *host) start(name string, plan result.Plan, hold, keep bool) *running {
	b := &running{name: name, done: make(chan struct{}), readyCh: make(chan struct{}),
		output: filepath.Join(h.c.Out, name, "output")}
	var err error
	if b.ctx, err = h.context(name, plan, hold); err != nil {
		b.why = err.Error()
		close(b.done)
		return b
	}
	before, _ := relayAddrs()
	args := []string{"build", "--driver", "hyperv", "-o", b.output}
	if keep {
		args = append(args, "--keep-vms")
	}
	args = append(append(args, h.networkArgs()...), filepath.Join(b.ctx, "build.ps1"))
	b.cmd = exec.Command(h.warden, args...)
	logf, err := os.Create(filepath.Join(h.c.Out, name+"-warden.log"))
	if err != nil {
		b.why = err.Error()
		close(b.done)
		return b
	}
	pr, pw := io.Pipe()
	b.cmd.Stdout, b.cmd.Stderr = io.MultiWriter(logf, pw), logf
	h.logf("build %s: %s %s", name, h.warden, strings.Join(args, " "))
	if err := b.cmd.Start(); err != nil {
		b.why = err.Error()
		close(b.done)
		return b
	}
	go b.watch(pr)
	go func() {
		err := b.cmd.Wait()
		_ = pw.Close()
		_ = logf.Close()
		if err != nil {
			b.why = "warden build: " + err.Error()
		}
		close(b.done)
	}()
	b.id = waitRelay(before, b.done)
	h.logf("build %s: id %q", name, b.id)
	return b
}

// watch closes readyCh at the build's ready line.
func (b *running) watch(r io.Reader) {
	s := bufio.NewScanner(r)
	for s.Scan() {
		if strings.Contains(s.Text(), readyLine) {
			b.once.Do(func() { close(b.readyCh) })
		}
	}
	_, _ = io.Copy(io.Discard, r)
}

func (b *running) wait() { <-b.done }

// ready waits for the build's result to be posted.
func (b *running) ready() error {
	select {
	case <-b.readyCh:
		return nil
	case <-b.done:
		return fmt.Errorf("build %s ended first: %s", b.name, orNone(b.why))
	case <-time.After(readyWait):
		return fmt.Errorf("build %s did not post within %s", b.name, readyWait)
	}
}

// release ends a held build: its release file appears in its context, and
// a build that does not end in time has its build VM turned off.
func (b *running) release(h *host) {
	if b.ctx == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(b.ctx, releaseFile), []byte("release"), 0o644)
	select {
	case <-b.done:
		return
	case <-time.After(releaseWait):
	}
	if validID.MatchString(b.id) {
		h.logf("build %s did not end on its release; turning off its build VM", b.name)
		_, _ = ps("Stop-VM -Name 'warden-build-" + b.id + "' -TurnOff -Force")
	}
	select {
	case <-b.done:
	case <-time.After(releaseWait):
		h.logf("build %s still runs; ending its warden", b.name)
		_ = b.cmd.Process.Kill()
		<-b.done
	}
}

// build is what the round keeps of a build that ended: its ID and the
// probe's result from its artifact.
func (b *running) build(h *host) Build {
	out := Build{ID: b.id, Why: b.why}
	raw, err := os.ReadFile(filepath.Join(b.output, "artifacts", "result.json"))
	if err != nil {
		out.Why = strings.TrimSpace(orNone(b.why) + "; no result: " + err.Error())
		return out
	}
	var res result.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		out.Why = "the result: " + err.Error()
		return out
	}
	out.Result = &res
	h.save(b.name+"-result.json", raw)
	return out
}

var validID = regexp.MustCompile(`^[a-z0-9]{8}$`)

// waitRelay is the ID of the relay VM that is not in before, once one
// appears, or "" when the build ends or relayWait passes first.
func waitRelay(before map[string]string, done <-chan struct{}) string {
	until := time.Now().Add(relayWait)
	for time.Now().Before(until) {
		now, err := relayAddrs()
		if err == nil {
			for name := range now {
				if _, old := before[name]; !old {
					return strings.TrimPrefix(name, "warden-relay-")
				}
			}
		}
		select {
		case <-done:
			if now, err := relayAddrs(); err == nil {
				for name := range now {
					if _, old := before[name]; !old {
						return strings.TrimPrefix(name, "warden-relay-")
					}
				}
			}
			return ""
		case <-time.After(2 * time.Second):
		}
	}
	return ""
}

// relayAddrs is every relay VM's address on the NAT, from its Notes, by
// VM name.
func relayAddrs() (map[string]string, error) {
	out, err := ps(`Get-VM | Where-Object Name -like 'warden-relay-*' | ForEach-Object {
    "RELAY=$($_.Name)|$($_.Notes -replace '[\r\n]+', ' ')" }`)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, kv := range keyValues(out) {
		name, notes, _ := strings.Cut(kv[1], "|")
		if kv[0] != "RELAY" {
			continue
		}
		m[name] = ""
		for _, f := range strings.Fields(notes) {
			if ip, ok := strings.CutPrefix(f, "warden-relay-ip="); ok {
				m[name] = ip
			}
		}
	}
	return m, nil
}

// readVM is the host's read of a build VM: its adapters' switches, what is
// on the first one's switch, its COM ports wired to a host path and its
// integration services that are on.
func readVM(id string) VMRead {
	if !validID.MatchString(id) {
		return VMRead{Err: fmt.Sprintf("no build ID (%q)", id)}
	}
	out, err := ps(`$vm = 'warden-build-` + id + `'
$ad = @(Get-VMNetworkAdapter -VMName $vm)
$ad | ForEach-Object { "SWITCH=$($_.SwitchName)" }
if ($ad.Count -gt 0 -and $ad[0].SwitchId) {
    Get-VMNetworkAdapter -All | Where-Object { $_.SwitchId -eq $ad[0].SwitchId } |
        ForEach-Object { "ON=$($_.VMName)" }
}
Get-VMComPort -VMName $vm | Where-Object { $_.Path } |
    ForEach-Object { "COM=$($_.Name) -> $($_.Path)" }
Get-VMIntegrationService -VMName $vm | Where-Object Enabled |
    ForEach-Object { "SERVICE=$($_.Name)" }`)
	if err != nil {
		return VMRead{Err: err.Error()}
	}
	var v VMRead
	for _, kv := range keyValues(out) {
		switch kv[0] {
		case "SWITCH":
			v.Switches = append(v.Switches, kv[1])
		case "ON":
			v.OnSwitch = append(v.OnSwitch, kv[1])
		case "COM":
			v.COMPorts = append(v.COMPorts, kv[1])
		case "SERVICE":
			v.Services = append(v.Services, kv[1])
		}
	}
	return v
}

// ps runs a script in Windows PowerShell; an error ends it.
func ps(script string) (string, error) {
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'\n"+script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("powershell: %w: %s", err,
			strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func keyValues(out string) [][2]string {
	var kv [][2]string
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv = append(kv, [2]string{k, v})
		}
	}
	return kv
}

// hostIPv4 is every IPv4 address of an interface that is up, but loopback:
// the LAN's and the NAT's vNIC among them.
func hostIPv4() ([]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil &&
				!n.IP.IsLinkLocalUnicast() {
				out = append(out, n.IP.String())
			}
		}
	}
	return out, nil
}

// windowsBuild is the host's Windows product and build, from the registry.
func windowsBuild() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	defer func() { _ = k.Close() }()
	name, _, _ := k.GetStringValue("ProductName")
	build, _, _ := k.GetStringValue("CurrentBuild")
	ubr, _, _ := k.GetIntegerValue("UBR")
	return fmt.Sprintf("%s, build %s.%d", name, build, ubr)
}

// hvKey is where the host registers its Hyper-V socket services.
const hvKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Virtualization\` +
	`GuestCommunicationServices`

// hvServices is every service the host registers, read as this account.
func hvServices() ([]HvService, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, hvKey,
		registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf(`HKLM\%s: %w`, hvKey, err)
	}
	defer func() { _ = k.Close() }()
	names, err := k.ReadSubKeyNames(0)
	if err != nil {
		return nil, fmt.Errorf(`HKLM\%s: %w`, hvKey, err)
	}
	slices.Sort(names)
	var out []HvService
	for _, n := range names {
		s := HvService{GUID: strings.ToLower(n)}
		if sk, err := registry.OpenKey(k, n, registry.QUERY_VALUE); err == nil {
			s.Name, _, _ = sk.GetStringValue("ElementName")
			_ = sk.Close()
		}
		out = append(out, s)
	}
	return out, nil
}

// unregistered is a random GUID that is none of the host's services.
func unregistered(hv []HvService) string {
	for {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		g := fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
		if !slices.ContainsFunc(hv, func(s HvService) bool { return s.GUID == g }) {
			return g
		}
	}
}
