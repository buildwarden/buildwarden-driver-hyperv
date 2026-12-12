//go:build windows

// Command warden-hyperv-service is the Hyper-V network service: a
// LocalSystem service that makes and removes a build's network for members
// of the Hyper-V Administrators group, over protocol 3 on a named pipe.
// docs/service.md is its user's page.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/client"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/install"
	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// version is the binary's version, set at link time by a release.
var version = "dev"

// The exit codes of every command.
const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
)

const usage = `Usage: warden-hyperv-service.exe <command>

Commands:
  install     copy the service under Program Files, register it and start it
              (from an elevated shell)
  uninstall   stop the service and remove what install put there
              (from an elevated shell)
  request <ping|ensure_network|teardown_network> [--build-id <id>] [--network <name>]
              send one request to the service and print its response
  run         the service control manager's entry; not for a shell
  version     print the version and the protocol

Exit codes: 0 done, 1 failed, 2 a usage error.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run is the binary: it dispatches args and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	command, rest := args[0], args[1:]
	if command == "request" {
		return request(rest, client.Service(), stdout, stderr)
	}
	if len(rest) > 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch command {
	case "--help", "-h", "help":
		fmt.Fprint(stdout, usage)
		return exitDone
	case "version":
		fmt.Fprintf(stdout, "warden-hyperv-service %s (protocol %d)\n",
			version, protocol.Version)
		return exitDone
	case "install":
		return report(install.Install(install.Windows{}, stdout), stderr)
	case "uninstall":
		return report(install.Uninstall(install.Windows{}, stdout), stderr)
	case "run":
		return report(runService(), stderr)
	}
	fmt.Fprint(stderr, usage)
	return exitUsage
}

// report prints err as every command does, ERROR and then To fix when
// there is a fix, and returns the exit code.
func report(err error, stderr io.Writer) int {
	if err == nil {
		return exitDone
	}
	message, fix := err.Error(), ""
	var failure *protocol.Error
	if errors.As(err, &failure) {
		message, fix = failure.Message, failure.Fix
	}
	fmt.Fprintf(stderr, "ERROR: %s\n", message)
	if fix != "" {
		fmt.Fprintf(stderr, "To fix: %s\n", fix)
	}
	return exitFailed
}

// runService is the run command. Started any other way than by the
// service control manager it refuses.
func runService() error {
	started, err := service.IsService()
	if err != nil {
		return fmt.Errorf("ask Windows how the process was started: %w", err)
	}
	if !started {
		return protocol.Errorf("",
			"install the service: warden-hyperv-service.exe install (elevated)",
			"run is started by the service control manager")
	}
	return service.Run(version)
}

// parseRequest reads the request command's arguments. It checks their
// form only: the build ID and the network are sent as they are given, so
// that the service's answers can be seen.
func parseRequest(args []string) (protocol.Request, bool) {
	req := protocol.Request{Version: protocol.Version}
	if len(args) == 0 {
		return req, false
	}
	switch args[0] {
	case protocol.OpPing, protocol.OpEnsureNetwork, protocol.OpTeardownNetwork:
		req.Op = args[0]
	default:
		return req, false
	}
	for i := 1; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if !inline {
			if i+1 >= len(args) {
				return req, false
			}
			i++
			value = args[i]
		}
		switch flag {
		case "--build-id":
			req.BuildID, req.HasBuildID = value, true
		case "--network":
			req.Network, req.HasNetwork = value, true
		default:
			return req, false
		}
	}
	return req, true
}

// request is the request command: it sends one request through the client
// package, prints the response as one line of JSON, and exits 0 when the
// response is ok.
func request(args []string, target client.Target, stdout, stderr io.Writer) int {
	req, ok := parseRequest(args)
	if !ok {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	resp, err := target.Do(req)
	if err != nil {
		return report(err, stderr)
	}
	line, err := protocol.MarshalResponse(resp)
	if err != nil {
		return report(err, stderr)
	}
	_, _ = stdout.Write(line)
	if !resp.OK {
		return exitFailed
	}
	return exitDone
}
