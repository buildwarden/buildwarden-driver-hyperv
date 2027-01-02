//go:build !executor

package executor

// embedded is empty in a build without the executor tag: go vet, lint and
// the tests need no executor file, and such a driver refuses run.
var embedded []byte
