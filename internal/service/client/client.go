// Package client is the client's side of protocol 3: one round trip over
// a connection and, on Windows, the dial of the service's pipe with its
// checks.
package client

import (
	"fmt"
	"io"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// RoundTrip writes req to conn as one line and reads the one response. It
// does not check req, so the service's refusals can be seen; the response
// is decoded strictly, so every string in it but an error's text matches
// its pattern.
func RoundTrip(conn io.ReadWriter, req protocol.Request) (protocol.Response, error) {
	line, err := protocol.EncodeRequest(req)
	if err != nil {
		return protocol.Response{}, err
	}
	if _, err := conn.Write(line); err != nil {
		return protocol.Response{}, fmt.Errorf("write the request: %w", err)
	}
	answer, err := protocol.ReadLine(conn, protocol.MaxResponseBytes)
	if err != nil {
		return protocol.Response{}, fmt.Errorf("read the response: %w", err)
	}
	return protocol.DecodeResponse(answer)
}

// Wait is how long a client waits for the response to op: the service's
// limit for the operation and a margin, or a ping's short wait.
func Wait(op string) time.Duration {
	switch op {
	case protocol.OpEnsureNetwork:
		return protocol.EnsureLimit + protocol.ClientMargin
	case protocol.OpTeardownNetwork:
		return protocol.TeardownLimit + protocol.ClientMargin
	}
	return protocol.PingWait
}
