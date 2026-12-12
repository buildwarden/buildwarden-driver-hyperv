# buildwarden-driver-hyperv

The BuildWarden Hyper-V driver's repository. It is one component of
BuildWarden's componentization program, which splits the project into
components that meet only at written seams.

What it holds now:

- **The Hyper-V network service**, `warden-hyperv-service.exe`: a small
  Windows service that makes and removes a build's network for members of
  the Hyper-V Administrators group, so that builds need no elevation. It is
  its own binary, released on its own version line under the tag prefix
  `service/v*`.
  - What it is for, install and uninstall, what it leaves on a host:
    [`docs/service.md`](docs/service.md).
  - Its interface, protocol 3:
    [`specs/hyperv-service/v3.md`](specs/hyperv-service/v3.md).

The driver itself, as a binary that speaks the driver contract, arrives
with its own phase of the program. Until then the Hyper-V driver linked
into `warden.exe`, in
[buildwarden/buildwarden](https://github.com/buildwarden/buildwarden), is
the one in use, with its own older helper service; the two services can be
installed side by side.

## Building

Go, at the version `go.mod` names. From any system:

```
make build   # dist/warden-hyperv-service.exe, windows/amd64, without cgo
make test    # go test ./...
make lint    # gofmt, go vet, golangci-lint; once more with GOOS=windows
```

Work lands on the program trunk, `program/componentization`, by merged pull
requests only, and reaches `main` in the program's landing merge.

## License

Apache License 2.0; see [LICENSE](LICENSE).
