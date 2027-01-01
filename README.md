# buildwarden-driver-hyperv

The BuildWarden Hyper-V driver's repository. It is one component of
BuildWarden's componentization program, which splits the project into
components that meet only at written seams.

What it holds:

- **The driver**, `warden-driver-hyperv.exe`: a binary that speaks
  BuildWarden's driver contract, version 1. `warden` finds it on `PATH`, among
  the drivers it installed or beside itself, and runs a build in a Hyper-V VM
  behind a relay VM. Its releases are tagged `v*`.
  - Install it: [Install the driver](docs/driver.md#install-the-driver); how it is
    released: [`docs/releasing.md`](docs/releasing.md).
  - Commands, settings, messages and their fixes, what a host needs:
    [`docs/driver.md`](docs/driver.md).
- **The Hyper-V network service**, `warden-hyperv-service.exe`: a small
  Windows service that makes and removes a build's network for members of
  the Hyper-V Administrators group, so that builds need no elevation. It is
  its own binary, released on its own version line under the tag prefix
  `service/v*`.
  - What it is for, install and uninstall, what it leaves on a host:
    [`docs/service.md`](docs/service.md).
  - Its interface, protocol 3:
    [`specs/hyperv-service/v3.md`](specs/hyperv-service/v3.md).

The driver is built against one version of
[buildwarden/buildwarden](https://github.com/buildwarden/buildwarden), the
one `go.mod` names: the kit it links, the guest executor it embeds, and the
`warden` and conformance suite the Makefile builds all come from that pin.
The relay is not built here: the driver downloads a release of
[buildwarden/buildwarden-relay](https://github.com/buildwarden/buildwarden-relay).

## Building

Go, at the version `go.mod` names, and make. From any system (the service
alone needs no make: [Build it yourself](docs/service.md#build-it-yourself)):

```
make build        # dist/warden-driver-hyperv.exe and
                  # dist/warden-hyperv-service.exe, windows/amd64, without cgo
make warden       # dist/warden.exe, from the pin
make conformance  # dist/driver-conformance.exe, from the pin
make test         # go test ./...
make lint         # gofmt, go vet, golangci-lint, the module checks; once
                  # more with GOOS=windows
```

On a Windows host with Hyper-V, the suite runs against the built driver:

```
make conformance-static         # no VM is started
make conformance-smoke          # one build
make conformance-qualification  # every case, both tiers
```

Work lands on the program trunk, `program/componentization`, by merged pull
requests only, and reaches `main` in the program's landing merge.

## License

Apache License 2.0; see [LICENSE](LICENSE).
