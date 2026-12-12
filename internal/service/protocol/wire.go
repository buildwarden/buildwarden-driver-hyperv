package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
)

// ErrTooLarge is ReadLine's error for a line longer than its cap.
var ErrTooLarge = errors.New("the line is longer than its cap")

// ReadLine reads from r up to and including the first newline and returns
// the line without it. It reads one byte at a time, so nothing after the
// newline is taken from r. A line of more than limit bytes, the newline
// included, is ErrTooLarge.
func ReadLine(r io.Reader, limit int) ([]byte, error) {
	line := make([]byte, 0, 256)
	var one [1]byte
	for len(line) < limit {
		if _, err := io.ReadFull(r, one[:]); err != nil {
			return nil, err
		}
		if one[0] == '\n' {
			return line, nil
		}
		line = append(line, one[0])
	}
	return nil, ErrTooLarge
}

// badRequest is the refusal of a request that is not one JSON object of
// protocol 3. what never repeats the request's text.
func badRequest(what string) *Error {
	return Errorf(CodeBadRequest, "",
		"the request is not one JSON object of protocol 3: %s", what)
}

// The messages and fixes of the refusals a request's own text earns.
const (
	versionMismatchFix = "install the warden-hyperv-service.exe that matches the driver: " +
		"from an elevated shell, warden-hyperv-service.exe uninstall, then install " +
		"with that file"
	invalidNetworkFix = "rename the durable network with warden setup --driver hyperv " +
		"--network <name>, or send none"
)

// members reads line as one JSON object and returns its members, raw. Two
// members of one name, and anything but one object, are refused.
func members(line []byte) (map[string]json.RawMessage, *Error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	tok, err := dec.Token()
	if err != nil {
		return nil, badRequest("it is not JSON")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, badRequest("it is not an object")
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, badRequest("it is not JSON")
		}
		name, ok := tok.(string)
		if !ok {
			return nil, badRequest("it is not JSON")
		}
		if _, dup := out[name]; dup {
			return nil, badRequest("a member is given twice")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, badRequest("it is not JSON")
		}
		out[name] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, badRequest("it is not JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, badRequest("something follows the object")
	}
	return out, nil
}

// integer reads raw as a JSON integer.
func integer(raw json.RawMessage) (int, bool) {
	n, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 32)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// str reads raw as a JSON string.
func str(raw json.RawMessage) (string, bool) {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// DecodeRequest decodes one request line, strictly, and checks every value
// against its pattern over its whole length. The checks run in the
// specification's order and the first that fails is the refusal: the
// object and its version member, the version, the members' names and
// types, the operation, the members that operation takes, the build ID,
// the network. No message repeats the request's text.
func DecodeRequest(line []byte) (Request, *Error) {
	m, refusal := members(line)
	if refusal != nil {
		return Request{}, refusal
	}
	rawVersion, ok := m["version"]
	if !ok {
		return Request{}, badRequest("it has no version")
	}
	version, ok := integer(rawVersion)
	if !ok {
		return Request{}, badRequest("its version is not an integer")
	}
	if version != Version {
		return Request{}, Errorf(CodeVersionMismatch, versionMismatchFix,
			"the service speaks protocol %d; the request is protocol %d",
			Version, version)
	}
	for name := range m {
		switch name {
		case "version", "op", "build_id", "network":
		default:
			return Request{}, badRequest("it has a member protocol 3 does not have")
		}
	}
	req := Request{Version: version}
	_, req.HasBuildID = m["build_id"]
	_, req.HasNetwork = m["network"]
	for name, into := range map[string]*string{
		"op": &req.Op, "build_id": &req.BuildID, "network": &req.Network,
	} {
		raw, ok := m[name]
		if !ok {
			continue
		}
		if *into, ok = str(raw); !ok {
			return Request{}, badRequest("a member is not a string")
		}
	}
	if _, ok := m["op"]; !ok {
		return Request{}, badRequest("it has no op")
	}
	return req, checkRequest(req)
}

// checkRequest is the checks that follow the members' names and types.
func checkRequest(req Request) *Error {
	switch req.Op {
	case OpPing:
		if req.HasBuildID || req.HasNetwork {
			return badRequest("ping takes no other member")
		}
		return nil
	case OpEnsureNetwork:
	case OpTeardownNetwork:
		if req.HasNetwork {
			return badRequest("teardown_network takes no network")
		}
	default:
		return Errorf(CodeUnknownOp, "", "the service has no operation of that name; "+
			"it has ping, ensure_network and teardown_network")
	}
	if !req.HasBuildID {
		return badRequest("it has no build_id")
	}
	if !ValidBuildID(req.BuildID) {
		return Errorf(CodeInvalidBuildID, "",
			"build_id must be eight lowercase letters and digits")
	}
	if req.HasNetwork && !ValidNetwork(req.Network) {
		return Errorf(CodeInvalidNetwork, invalidNetworkFix,
			"network must be 1 to 32 lowercase letters, digits and inner hyphens, "+
				"and not a build's name or the service's")
	}
	return nil
}

// EncodeRequest is the line a client sends for req: the members the
// operation takes, and a newline. It does not check req, so that a client
// can show the service's refusals.
func EncodeRequest(req Request) ([]byte, error) {
	m := map[string]any{"version": req.Version, "op": req.Op}
	if req.HasBuildID {
		m["build_id"] = req.BuildID
	}
	if req.HasNetwork {
		m["network"] = req.Network
	}
	return encodeLine(m)
}

func encodeLine(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return b.Bytes(), nil
}

// MarshalResponse is resp as one line of JSON, newline included, exactly
// as it stands.
func MarshalResponse(resp Response) ([]byte, error) { return encodeLine(resp) }

// EncodeResponse is the line the service writes for resp, newline
// included: the version is the service's, an error's message and fix are
// cleaned and cut, and a response that would pass the cap is replaced by
// an internal error, which fits.
func EncodeResponse(resp Response) []byte {
	resp.Version = Version
	if resp.Error != nil {
		resp.Error = &Error{Code: resp.Error.Code,
			Message: CleanText(resp.Error.Message), Fix: CleanText(resp.Error.Fix)}
	}
	line, err := encodeLine(resp)
	if err == nil && len(line) <= MaxResponseBytes {
		return line
	}
	line, err = encodeLine(Fail(Errorf(CodeInternal, "",
		"the response did not fit in %d bytes", MaxResponseBytes)))
	if err != nil {
		// A constant response of strings and integers always encodes.
		return []byte(`{"version":3,"ok":false,"error":{"code":"internal",` +
			`"message":"the response could not be encoded","fix":""}}` + "\n")
	}
	return line
}

// DecodeResponse decodes one response line, strictly: unknown members are
// refused, and every string but an error's message and fix must match the
// pattern the specification gives it, so a client can use each as it is.
func DecodeResponse(line []byte) (Response, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var resp Response
	if err := dec.Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("the response is not protocol %d: %w", Version, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Response{}, fmt.Errorf("something follows the response's object")
	}
	if err := checkResponse(resp); err != nil {
		return Response{}, fmt.Errorf("the response is not protocol %d: %w", Version, err)
	}
	return resp, nil
}

func checkResponse(resp Response) error {
	switch {
	case resp.Version <= 0:
		return errors.New("it has no version")
	case resp.OK && resp.Error != nil:
		return errors.New("it is ok and carries an error")
	case !resp.OK && resp.Error == nil:
		return errors.New("it is not ok and carries no error")
	}
	if resp.Error != nil {
		if err := checkError(resp.Error); err != nil {
			return err
		}
	}
	if resp.ServiceVersion != "" && !ValidServiceVersion(resp.ServiceVersion) {
		return errors.New("service_version does not match its pattern")
	}
	if resp.Network != nil {
		if err := checkNetwork(resp.Network); err != nil {
			return err
		}
	}
	if resp.Teardown != nil {
		return checkTeardown(resp.Teardown)
	}
	return nil
}

func checkError(e *Error) error {
	for _, code := range Codes {
		if e.Code == code {
			if len(e.Message) > MaxTextBytes || len(e.Fix) > MaxTextBytes {
				return errors.New("an error's text is longer than its cap")
			}
			return nil
		}
	}
	return errors.New("the error's code is not one of the protocol's")
}

func checkNetwork(n *Network) error {
	prefix, okPrefix := CanonicalPrefix(n.NATPrefix)
	host, err := netip.ParseAddr(n.HostIP)
	switch {
	case !ValidBuildSwitch(n.BuildSwitch):
		return errors.New("build_switch does not match its pattern")
	case !ValidSwitchID(n.BuildSwitchID):
		return errors.New("build_switch_id does not match its pattern")
	case !ValidNAT(n.NAT):
		return errors.New("nat does not match its pattern")
	case !ValidSwitchID(n.NATSwitchID):
		return errors.New("nat_switch_id does not match its pattern")
	case !okPrefix || prefix.String() != n.NATPrefix:
		return errors.New("nat_prefix is not an IPv4 prefix in canonical form")
	case err != nil || !host.Is4() || host.String() != n.HostIP:
		return errors.New("host_ip is not an IPv4 address")
	}
	return nil
}

func checkTeardown(t *Teardown) error {
	if !ValidBuildSwitch(t.BuildSwitch) {
		return errors.New("teardown's build_switch does not match its pattern")
	}
	switch t.Result {
	case ResultAbsent, ResultRemoved, ResultNotRemoved:
	default:
		return errors.New("teardown's result is not one of the protocol's")
	}
	if t.Attached != nil && *t.Attached < 1 {
		return errors.New("teardown's attached is not a count of adapters")
	}
	return nil
}
