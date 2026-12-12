// Package protocol is protocol 3 of the Hyper-V network service: the wire
// types, the patterns every value is held to, the size caps, and the strict
// decoder and encoder. specs/hyperv-service/v3.md is its specification.
package protocol

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Version is the one protocol version the service speaks.
	Version = 3

	// MaxRequestBytes caps a request, its newline included.
	MaxRequestBytes = 4096
	// MaxResponseBytes caps a response, its newline included.
	MaxResponseBytes = 8192
	// MaxTextBytes caps an error's message and its fix, each.
	MaxTextBytes = 1024

	// PipeName is the named pipe the service listens on.
	PipeName = `\\.\pipe\buildwarden-hyperv-service`
	// ServiceName is the service's name in the service control manager, and
	// its source in the Application event log.
	ServiceName = "BuildWardenHyperVService"
	// PipeAccess is the access mask a client opens the pipe with, and the
	// mask the pipe's descriptor gives the two groups: read data, write
	// data, read attributes, read control and synchronize.
	PipeAccess = 0x00120083

	// ServiceNAT names the service's own NAT and that NAT's Internal switch.
	ServiceNAT = "buildwarden-hyperv-service-nat"
	// NATPrefix is the prefix the service's own NAT is created on.
	NATPrefix = "192.168.240.0/20"
	// HostIP is the host's address on the service's own NAT.
	HostIP = "192.168.240.1"
	// MaxBuildSwitches caps the switches on the host named as a build's.
	MaxBuildSwitches = 64
)

// The time the service gives an operation, its turn at the lock included,
// and the time a client adds to it before it stops waiting.
const (
	EnsureLimit   = 120 * time.Second
	TeardownLimit = 60 * time.Second
	PingWait      = 2 * time.Second
	ClientMargin  = 45 * time.Second
	ConnectWait   = 5 * time.Second
)

// The operations of a request.
const (
	OpPing            = "ping"
	OpEnsureNetwork   = "ensure_network"
	OpTeardownNetwork = "teardown_network"
)

// The error codes of a response: a closed list.
const (
	CodeRequestTooLarge = "request_too_large"
	CodeBadRequest      = "bad_request"
	CodeVersionMismatch = "version_mismatch"
	CodeUnknownOp       = "unknown_op"
	CodeInvalidBuildID  = "invalid_build_id"
	CodeInvalidNetwork  = "invalid_network"
	CodeAmbiguousName   = "ambiguous_name"
	CodeSwitchWrongType = "switch_wrong_type"
	CodeNATUnusable     = "nat_unusable"
	CodeTooManyNetworks = "too_many_networks"
	CodeInUse           = "in_use"
	CodeHostFailed      = "host_failed"
	CodeTimeout         = "timeout"
	CodeInternal        = "internal"
)

// Codes lists every error code, in the specification's order.
var Codes = []string{
	CodeRequestTooLarge, CodeBadRequest, CodeVersionMismatch, CodeUnknownOp,
	CodeInvalidBuildID, CodeInvalidNetwork, CodeAmbiguousName, CodeSwitchWrongType,
	CodeNATUnusable, CodeTooManyNetworks, CodeInUse, CodeHostFailed, CodeTimeout,
	CodeInternal,
}

// The results of a teardown.
const (
	ResultAbsent     = "absent"
	ResultRemoved    = "removed"
	ResultNotRemoved = "not_removed"
)

var (
	buildIDPattern        = regexp.MustCompile(`^[a-z0-9]{8}$`)
	networkPattern        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	buildNamePattern      = regexp.MustCompile(`^warden-[a-z0-9]{8}(-nat)?$`)
	buildSwitchPattern    = regexp.MustCompile(`^warden-[a-z0-9]{8}$`)
	guidPattern           = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	serviceVersionPattern = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,64}$`)
)

// BuildSwitchPattern is the form of a build switch's name, as a regular
// expression: the host layer counts the switches that match it.
const BuildSwitchPattern = `^warden-[a-z0-9]{8}$`

// reservedNetwork is the network name whose NAT would be the service's own.
const reservedNetwork = "buildwarden-hyperv-service"

// ValidBuildID reports whether id is a build ID: eight lowercase letters
// and digits.
func ValidBuildID(id string) bool { return buildIDPattern.MatchString(id) }

// ValidNetwork reports whether name may name a durable network: 1 to 32
// lowercase letters, digits and inner hyphens, and neither of a build's
// form nor the name whose NAT would be the service's own.
func ValidNetwork(name string) bool {
	return networkPattern.MatchString(name) && !buildNamePattern.MatchString(name) &&
		name != reservedNetwork
}

// ValidSwitchID reports whether id has the form of a switch's Id: a GUID in
// lowercase.
func ValidSwitchID(id string) bool { return guidPattern.MatchString(id) }

// ValidBuildSwitch reports whether name has the form of a build switch's.
func ValidBuildSwitch(name string) bool { return buildSwitchPattern.MatchString(name) }

// ValidServiceVersion reports whether v may be a ping's service_version.
func ValidServiceVersion(v string) bool { return serviceVersionPattern.MatchString(v) }

// ValidNAT reports whether name is a NAT name a response may carry: the
// service's own, or a durable network's.
func ValidNAT(name string) bool {
	network, ok := strings.CutSuffix(name, "-nat")
	return name == ServiceNAT || (ok && ValidNetwork(network))
}

// BuildSwitch is the name of build id's Private switch.
func BuildSwitch(id string) string { return "warden-" + id }

// NetworkNAT is the name of the durable network's NAT.
func NetworkNAT(network string) string { return network + "-nat" }

// CanonicalPrefix parses s as an IPv4 prefix and returns its canonical
// form, the address masked to the prefix's length.
func CanonicalPrefix(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, false
	}
	return p.Masked(), true
}

// Request is one request. HasBuildID and HasNetwork tell an absent member
// from an empty one.
type Request struct {
	Version    int
	Op         string
	BuildID    string
	HasBuildID bool
	Network    string
	HasNetwork bool
}

// Error is the service's error: a code of the closed list, a message for
// display and the fix, which may be empty. It is also the error type of the
// client and of the binary's commands, where Code is empty.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// Errorf builds an Error with the given code and fix.
func Errorf(code, fix, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Fix: fix}
}

// Network is ensure_network's answer, every member read from the host
// after the changes.
type Network struct {
	BuildSwitch        string `json:"build_switch"`
	BuildSwitchID      string `json:"build_switch_id"`
	BuildSwitchCreated bool   `json:"build_switch_created"`
	NAT                string `json:"nat"`
	NATSwitchID        string `json:"nat_switch_id"`
	NATCreated         bool   `json:"nat_created"`
	NATPrefix          string `json:"nat_prefix"`
	HostIP             string `json:"host_ip"`
}

// Teardown is teardown_network's answer. Attached is set for in_use only.
type Teardown struct {
	BuildSwitch string `json:"build_switch"`
	Result      string `json:"result"`
	Attached    *int   `json:"attached,omitempty"`
}

// Response is one response.
type Response struct {
	Version        int       `json:"version"`
	OK             bool      `json:"ok"`
	Error          *Error    `json:"error,omitempty"`
	ServiceVersion string    `json:"service_version,omitempty"`
	Network        *Network  `json:"network,omitempty"`
	Teardown       *Teardown `json:"teardown,omitempty"`
}

// Fail is the response that refuses with err.
func Fail(err *Error) Response { return Response{Version: Version, Error: err} }

// CleanText makes text safe to show and to carry: control characters and
// invalid UTF-8 are removed, and the result is cut to MaxTextBytes at a
// rune boundary.
func CleanText(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r == utf8.RuneError || unicode.IsControl(r) {
			if r == '\n' || r == '\t' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		if b.Len()+utf8.RuneLen(r) > MaxTextBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
