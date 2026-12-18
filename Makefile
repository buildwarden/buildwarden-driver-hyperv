# The driver's and the service's builds. test and lint honour GOOS; every
# target that writes a program fixes its own system: the driver, the service
# and warden.exe are windows/amd64, the only ones there are, and the relay
# program packed into the relay boot disk is linux/amd64.
#
# One pin: the version of github.com/buildwarden/buildwarden in go.mod. The
# kit the driver imports, the guest executor it embeds, warden.exe, the
# relay program and the conformance suite are all built from it, and only
# pin-core moves it. A Go workspace is off, so a core clone beside this
# checkout does not replace the pin; pass GOWORK=<file> on make's command
# line to build against one.

export GOWORK = off

GOLANGCI_LINT ?= golangci-lint

CORE := github.com/buildwarden/buildwarden
MODULE := github.com/buildwarden/buildwarden-driver-hyperv

# The driver's version: the commit until a driver tag line exists (--match
# keeps the service's service/v* tags out). Empty where git gives nothing;
# the driver then keeps its source default, dev.
VERSION ?= $(shell git describe --always --dirty --match 'v[0-9]*' 2>/dev/null)
VERSION_FLAG = $(if $(VERSION),-ldflags "-X $(MODULE)/internal/hyperv.Version=$(VERSION)")

# What the conformance targets run against, and the config file they pass
# on, when one is set.
DRIVER ?= dist/warden-driver-hyperv.exe
CONFORMANCE_CONFIG ?=
CONFORMANCE = dist/driver-conformance.exe --driver $(DRIVER) \
	$(if $(CONFORMANCE_CONFIG),--config-file $(CONFORMANCE_CONFIG))

EXECUTOR := internal/hyperv/executor/warden-io-windows-amd64.exe
WINDOWS := GOOS=windows GOARCH=amd64 CGO_ENABLED=0

.PHONY: build executor driver service warden relay relay-disk relay-disk-check \
	conformance conformance-static conformance-smoke conformance-qualification \
	windows-host build-link pin-core test test-live lint

# dist/warden-driver-hyperv.exe and dist/warden-hyperv-service.exe.
build: driver service

# The Windows guest executor, from the pin's cmd/warden-io. The driver
# embeds this file; it is never tracked.
executor:
	$(WINDOWS) go build -trimpath -ldflags "-s -w" -o $(EXECUTOR) $(CORE)/cmd/warden-io

# The driver, with the executor inside and its version linked.
driver: executor
	$(WINDOWS) go build -tags executor -trimpath $(VERSION_FLAG) \
		-o dist/warden-driver-hyperv.exe ./cmd/warden-driver-hyperv

# dist/warden-hyperv-service.exe for windows/amd64, without cgo, from any
# system. It sets no version: the binary says dev.
service: export GOOS = windows
service: export GOARCH = amd64
service: export CGO_ENABLED = 0
service:
	go build -o dist/warden-hyperv-service.exe ./cmd/warden-hyperv-service

# warden.exe from the pin's cmd/warden, for a native round and CI.
warden:
	$(WINDOWS) go build -trimpath \
		-ldflags "-X main.version=$$(go list -m -f '{{.Version}}' $(CORE))" \
		-o dist/warden.exe $(CORE)/cmd/warden

# The relay program the relay boot disk packs, from the pin's cmd/relay.
relay:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
		-o tools/relay-disk/.cache/warden-relay $(CORE)/cmd/relay

# The relay boot disk and its two stamps, in dist/ beside the driver
# (tools/relay-disk/README.md). build does not make it: it needs Alpine's
# packages and, on Windows, WSL.
relay-disk:
	sh tools/relay-disk/make-disk.sh

relay-disk-check:
	sh tools/relay-disk/make-disk.sh --check

# The driver contract's conformance suite, from the pin. Each run target
# fixes its flags; none builds the driver (make build comes first), and the
# suite's exit is make's. The suite runs the driver, so the host is Windows.
conformance:
	$(WINDOWS) go build -trimpath -o dist/driver-conformance.exe \
		$(CORE)/conformance/driver/cmd/driver-conformance

windows-host:
	@test "$$(go env GOHOSTOS)" = windows || { \
		echo "the conformance suite runs warden-driver-hyperv.exe: run it on Windows"; \
		exit 1; }

conformance-static: windows-host conformance
	$(CONFORMANCE) --tier static

conformance-smoke: windows-host conformance
	$(CONFORMANCE) --smoke --guest windows

conformance-qualification: windows-host conformance
	$(CONFORMANCE) --guest windows --exit-script tools/conformance/exited.ps1

# The build link's native program (tools/build-link) and its guest probe,
# both windows/amd64, then the program: DRV-83's cases 1 to 4 in one
# configuration, the service's NAT, or BUILD_LINK_NETWORK's durable network.
# Its evidence goes under BUILD_LINK_OUT, else
# dist\build-link-evidence\<UTC time>. It runs dist/warden.exe (make warden)
# with the driver and the relay disk beside it (make build, make relay-disk).
# The program exits 0, 1 (a line failed) or 2 (it could not start), and make
# names that exit when it is not 0.
BUILD_LINK_OUT ?=
BUILD_LINK_NETWORK ?=

build-link:
	$(WINDOWS) go build -trimpath -o dist/build-link.exe ./tools/build-link
	$(WINDOWS) go build -trimpath -o dist/build-link-probe.exe ./tools/build-link/probe
	@test "$$(go env GOHOSTOS)" = windows || { \
		echo "build-link runs only on a Windows host with Hyper-V (hyperv builds);" \
			"make test and make lint run on any host" >&2; \
		exit 2; }
	dist/build-link.exe -dist dist $(if $(BUILD_LINK_OUT),-out $(BUILD_LINK_OUT)) \
		$(if $(BUILD_LINK_NETWORK),-network $(BUILD_LINK_NETWORK))

# Moves the pin, the only way it moves: make pin-core CORE_TAG=v0.7.0.
pin-core:
	@sh .github/scripts/core-tag.sh "$(CORE_TAG)"
	go get $(CORE)@$(CORE_TAG)
	go mod tidy

test:
	go test ./...

# The one test that reaches the network: the default image's link.
test-live:
	go test -tags live -run '^TestLive' ./internal/hyperv

lint:
	@test -z "$$(gofmt -l .)" || { echo "gofmt: not formatted:"; gofmt -l .; exit 1; }
	go vet ./...
	$(GOLANGCI_LINT) run
	sh .github/scripts/module-check.sh
