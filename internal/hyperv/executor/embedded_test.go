//go:build executor

package executor

import "testing"

// The tagged build carries an executor that names the core version it was
// built from. CI's build job runs this after make executor, and compares
// the version with the pin itself.
func TestEmbedded(t *testing.T) {
	data, err := Bytes()
	if err != nil || len(data) == 0 {
		t.Fatalf("Bytes() = %d bytes, %v", len(data), err)
	}
	if Version() == "" {
		t.Error("Version() is empty: the embedded file names no core version")
	}
}
