package client

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// serve answers one request on the server end of an in-memory connection
// with answer, and returns the line it read.
func serve(t *testing.T, answer string) (net.Conn, <-chan string) {
	t.Helper()
	client, server := net.Pipe()
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(server).ReadString('\n')
		got <- line
		_, _ = server.Write([]byte(answer))
		_ = server.Close()
	}()
	t.Cleanup(func() { _ = client.Close() })
	return client, got
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	conn, got := serve(t, `{"version":3,"ok":true,"service_version":"1.0.0"}`+"\n")
	resp, err := RoundTrip(conn, protocol.Request{Version: 3, Op: protocol.OpPing})
	if err != nil || !resp.OK || resp.ServiceVersion != "1.0.0" {
		t.Errorf("got %+v %v", resp, err)
	}
	if line := <-got; line != `{"op":"ping","version":3}`+"\n" {
		t.Errorf("the request was %q", line)
	}
}

// The request is sent as given, unchecked, with the members it has.
func TestRoundTripSendsUncheckedInput(t *testing.T) {
	t.Parallel()
	conn, got := serve(t, `{"version":3,"ok":false,"error":{"code":"invalid_build_id",`+
		`"message":"build_id must be eight lowercase letters and digits","fix":""}}`+"\n")
	resp, err := RoundTrip(conn, protocol.Request{Version: 3, Op: protocol.OpEnsureNetwork,
		BuildID: "NOT VALID", HasBuildID: true, Network: "", HasNetwork: true})
	if err != nil || resp.OK || resp.Error.Code != protocol.CodeInvalidBuildID {
		t.Errorf("got %+v %v", resp, err)
	}
	want := `{"build_id":"NOT VALID","network":"","op":"ensure_network","version":3}` + "\n"
	if line := <-got; line != want {
		t.Errorf("the request was %q", line)
	}
}

// A response that is not protocol 3's is an error, not an answer.
func TestRoundTripRefusesABadResponse(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"a name outside its pattern": `{"version":3,"ok":true,"network":{"build_switch":` +
			`"other","build_switch_id":"x","build_switch_created":true,"nat":"n",` +
			`"nat_switch_id":"y","nat_created":true,"nat_prefix":"1.2.3.0/24",` +
			`"host_ip":"1.2.3.1"}}` + "\n",
		"an unknown member": `{"version":3,"ok":true,"extra":1}` + "\n",
		"no newline":        `{"version":3,"ok":true}`,
		"too long":          strings.Repeat("a", protocol.MaxResponseBytes+1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, _ := serve(t, answer)
			if _, err := RoundTrip(conn, protocol.Request{Version: 3, Op: "ping"}); err == nil {
				t.Error("the response was accepted")
			}
		})
	}
}

func TestWait(t *testing.T) {
	t.Parallel()
	for op, want := range map[string]time.Duration{
		protocol.OpPing:            2 * time.Second,
		protocol.OpEnsureNetwork:   165 * time.Second,
		protocol.OpTeardownNetwork: 105 * time.Second,
	} {
		if got := Wait(op); got != want {
			t.Errorf("Wait(%s) is %s, want %s", op, got, want)
		}
	}
}
