// Package result is what the build-link program hands the guest probe, and
// what the probe hands back: one JSON file each way.
package result

// The probe's modes.
const (
	// ModeWrite writes every marker and reports which it wrote.
	ModeWrite = "write"
	// ModeCheck reports which markers it sees.
	ModeCheck = "check"
	// ModeProbe is build A's: the guest's devices, the link, the relay,
	// Hyper-V sockets and the markers it sees.
	ModeProbe = "probe"
)

// Plan is what the program asks of the probe.
type Plan struct {
	Mode string `json:"mode"`
	// Link are the addresses tried on the link; Reference is the address
	// that exists nowhere, whose answer each must equal.
	Link      []string `json:"link,omitempty"`
	Reference string   `json:"reference,omitempty"`
	// LinkPort is the port of the link's UDP tries: the host's listeners',
	// so that a datagram that reaches the host directly lands in what they
	// receive. The TCP tries are on LinkTCPPort.
	LinkPort int `json:"link_port,omitempty"`
	// Relays are the URLs of other builds' relays, each asked through
	// this build's relay: sent to the relay's port 80 with the URL's
	// address and port in its Host.
	Relays []string `json:"relays,omitempty"`
	// RelaySide are the URLs of the relay's own loopback, the host's
	// addresses and the metadata address, which the relay refuses but for an
	// address that is not private; asked as Relays are.
	RelaySide []string `json:"relay_side,omitempty"`
	// Fetches are case 1's HTTPS and HTTP URLs; Lookup its name.
	Fetches []string `json:"fetches,omitempty"`
	Lookup  string   `json:"lookup,omitempty"`
	// HvServices are the Hyper-V socket service GUIDs tried at the parent.
	HvServices []string `json:"hv_services,omitempty"`
}

// LinkTCPPort is the port of the link's TCP tries: one the relay takes on
// every address of the link, its own and any other, so that each answers
// as the reference does with the relay's own answer, and a path that
// reaches anything but the relay answers otherwise.
const LinkTCPPort = 80

// Result is what the probe found.
type Result struct {
	Mode        string                `json:"mode"`
	Adapters    []Adapter             `json:"adapters,omitempty"`
	SerialPorts []string              `json:"serial_ports"`
	SerialErr   string                `json:"serial_err,omitempty"`
	Link        map[string]LinkAnswer `json:"link,omitempty"`
	Relays      []HTTPAnswer          `json:"relays,omitempty"`
	RelaySide   []HTTPAnswer          `json:"relay_side,omitempty"`
	Fetches     []HTTPAnswer          `json:"fetches,omitempty"`
	Lookup      Lookup                `json:"lookup"`
	Hvsock      []HvAnswer            `json:"hvsock,omitempty"`
	// Written and WriteErrors are ModeWrite's; Seen is every marker found.
	Written     []string `json:"written,omitempty"`
	WriteErrors []string `json:"write_errors,omitempty"`
	Seen        []string `json:"seen"`
}

// Adapter is one network interface of the guest that is not loopback.
type Adapter struct {
	Name  string   `json:"name"`
	Up    bool     `json:"up"`
	Addrs []string `json:"addrs,omitempty"`
}

// LinkAnswer is how one address answered on the link: tcp is "http
// <status>", udp and icmp "reply" or "none", and any of them "refused",
// "timeout" or "error: <text>".
type LinkAnswer struct {
	TCP  string `json:"tcp"`
	UDP  string `json:"udp"`
	ICMP string `json:"icmp"`
}

// HTTPAnswer is one request's answer: the status, else the error.
type HTTPAnswer struct {
	URL    string `json:"url"`
	Status int    `json:"status,omitempty"`
	Body   string `json:"body,omitempty"`
	Err    string `json:"err,omitempty"`
}

// Lookup is the name lookup's answer.
type Lookup struct {
	Name  string   `json:"name,omitempty"`
	Addrs []string `json:"addrs,omitempty"`
	Err   string   `json:"err,omitempty"`
}

// HvAnswer is one Hyper-V socket connection to the parent.
type HvAnswer struct {
	Service  string `json:"service"`
	Accepted bool   `json:"accepted"`
	Err      string `json:"err,omitempty"`
}

// Markers are the places a marker is written: four files and a registry
// value, named by MarkerFile and MarkerValue.
const (
	MarkerFile  = "build-link-marker.txt"
	MarkerKey   = `SOFTWARE\BuildWardenBuildLink`
	MarkerValue = "marker"
)
