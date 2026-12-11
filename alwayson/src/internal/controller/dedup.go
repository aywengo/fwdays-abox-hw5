package controller

import (
	"sync"
	"time"
)

// Clock provides the current time. Tests inject a manual clock.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

const (
	recordEvent   = "event"
	recordSummary = "summary"

	defaultDedupWindow  = 5 * time.Minute
	defaultDedupMaxKeys = 10000
)

// dedupKey identifies a logical Event across object updates and across
// distinct Event objects that describe the same thing.
type dedupKey struct {
	typ                 string
	reason              string
	involvedKind        string
	involvedNamespace   string
	involvedName        string
	note                string
	reportingController string
}

func dedupKeyOf(s Summary) dedupKey {
	return dedupKey{
		typ:                 s.Type,
		reason:              s.Reason,
		involvedKind:        s.InvolvedKind,
		involvedNamespace:   s.InvolvedNamespace,
		involvedName:        s.InvolvedName,
		note:                s.Message,
		reportingController: s.ReportingController,
	}
}

type logRecord struct {
	kind      string
	summary   Summary
	repeats   int
	firstSeen time.Time
	lastSeen  time.Time
}

type dedupEntry struct {
	firstSeen  time.Time
	lastSeen   time.Time
	suppressed int
	last       Summary
}

type deduper struct {
	mu      sync.Mutex
	clock   Clock
	window  time.Duration
	maxKeys int
	entries map[dedupKey]*dedupEntry
}

func newDeduper(clock Clock, window time.Duration, maxKeys int) *deduper {
	if clock == nil {
		clock = realClock{}
	}
	if window <= 0 {
		window = defaultDedupWindow
	}
	if maxKeys <= 0 {
		maxKeys = defaultDedupMaxKeys
	}
	return &deduper{
		clock:   clock,
		window:  window,
		maxKeys: maxKeys,
		entries: make(map[dedupKey]*dedupEntry),
	}
}

func summaryRecord(e *dedupEntry) logRecord {
	return logRecord{
		kind:      recordSummary,
		summary:   e.last,
		repeats:   e.suppressed,
		firstSeen: e.firstSeen,
		lastSeen:  e.lastSeen,
	}
}

// observe records an add or update. It returns any summary that must be
// logged because the previous window has expired, followed by a first-
// occurrence record when this event opens a new window.
func (d *deduper) observe(s Summary) []logRecord {
	now := d.clock.Now()
	k := dedupKeyOf(s)

	d.mu.Lock()
	defer d.mu.Unlock()

	e, ok := d.entries[k]
	if ok && now.Sub(e.firstSeen) < d.window {
		e.lastSeen = now
		e.suppressed++
		e.last = s
		return nil
	}

	var out []logRecord
	if ok && e.suppressed > 0 {
		out = append(out, summaryRecord(e))
		delete(d.entries, k)
	} else if ok {
		delete(d.entries, k)
	}

	out = append(out, d.evictToCapLocked(now)...)
	d.entries[k] = &dedupEntry{firstSeen: now, lastSeen: now, last: s}
	out = append(out, logRecord{kind: recordEvent, summary: s})
	return out
}

// flushKey emits a pending summary for k, if any, and forgets the key.
func (d *deduper) flushKey(s Summary) []logRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := dedupKeyOf(s)
	e, ok := d.entries[k]
	if !ok {
		return nil
	}
	delete(d.entries, k)
	if e.suppressed == 0 {
		return nil
	}
	return []logRecord{summaryRecord(e)}
}

// sweep emits summaries for windows that have expired and drops idle keys.
func (d *deduper) sweep() []logRecord {
	now := d.clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sweepLocked(now)
}

// flush emits summaries for every key that still has suppressed repeats
// and clears the table. Used on shutdown.
func (d *deduper) flush() []logRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []logRecord
	for k, e := range d.entries {
		if e.suppressed > 0 {
			out = append(out, summaryRecord(e))
		}
		delete(d.entries, k)
	}
	return out
}

func (d *deduper) sweepLocked(now time.Time) []logRecord {
	var out []logRecord
	idleLimit := 2 * d.window
	for k, e := range d.entries {
		if now.Sub(e.firstSeen) >= d.window {
			if e.suppressed > 0 {
				out = append(out, summaryRecord(e))
			}
			delete(d.entries, k)
			continue
		}
		if now.Sub(e.lastSeen) >= idleLimit {
			delete(d.entries, k)
		}
	}
	return out
}

func (d *deduper) evictToCapLocked(now time.Time) []logRecord {
	out := d.sweepLocked(now)
	for len(d.entries) >= d.maxKeys {
		var (
			oldest     dedupKey
			oldestTime time.Time
			found      bool
		)
		for k, e := range d.entries {
			if !found || e.lastSeen.Before(oldestTime) {
				oldest, oldestTime, found = k, e.lastSeen, true
			}
		}
		if !found {
			break
		}
		e := d.entries[oldest]
		if e.suppressed > 0 {
			out = append(out, summaryRecord(e))
		}
		delete(d.entries, oldest)
	}
	return out
}

func (d *deduper) len() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.entries)
}
