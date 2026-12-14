# The service's build. test and lint honour GOOS; build always writes the
# Windows binary, the only one there is.

GOLANGCI_LINT ?= golangci-lint

.PHONY: build test lint

# dist/warden-hyperv-service.exe for windows/amd64, without cgo, from any
# system. It sets no version: the binary says dev.
build: export GOOS = windows
build: export GOARCH = amd64
build: export CGO_ENABLED = 0
build:
	go build -o dist/warden-hyperv-service.exe ./cmd/warden-hyperv-service

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l .)" || { echo "gofmt: not formatted:"; gofmt -l .; exit 1; }
	go vet ./...
	$(GOLANGCI_LINT) run
