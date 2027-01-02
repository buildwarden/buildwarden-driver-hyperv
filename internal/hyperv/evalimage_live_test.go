//go:build live

package hyperv

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestLiveDefaultImageResolves checks the registry's default link against
// Microsoft's real endpoint with a HEAD request only (nothing is downloaded):
// it must land on a Microsoft host and name a VHDX. It needs the network,
// so it is behind the build tag live: make test-live runs it.
func TestLiveDefaultImageResolves(t *testing.T) {
	spec, _ := LookupEvalImage(DefaultEvalImage)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := resolveRemote(ctx, spec.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s -> %s (%d bytes, ETag %s, Last-Modified %s)",
		spec.URL, r.URL, r.Size, r.ETag, r.LastModified)
	if !strings.HasSuffix(strings.ToLower(r.Host), officialHostSuffix) {
		t.Errorf("resolved host %q is not a Microsoft host", r.Host)
	}
	if gen, err := diskGeneration(r.Name); err != nil || gen != 2 || r.Size <= 0 {
		t.Errorf("resolved %q (gen %d, %d bytes, %v), want a sized Gen2 VHDX",
			r.Name, gen, r.Size, err)
	}
}
