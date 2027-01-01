# AGENTS.md

Context for AI agents working in this repository. It is a map, not a
rulebook: each rule lives in one of the places it points to.

This is the BuildWarden Hyper-V driver's repository
(`buildwarden/buildwarden-driver-hyperv`), a component of the
componentization program. It holds two binaries.
`warden-driver-hyperv.exe` is the driver: it speaks the driver contract, version 1, through the kit of
`buildwarden/buildwarden` at the version `go.mod` pins, and runs a build in
a Hyper-V VM behind a relay VM. `warden-hyperv-service.exe` is the Hyper-V
network service: a LocalSystem service that makes and removes a build's
network for members of the Hyper-V Administrators group, over protocol 3 on
a named pipe. The driver is the service's client.

## Where things are

| You need | Read |
|---|---|
| The service's interface: the pipe and its descriptor, the request and the response, the operations, the error codes, the client's checks | [`specs/hyperv-service/v3.md`](specs/hyperv-service/v3.md) |
| What a user sees: install and uninstall, the commands, exit codes and messages, what the service creates on a host, the event log | [`docs/service.md`](docs/service.md) |
| What a user of the driver sees: commands, settings, messages and fixes, the relay, the cache | [`docs/driver.md`](docs/driver.md) |
| The commands | `make build` (writes `dist/warden-driver-hyperv.exe` and `dist/warden-hyperv-service.exe`, windows/amd64), `make warden` and `make conformance` (the pin's `warden.exe` and `driver-conformance.exe`, into `dist/`), `make conformance-static`, `-smoke`, `-qualification` (Windows host), `make pin-core CORE_TAG=<tag>` (the only way the pin moves), `make build-link` (the build link's native program, Windows host), `make test`, `make test-live`, `make lint`; [`Makefile`](Makefile) |
| The driver's code | [`cmd/warden-driver-hyperv`](cmd/warden-driver-hyperv) (the entry), [`internal/hyperv`](internal/hyperv) (the commands: `command.go`, `settings.go`; the probe and doctor; run, reap and clean over one removal routine in `removal.go`; setup; image prepare), [`internal/hyperv/executor`](internal/hyperv/executor) (the guest executor, embedded under the build tag `executor`); everything that touches Windows is in `*_windows.go` |
| The relay VM: the release, its keys, its VM's size, its console | [`docs/driver.md`](docs/driver.md), "The relay"; `internal/hyperv/relay.go` (the default release is `defaultRelaySource`, moved by an ordinary item) and `relayconsole.go`; the shape it launches, `relay-shape-hyperv-vm/v1.md` in [`buildwarden/buildwarden-specs`](https://github.com/buildwarden/buildwarden-specs) |
| How the driver is released: tags, a release's files, a dry run | [`docs/releasing.md`](docs/releasing.md); `.github/workflows/release.yml`, whose steps common to every driver are the kit's `driver-release`. The service's release is `release-service.yml`, apart |
| The service's code | [`internal/service/protocol`](internal/service/protocol) (the wire types, patterns and strict decoder), [`internal/service`](internal/service) (the server, the operations, the host layer), [`internal/service/client`](internal/service/client), [`internal/service/install`](internal/service/install), [`cmd/warden-hyperv-service`](cmd/warden-hyperv-service) (Windows only) |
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
  are `golang.org/x/sys` and `github.com/Microsoft/go-winio`. The check
  that holds it is `.github/scripts/service-deps.sh`, run on the built
  service by the release archive script and CI; `.github/scripts/module-check.sh`
  (in `make lint`) holds the module file: no `replace` or `exclude`, the
  core pin at a tag, and nothing `go mod tidy` would change, which keeps
  the four `tool` lines and their checksums.
- A change to what a user of the driver sees updates `docs/driver.md` in
  the same change. A flag, key, message or exit code of the driver is part
  of its interface.

## How `windows-hyperv` validates

The service stays installed on the machine between rounds. A round is
unattended unless the change needs Jeff's elevated shell; the session,
not elevated and a member of Hyper-V Administrators, runs everything else.

- **A round's binaries** are built in the item's worktree at the pushed
  head: `make test`, `make build`, `make warden`, `make conformance`. No
  binary of another branch, clone or release is used, except the relay,
  which is the release the driver names, and
  `dist\warden.exe driver list` must show hyperv as the file in the
  worktree's `dist`. The other exceptions are the service, since the cases
  run against the installed one, which is current as below, and the dry
  run's file in "A release's file". The item's design, or its note when it
  has none, gives the cases and which of them need Jeff.
- **The service's sources** are the files under `cmd/warden-hyperv-service/`,
  `internal/service/` and `specs/hyperv-service/`, and the lines of
  `go.mod` that name `golang.org/x/sys` or `github.com/Microsoft/go-winio`
  or begin with `go` or `toolchain`. They are the same at two commits when
  `git diff --quiet <a> <b> -- cmd/warden-hyperv-service internal/service
  specs/hyperv-service` exits 0 and `git diff <a> <b> -- go.mod` changes
  none of those lines. The change touches the service when they differ
  between `git merge-base origin/program/componentization <head>` and the
  head.
- **The record.** The machine keeps one line, `<commit> <sha256>`, in
  `.dev\hyperv-service-installed` in the loop's checkout: the commit the
  installed service was built at and the SHA-256 that `install` printed.
  The binary cannot say it: a build in a worktree under the loop's checkout
  stamps the loop's commit as `vcs.revision`, and that build's version is
  `dev`. For a released service, whose version is not `dev`, the commit is
  its tag's, `git rev-parse 'service/v<version>^{commit}'`. Whoever installs
  it writes the line after `install` succeeds, from the loop checkout's
  root, where the path is relative; for a build, with the directory it was
  built in (the machine's clone,
  `.dev\checkouts\buildwarden\buildwarden-driver-hyperv`, or the item's
  worktree, `.scratch\buildwarden\buildwarden-driver-hyperv\<item>`):
  `"$(git -C <that directory> rev-parse HEAD) <sha256>" | Set-Content
  .dev\hyperv-service-installed`.
- **Before the round**, after `make build`, the session decides whether the
  change touches the service. When it does, every round of it is attended
  and installs the service from its head, even over an earlier head's
  install, so no check below is given back with the trunk's install: unattended, the session gives the step back as
  "Attended" says; attended, Jeff's uninstall, install and record come
  first, and the checks run after them, against the head. Otherwise the
  checks run first. The session checks, without elevation:
  `sc.exe query BuildWardenHyperVService` shows `RUNNING`;
  `dist\warden-hyperv-service.exe request ping` answers `"ok":true`; the
  record exists and its SHA-256 is that of `Get-FileHash
  "$env:ProgramFiles\BuildWarden\warden-hyperv-service.exe"`. The service
  is current when its sources at the record's commit are the same as at
  the head, for a change that touches the service, and otherwise as at
  `origin/program/componentization`. For a change that touches the
  service, a check that fails after Jeff's install from the head is the
  round's fail, with what it found: the head's service does not run. For
  one that does not, a check that fails, absent, stopped, unreadable or
  not current, gives the step back, changing nothing, with the reason
  `attended: the Hyper-V service is <what the check found; when not
  current, the record's commit and the last commit to its sources on the
  trunk, git log -1 --format=%h origin/program/componentization -- <the
  paths>>; Jeff, elevated, in the machine's clone at
  origin/program/componentization after make build, runs
  dist\warden-hyperv-service.exe uninstall; dist\warden-hyperv-service.exe
  install; and records it with the clone's commit (AGENTS.md, "How
  windows-hyperv validates")`.
- **Unattended**, the default: when the change does not touch the
  service, the service is current and no case of the round needs
  elevation, the session runs the cases of the item's design against the
  installed service.
- **Attended** (`/native attended windows-desktop`), when a case needs
  elevation (the build link on a durable network, and the install and
  uninstall cases), or when the change touches the service: every round
  of such a change, even when the installed service was built at an
  earlier head of the item, since the service is reinstalled from each
  head under test. Unattended, the session runs `make test`
  and `make build` and none of the cases, and gives the step back with the
  reason `attended: needs Jeff's elevated shell for <the service update or
  the cases>; run /native attended windows-desktop`. Attended, for a
  change that touches the service, Jeff runs, elevated, in the item's
  worktree, `dist\warden-hyperv-service.exe uninstall`, then `install`
  with that build's file, and the record is written with the worktree's
  commit, the head; the checks of "Before the round" follow. The service
  stays installed afterwards, after a pass and after a failure. Jeff runs
  the elevated steps; the session runs the rest.
- **Every round** records every command, exit code and line of evidence.
  No build runs on the machine during the round. The round may change the
  machine outside the loop's checkout only as the cases say, and undoes
  every change but the service's install by its end: the last case, the
  comparison with what the first case recorded, runs after a pass and
  after a failure.
- The build link's cases (DRV-83, cases 1 to 4) run
  [`tools/build-link`](tools/build-link) with `make build-link`, from the
  session's shell, against the installed service, with no other build
  running. It runs in one configuration, the service's NAT, or a
  durable network's with `BUILD_LINK_NETWORK=<name>`, and a round runs it in
  both: first on the service's NAT; then Jeff, elevated, once no build runs,
  removes the service's NAT (`Remove-NetNat -Name
  buildwarden-hyperv-service-nat; Remove-VMSwitch -Name
  buildwarden-hyperv-service-nat -Force`) and runs `dist\warden.exe setup
  --driver hyperv --network buildlink`; `make build-link
  BUILD_LINK_NETWORK=buildlink`; then Jeff, elevated, removes that network
  (`Remove-NetNat -Name buildlink-nat; Remove-VMSwitch -Name buildlink-nat
  -Force`), so that the host's NAT is as the round found it (the service
  makes its own again at the next build). The program needs no elevation.
  Its evidence is under `dist\build-link-evidence\<UTC time>\` unless
  `BUILD_LINK_OUT` names a directory; it exits 0, 1 when a line fails and 2
  when it cannot start.
- **A release's file**, a case of the round when the pull request has the
  label `release`: the artifact `release` of the dry run at the pushed head,
  downloaded into `dist\release` as [`docs/releasing.md`](docs/releasing.md),
  "A dry run", says. It needs the installed service and a prepared image,
  and no elevation:
  - `go tool driver-release check
    dist/release/registry-entry-hyperv-windows-amd64.json
    dist/release/warden-driver-hyperv-windows-amd64.exe` passes and says that
    `describe was run`.
  - Copied alone into an empty directory outside `dist`, as
    `warden-driver-hyperv.exe`, that file passes `make conformance-static
    DRIVER=<it>` and `make conformance-smoke DRIVER=<it>`, one build.
  - With that directory first on `PATH`, `dist\warden.exe driver list` shows
    hyperv as that file and `dist\warden.exe doctor --driver hyperv` ends
    `ok`.
  - On a host with a durable network, where the service cannot make its own
    NAT, `doctor` takes `--network <name>`, and `make conformance-smoke` takes
    `CONFORMANCE_CONFIG=<file>`, a file that holds `[driver.hyperv]` and
    `network = "<name>"`.
- A case that times the service runs
  [`tools/native/service-timing.ps1`](tools/native/service-timing.ps1),
  from the session's shell, against the installed service: one
  `ensure_network`, one `teardown_network` and two requests at once,
  through `warden-hyperv-service.exe request`, with the service's own time
  for each from event 10. Its header says what it needs and what it makes.
