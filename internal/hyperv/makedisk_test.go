package hyperv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/buildlink"
)

// TestMakeDiskWritesRelayBootChannel: make-disk.sh names the stamp once, in
// a variable it both writes beside the disk and requires of an existing
// disk's stamp before calling the disk current, and that stamp is
// relayBootChannel.
func TestMakeDiskWritesRelayBootChannel(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "tools", "relay-disk", "make-disk.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	want := fmt.Sprintf("%s=%d", buildlink.StampKey, relayBootChannel)
	for _, w := range []string{`channel="` + want + `"`, `echo "$channel" >"$linkf"`,
		`[ "$link" = "$channel" ]`, filepath.Base(relayStampPath(relayDiskName)),
		relayDiskName} {
		if !strings.Contains(s, w) {
			t.Errorf("make-disk.sh lacks %q", w)
		}
	}
	if n := strings.Count(s, buildlink.StampKey+"="); n != 1 {
		t.Errorf("make-disk.sh names %s %d times, want once", buildlink.StampKey, n)
	}
}
