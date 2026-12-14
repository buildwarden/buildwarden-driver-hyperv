package service

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/buildwarden/buildwarden-driver-hyperv/internal/service/protocol"
)

// The identifiers of the service's entries in the Application event log.
const (
	EventStarted        = 1
	EventStopped        = 2
	EventListenFailed   = 3
	EventOperation      = 10
	EventOperationsMore = 11
	EventRefusals       = 12
	EventDropped        = 13
	EventEnded          = 14
)

// maxOperationEntries is how many operations are logged in one minute; the
// rest of that minute are counted in one entry.
const maxOperationEntries = 60

// Sink is where the service's log entries go: the Application event log on
// Windows. Each entry is one string, already made inert.
type Sink interface {
	Info(id uint32, text string)
	Warning(id uint32, text string)
	Error(id uint32, text string)
}

// LogText makes text inert for the event log, where an entry is one
// insertion string: control characters are removed, as in a response's
// message, and a percent sign, which the log would expand, becomes its
// full-width form.
func LogText(text string) string {
	return strings.ReplaceAll(protocol.CleanText(text), "%", "％")
}

// journal writes the service's entries, at a bounded rate: at most
// maxOperationEntries operations a minute with one entry that counts the
// rest, and the refused requests as one entry a minute that counts each
// error code and carries none of their text. A ping is not logged.
type journal struct {
	sink Sink
	now  func() time.Time

	mu       sync.Mutex
	window   time.Time
	ops      int
	more     int
	refusals map[string]int
}

func newJournal(sink Sink, now func() time.Time) *journal {
	return &journal{sink: sink, now: now, window: now(), refusals: map[string]int{}}
}

func (j *journal) info(id uint32, text string)    { j.sink.Info(id, LogText(text)) }
func (j *journal) warning(id uint32, text string) { j.sink.Warning(id, LogText(text)) }

// roll writes the minute's counted entries once the minute is over, or at
// once when force is set, as the service stops.
func (j *journal) roll(force bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.rollLocked(force)
}

func (j *journal) rollLocked(force bool) {
	now := j.now()
	if !force && now.Sub(j.window) < time.Minute {
		return
	}
	if j.more > 0 {
		j.warning(EventOperationsMore, fmt.Sprintf(
			"%d more operations in the last minute were not logged", j.more))
	}
	if len(j.refusals) > 0 {
		codes := make([]string, 0, len(j.refusals))
		for code := range j.refusals {
			codes = append(codes, code)
		}
		sort.Strings(codes)
		parts := make([]string, len(codes))
		for i, code := range codes {
			parts[i] = fmt.Sprintf("%s %d", code, j.refusals[code])
		}
		j.warning(EventRefusals, "refused requests in the last minute: "+
			strings.Join(parts, ", "))
	}
	j.window, j.ops, j.more, j.refusals = now, 0, 0, map[string]int{}
}

// refusal counts one refused request by its code.
func (j *journal) refusal(code string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.rollLocked(false)
	j.refusals[code]++
}

// operation logs one operation's entry, or counts it past the minute's cap.
func (j *journal) operation(id uint32, text string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.rollLocked(false)
	if j.ops >= maxOperationEntries {
		j.more++
		return
	}
	j.ops++
	j.info(id, text)
}

func list(names []string) string {
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ", ")
}

// entry is an operation's line: the operation, the build ID, what it made,
// found, removed and did not remove, how it ended and the time it took.
func (rec *record) entry(refusal *protocol.Error, took time.Duration) string {
	outcome := "ok"
	if refusal != nil {
		outcome = refusal.Code + ": " + refusal.Message
	}
	return fmt.Sprintf(
		"%s for build %s: %s; made: %s; found: %s; removed: %s; not removed: %s; took %s",
		rec.op, rec.buildID, outcome, list(rec.made), list(rec.found), list(rec.removed),
		list(rec.notRemoved), took.Round(time.Millisecond))
}
