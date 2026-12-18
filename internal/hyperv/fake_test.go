package hyperv

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeProv is a Provisioner that does nothing and counts the lifecycle
// calls; a test embeds it and replaces what it plays.
type fakeProv struct {
	createRelay atomic.Int32
	start       atomic.Int32
	remove      atomic.Int32
	notes       map[string]string
}

func (f *fakeProv) CreateVM(context.Context, VMSpec) error { return nil }
func (f *fakeProv) CreateRelayVM(context.Context, RelayVMSpec) error {
	f.createRelay.Add(1)
	return nil
}
func (f *fakeProv) StartOnSegment(context.Context, string, string, string) error {
	f.start.Add(1)
	return nil
}
func (f *fakeProv) StartVM(context.Context, string) error { f.start.Add(1); return nil }
func (f *fakeProv) StopVM(context.Context, string) error  { return nil }
func (f *fakeProv) RemoveVM(context.Context, string) error {
	f.remove.Add(1)
	return nil
}
func (f *fakeProv) CreateDiffDisk(context.Context, string, string) error { return nil }
func (f *fakeProv) VMState(context.Context, string) (string, error)      { return "Off", nil }
func (f *fakeProv) GuestKVP(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (f *fakeProv) DisksInUse(context.Context) ([]string, error)      { return nil, nil }
func (f *fakeProv) ListVMs(context.Context, string) ([]string, error) { return nil, nil }
func (f *fakeProv) RelayNotes(context.Context) (map[string]string, error) {
	return f.notes, nil
}

// testStores holds each test's store, so a test and its helpers share one.
var testStores sync.Map

// testStore is the test's own store, in a fresh directory.
func testStore(t *testing.T) store {
	t.Helper()
	if v, ok := testStores.Load(t); ok {
		if s, ok := v.(store); ok {
			return s
		}
	}
	s := store{dir: t.TempDir(), source: "default"}
	testStores.Store(t, s)
	t.Cleanup(func() { testStores.Delete(t) })
	return s
}
