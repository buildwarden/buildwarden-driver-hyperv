package protocol

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestValidBuildID(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{
		"k3v9x2ab": true, "00000000": true, "abcdefgh": true,
		"": false, "abcdefg": false, "abcdefghi": false, "ABCDEFGH": false,
		"abc-efgh": false, "abc efgh": false, "abcdefg\n": false, "abcdéfgh": false,
		"abc'efgh": false, "abc$efgh": false, "abc;efgh": false, "abc`efgh": false,
	} {
		if ValidBuildID(id) != want {
			t.Errorf("ValidBuildID(%q) is %v", id, !want)
		}
	}
}

func TestValidNetwork(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"warden-dev": true, "a": true, "a-b": true, "0": true,
		strings.Repeat("a", 32):      true,
		strings.Repeat("a", 33):      false,
		"":                           false,
		"-a":                         false,
		"a-":                         false,
		"Dev":                        false,
		"a b":                        false,
		"a_b":                        false,
		"a.b":                        false,
		"a'b":                        false,
		"a$b":                        false,
		"a;b":                        false,
		"a\nb":                       false,
		"é":                          false,
		"warden-abcdefgh":            false,
		"warden-abcdefgh-nat":        false,
		"buildwarden-hyperv-service": false,
		"warden-abcdefg":             true,
		"warden-abcdefghi":           true,
	} {
		if ValidNetwork(name) != want {
			t.Errorf("ValidNetwork(%q) is %v", name, !want)
		}
	}
}

// A durable network's switches never have a build switch's form, and its
// NAT is never the service's.
func TestDerivedNamesDoNotMeet(t *testing.T) {
	t.Parallel()
	if !ValidBuildSwitch(BuildSwitch("k3v9x2ab")) || !ValidNAT(ServiceNAT) ||
		!ValidNAT(NetworkNAT("warden-dev")) {
		t.Error("a derived name does not match its own pattern")
	}
	for _, name := range []string{"warden-dev-nat", "warden-dev-0", "warden-dev-63",
		ServiceNAT} {
		if ValidBuildSwitch(name) {
			t.Errorf("%s has a build switch's form", name)
		}
	}
	if ValidNAT("warden-abcdefgh-nat") || ValidNAT(reservedNetwork) {
		t.Error("a NAT name the service must not return is accepted")
	}
}

func TestReadLine(t *testing.T) {
	t.Parallel()
	r := strings.NewReader("abc\nrest")
	line, err := ReadLine(r, 16)
	if err != nil || string(line) != "abc" {
		t.Fatalf("got %q %v", line, err)
	}
	// Nothing after the newline was taken.
	if rest, _ := io.ReadAll(r); string(rest) != "rest" {
		t.Errorf("%q is left to read", rest)
	}
	if line, err := ReadLine(strings.NewReader("abc\n"), 4); err != nil || len(line) != 3 {
		t.Errorf("a line at the cap got %q %v", line, err)
	}
	if _, err := ReadLine(strings.NewReader("abcd\n"), 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a line over the cap got %v", err)
	}
	if _, err := ReadLine(strings.NewReader("abc"), 16); !errors.Is(err, io.ErrUnexpectedEOF) &&
		!errors.Is(err, io.EOF) {
		t.Errorf("a line with no newline got %v", err)
	}
}

func TestDecodeRequest(t *testing.T) {
	t.Parallel()
	req, refusal := DecodeRequest([]byte(
		` { "network" : "warden-dev", "build_id":"k3v9x2ab","op":"ensure_network",` +
			`"version":3 } `))
	want := Request{Version: 3, Op: OpEnsureNetwork, BuildID: "k3v9x2ab", HasBuildID: true,
		Network: "warden-dev", HasNetwork: true}
	if refusal != nil || req != want {
		t.Errorf("got %+v %v", req, refusal)
	}
	for line, want := range map[string]string{
		`{"version":3,"op":"ping"}`:                                   "",
		`{"version":3,"op":"teardown_network","build_id":"k3v9x2ab"}`: "",
		`{"version":3,"op":"ping"} {}`:                                CodeBadRequest,
		`{"version":3,"op":"ping"} x`:                                 CodeBadRequest,
		`"ping"`:                                                      CodeBadRequest,
		`null`:                                                        CodeBadRequest,
		``:                                                            CodeBadRequest,
		`{"version":3.0,"op":"ping"}`:                                 CodeBadRequest,
		`{"version":3e0,"op":"ping"}`:                                 CodeBadRequest,
		`{"version":99999999999999999999,"op":"ping"}`:                                          CodeBadRequest,
		`{"version":null,"op":"ping"}`:                                                          CodeBadRequest,
		`{"version":3,"version":3,"op":"ping"}`:                                                 CodeBadRequest,
		`{"version":3,"op":null}`:                                                               CodeBadRequest,
		`{"version":3,"op":"ensure_network","build_id":["a"]}`:                                  CodeBadRequest,
		`{"version":3,"op":"ensure_network","build_id":"k3v9x2ab","network":null}`:              CodeBadRequest,
		`{"version":3,"op":"ping","network":"warden-dev"}`:                                      CodeBadRequest,
		`{"version":1,"op":"ping"}`:                                                             CodeVersionMismatch,
		`{"version":-3,"op":7,"other":true}`:                                                    CodeVersionMismatch,
		`{"version":3,"op":"Ping"}`:                                                             CodeUnknownOp,
		`{"version":3,"op":""}`:                                                                 CodeUnknownOp,
		`{"version":3,"op":"nope","build_id":7}`:                                                CodeBadRequest,
		`{"version":3,"op":"teardown_network","build_id":""}`:                                   CodeInvalidBuildID,
		`{"version":3,"op":"ensure_network","build_id":"bad","network":"Bad"}`:                  CodeInvalidBuildID,
		`{"version":3,"op":"ensure_network","build_id":"k3v9x2ab","network":"warden-abcdefgh"}`: CodeInvalidNetwork,
	} {
		_, refusal := DecodeRequest([]byte(line))
		got := ""
		if refusal != nil {
			got = refusal.Code
		}
		if got != want {
			t.Errorf("%s: got the code %q, want %q", line, got, want)
		}
	}
}

func TestEncodeResponse(t *testing.T) {
	t.Parallel()
	line := EncodeResponse(Response{OK: true, ServiceVersion: "1.2.3"})
	if string(line) != `{"version":3,"ok":true,"service_version":"1.2.3"}`+"\n" {
		t.Errorf("got %s", line)
	}

	// A long host error is cut at a rune boundary, and cleaned.
	long := "bad\x00 thing\r\n<" + strings.Repeat("é\"\\", 2000)
	line = EncodeResponse(Fail(Errorf(CodeHostFailed, long, "%s", long)))
	if len(line) > MaxResponseBytes {
		t.Fatalf("the response is %d bytes", len(line))
	}
	resp, err := DecodeResponse(line[:len(line)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{resp.Error.Message, resp.Error.Fix} {
		if len(text) > MaxTextBytes || len(text) < MaxTextBytes-4 ||
			!strings.HasPrefix(text, "bad thing  <é") || strings.ContainsAny(text, "\x00\r\n") {
			t.Errorf("the text is %d bytes: %.40q", len(text), text)
		}
	}

	// A response that would pass the cap is replaced by one that fits.
	line = EncodeResponse(Response{OK: true, ServiceVersion: strings.Repeat("v", 9000)})
	resp, err = DecodeResponse(line[:len(line)-1])
	if err != nil || resp.OK || resp.Error.Code != CodeInternal {
		t.Errorf("got %s %v", line, err)
	}
}

func TestDecodeResponseChecksEveryString(t *testing.T) {
	t.Parallel()
	const good = `{"version":3,"ok":true,"network":{"build_switch":"warden-k3v9x2ab",` +
		`"build_switch_id":"5b0c2a1e-7d3f-4c7a-9a55-0e2f6c1d8b90","build_switch_created":true,` +
		`"nat":"buildwarden-hyperv-service-nat",` +
		`"nat_switch_id":"0d9e8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b","nat_created":true,` +
		`"nat_prefix":"192.168.240.0/20","host_ip":"192.168.240.1"}}`
	if _, err := DecodeResponse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"warden-k3v9x2ab", "warden-K3V9X2AB"},
		{"5b0c2a1e-7d3f", "5B0C2A1E-7D3F"},
		{`"nat":"buildwarden-hyperv-service-nat"`, `"nat":"other"`},
		{"0d9e8c7b-", "0d9e8c7b"},
		{"192.168.240.0/20", "192.168.240.1/20"},
		{"192.168.240.0/20", "fd00::/64"},
		{`"host_ip":"192.168.240.1"`, `"host_ip":"host"`},
		{`"ok":true`, `"ok":false`},
		{`"ok":true`, `"ok":true,"error":{"code":"internal","message":"","fix":""}`},
		{`"ok":true`, `"ok":true,"service_version":"a b"`},
		{`"ok":true`, `"ok":true,"teardown":{"build_switch":"x","result":"removed"}`},
		{`"ok":true`, `"ok":true,"teardown":{"build_switch":"warden-k3v9x2ab","result":"gone"}`},
		{`"version":3`, `"version":0`},
	} {
		bad := strings.Replace(good, change[0], change[1], 1)
		if _, err := DecodeResponse([]byte(bad)); err == nil {
			t.Errorf("accepted with %s", change[1])
		}
	}
	if _, err := DecodeResponse([]byte(`{"version":3,"ok":false,"error":{"code":"nope",` +
		`"message":"","fix":""}}`)); err == nil {
		t.Error("accepted an error code outside the list")
	}
}
