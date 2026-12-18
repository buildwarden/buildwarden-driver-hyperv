# AGENTS.md

Context for AI agents working in this repository. It is a map, not a
rulebook: each rule lives in one of the places it points to.

This is the BuildWarden Hyper-V driver's repository
(`buildwarden/buildwarden-driver-hyperv`), a component of the
componentization program. Today it holds the Hyper-V network service,
`warden-hyperv-service.exe`: a LocalSystem service that makes and removes a
build's network for members of the Hyper-V Administrators group, over
protocol 3 on a named pipe. The driver's own binary arrives in a later
phase.

## Where things are

| You need | Read |
|---|---|
| The service's interface: the pipe and its descriptor, the request and the response, the operations, the error codes, the client's checks | [`specs/hyperv-service/v3.md`](specs/hyperv-service/v3.md) |
| What a user sees: install and uninstall, the commands, exit codes and messages, what the service creates on a host, the event log | [`docs/service.md`](docs/service.md) |
| The commands | `make build` (writes `dist/warden-hyperv-service.exe`, windows/amd64), `make test`, `make lint`; [`Makefile`](Makefile) |
| The code | [`internal/service/protocol`](internal/service/protocol) (the wire types, patterns and strict decoder), [`internal/service`](internal/service) (the server, the operations, the host layer), [`internal/service/client`](internal/service/client), [`internal/service/install`](internal/service/install), [`cmd/warden-hyperv-service`](cmd/warden-hyperv-service) (Windows only) |
| The standards, until they move here: GLOBAL-, UX- and TEST- rules | [`buildwarden/buildwarden`](https://github.com/buildwarden/buildwarden), `docs/development/` |
| The program: where it ends, the seams, the phases | `docs/program/componentization.md` in [`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow) |
| How work is designed, queued, reviewed and merged | `LOOP.md` in [`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow); this repository's profile is [`loop-profile.yaml`](loop-profile.yaml) |

## Working here

- `program/componentization` is the program trunk. It moves only by merged
  pull requests: no agent pushes to it, force-pushes it or deletes it, and
  the same holds for `main`. No agent creates a tag.
- Before pushing: `make lint`, `GOOS=windows make lint` and `make test`.
  Only a Windows binary is built, but the code without a build tag is
  linted and tested on every system, against an in-memory host; everything
  that touches Windows is in `*_windows.go` files.
- A change under the profile's `triggers.security` (`cmd/`, `internal/` and
  `tools/`, the driver's and the service's code, `specs/`, `.github/`,
  `Makefile`, `.golangci.yml`, `go.mod`, `go.sum`, `loop-profile.yaml`) is
  Jeff's review: the service is a privileged boundary.
- A change to the meaning of a request or a response changes the protocol's
  version and adds `specs/hyperv-service/v<N>.md`. A change to what a user
  sees updates `docs/service.md` in the same change.
- The service imports nothing of BuildWarden's kit: its only dependencies
  are `golang.org/x/sys` and `github.com/Microsoft/go-winio`.

## How `windows-hyperv` validates

Installing a service needs an elevated shell, so the round is attended.

- **Unattended**, a native session runs `make test` and `make build` and
  none of the cases, and gives the step back with the reason `attended:
  needs Jeff's elevated shell; run /native attended windows-desktop`.
- **Attended** (`/native attended windows-desktop`), at the pushed head,
  after `make test` and `make build` in the item's worktree, with
  `dist\warden-hyperv-service.exe` of that build and no other binary, the
  session runs the native cases of the item's design. Jeff runs the
  elevated steps; the session, non-elevated and a member of Hyper-V
  Administrators, runs the rest and records every command, exit code and
  line of evidence. No build runs on the machine during the round. The
  round may change the machine outside the loop's checkout only as the
  cases say, and undoes every change by its end: the last case, the
  uninstall and the comparison with what the first case recorded, runs
  after a pass and after a failure.
- A case that times the service runs
  [`tools/native/service-timing.ps1`](tools/native/service-timing.ps1),
  from the session's shell, between the install and the uninstall: one
  `ensure_network`, one `teardown_network` and two requests at once,
  through `warden-hyperv-service.exe request`, with the service's own time
  for each from event 10. Its header says what it needs and what it makes.
