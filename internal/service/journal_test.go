package service

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Refusals are counted into one entry a minute and operations capped,
// against a clock the test moves.
func TestJournalRates(t *testing.T) {
	t.Parallel()
	sink := &memSink{}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	j := newJournal(sink, func() time.Time { return now })

	for range 3 {
		j.refusal("bad_request")
	}
	j.refusal("invalid_build_id")
	for i := range maxOperationEntries + 5 {
		j.operation(EventOperation, fmt.Sprintf("operation %d", i))
	}
	j.roll(false)
	if n := len(sink.with(EventOperation)); n != maxOperationEntries {
		t.Errorf("%d operations were logged in one minute", n)
	}
	if len(sink.with(EventRefusals)) != 0 || len(sink.with(EventOperationsMore)) != 0 {
		t.Errorf("a counted entry was written before the minute ended: %v", sink.entries)
	}

	now = now.Add(time.Minute)
	j.roll(false)
	refusals, more := sink.with(EventRefusals), sink.with(EventOperationsMore)
	if len(refusals) != 1 || !strings.HasSuffix(refusals[0],
		"refused requests in the last minute: bad_request 3, invalid_build_id 1") {
		t.Errorf("refusals: %v", refusals)
	}
	if len(more) != 1 || !strings.Contains(more[0], "5 more operations") {
		t.Errorf("operations past the cap: %v", more)
	}

	// The next minute starts from nothing.
	j.operation(EventOperation, "one more")
	now = now.Add(time.Minute)
	j.roll(false)
	if len(sink.with(EventRefusals)) != 1 || len(sink.with(EventOperationsMore)) != 1 ||
		len(sink.with(EventOperation)) != maxOperationEntries+1 {
		t.Errorf("the second minute wrote %v", sink.entries[maxOperationEntries:])
	}
}

// Text from the host is made inert before it is logged.
func TestLogTextIsInert(t *testing.T) {
	t.Parallel()
	got := LogText("New-VMSwitch failed: %1 %%2\r\nat line\x00 3\x1b[0m")
	want := "New-VMSwitch failed: \uff051 \uff05\uff052  at line 3[0m"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	sink := &memSink{}
	j := newJournal(sink, time.Now)
	j.operation(EventOperation, "the host said 100%\n")
	if e := sink.entries[0]; strings.ContainsAny(e, "%\n") {
		t.Errorf("the entry is %q", e)
	}
}
