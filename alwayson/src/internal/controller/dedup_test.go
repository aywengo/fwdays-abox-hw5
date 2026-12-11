package controller

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newManualClock(now time.Time) *manualClock {
	return &manualClock{now: now}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func warningPull(count int32) *eventsv1.Event {
	ev := sampleEvent("Warning", "Failed", "Error: ErrImagePull")
	ev.ReportingController = "kubelet"
	ev.Name = "ate-api-server-656b49548f-fjbn6.18ed1e5470a9bf5f"
	ev.Namespace = "ate-system"
	ev.Regarding.Kind = "Pod"
	ev.Regarding.Namespace = "ate-system"
	ev.Regarding.Name = "ate-api-server-656b49548f-fjbn6"
	ev.Series = &eventsv1.EventSeries{Count: count}
	return ev
}

func newDedupController(clock *manualClock, buf *bytes.Buffer, window time.Duration) *Controller {
	log := zerolog.New(buf).Level(zerolog.DebugLevel)
	if window <= 0 {
		window = 5 * time.Minute
	}
	return New(fake.NewSimpleClientset(), Options{
		Dedup:        true,
		DedupWindow:  window,
		DedupMaxKeys: 10000,
		Clock:        clock,
	}, log)
}

func eventLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	return parseAllLogs(t, buf.Bytes())
}

func parseAllLogs(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var out []map[string]any
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		out = append(out, parseLog(t, line))
	}
	return out
}

func numField(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return -1
	}
}

func TestDedupSuppressesRepeatsWithinWindow(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	var buf bytes.Buffer
	c := newDedupController(clock, &buf, 5*time.Minute)

	c.onAdd(warningPull(1))
	clock.Advance(time.Minute)
	c.onUpdate(nil, warningPull(2))
	clock.Advance(time.Minute)
	c.onUpdate(nil, warningPull(3))

	lines := eventLines(t, &buf)
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 first occurrence; log=%s", len(lines), buf.String())
	}
	if numField(lines[0], "count") != 1 || lines[0]["reason"] != "Failed" {
		t.Fatalf("first line: %v", lines[0])
	}
	if lines[0]["message"] != "Error: ErrImagePull" {
		t.Fatalf("message = %v", lines[0]["message"])
	}
}

func TestDedupSummaryAfterWindow(t *testing.T) {
	start := time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC)
	clock := newManualClock(start)
	var buf bytes.Buffer
	c := newDedupController(clock, &buf, 5*time.Minute)

	c.onAdd(warningPull(1))
	clock.Advance(time.Minute)
	c.onUpdate(nil, warningPull(2))
	clock.Advance(time.Minute)
	c.onUpdate(nil, warningPull(4))

	buf.Reset()
	clock.Advance(2 * time.Minute) // 4m after first: still in window
	c.emitAll(c.deduper.sweep())
	if got := eventLines(t, &buf); len(got) != 0 {
		t.Fatalf("summary before window expired: %v", got)
	}

	clock.Advance(time.Minute) // 5m after first
	c.emitAll(c.deduper.sweep())
	lines := eventLines(t, &buf)
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 summary; log=%s", len(lines), buf.String())
	}
	sum := lines[0]
	if sum["message"] != "event repeats" {
		t.Fatalf("message = %v, want event repeats", sum["message"])
	}
	if sum["level"] != "warn" {
		t.Fatalf("level = %v, want warn", sum["level"])
	}
	if numField(sum, "count") != 4 {
		t.Fatalf("count = %d, want 4", numField(sum, "count"))
	}
	if numField(sum, "repeats") != 2 {
		t.Fatalf("repeats = %d, want 2", numField(sum, "repeats"))
	}
	if sum["reason"] != "Failed" || sum["involved.name"] != "ate-api-server-656b49548f-fjbn6" {
		t.Fatalf("summary identity: %v", sum)
	}
	if sum["first_seen"] == nil || sum["last_seen"] == nil {
		t.Fatalf("missing first_seen/last_seen: %v", sum)
	}
}

func TestDedupReappearAfterWindowEmitsSummaryThenFirst(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	var buf bytes.Buffer
	c := newDedupController(clock, &buf, 5*time.Minute)

	c.onAdd(warningPull(1))
	clock.Advance(time.Minute)
	c.onUpdate(nil, warningPull(2))
	buf.Reset()
	clock.Advance(5 * time.Minute) // past window, no sweep
	c.onUpdate(nil, warningPull(3))

	lines := eventLines(t, &buf)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want summary + new first; log=%s", len(lines), buf.String())
	}
	if lines[0]["message"] != "event repeats" || numField(lines[0], "repeats") != 1 || numField(lines[0], "count") != 2 {
		t.Fatalf("summary: %v", lines[0])
	}
	if lines[1]["message"] != "Error: ErrImagePull" || numField(lines[1], "count") != 3 {
		t.Fatalf("new first: %v", lines[1])
	}
}

func TestDedupDistinctKeysNotMerged(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	var buf bytes.Buffer
	c := newDedupController(clock, &buf, 5*time.Minute)

	a := warningPull(1)
	c.onAdd(a)
	b := warningPull(1)
	b.Regarding.Name = "other-pod"
	b.Name = "other-pod.event"
	c.onAdd(b)
	c.onUpdate(nil, warningPull(2))

	lines := eventLines(t, &buf)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2 first occurrences; log=%s", len(lines), buf.String())
	}
	names := []string{lines[0]["involved.name"].(string), lines[1]["involved.name"].(string)}
	if names[0] == names[1] {
		t.Fatalf("expected distinct keys, got %v", names)
	}
}

func TestDedupOffLogsEveryUpdate(t *testing.T) {
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.DebugLevel)
	c := New(fake.NewSimpleClientset(), Options{Dedup: false}, log)

	c.onAdd(warningPull(1))
	c.onUpdate(nil, warningPull(2))
	c.onUpdate(nil, warningPull(3))

	lines := eventLines(t, &buf)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3; log=%s", len(lines), buf.String())
	}
	for i, want := range []int{1, 2, 3} {
		if numField(lines[i], "count") != want {
			t.Fatalf("line %d count = %d, want %d", i, numField(lines[i], "count"), want)
		}
		if lines[i]["message"] == "event repeats" {
			t.Fatalf("did not expect a summary with dedup off: %v", lines[i])
		}
	}
}

func TestDedupFlushOnShutdown(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.DebugLevel)
	c := New(fake.NewSimpleClientset(), Options{
		Dedup:       true,
		DedupWindow: 5 * time.Minute,
		Clock:       clock,
	}, log)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(buf.String(), "event cache synced") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for Start; log=%s", buf.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	c.onAdd(warningPull(1))
	c.onUpdate(nil, warningPull(2))
	c.onUpdate(nil, warningPull(5))
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	var summary map[string]any
	for _, line := range eventLines(t, &buf) {
		if line["message"] == "event repeats" {
			summary = line
		}
	}
	if summary == nil {
		t.Fatalf("expected shutdown summary; log=%s", buf.String())
	}
	if numField(summary, "repeats") != 2 || numField(summary, "count") != 5 {
		t.Fatalf("summary: %v", summary)
	}
	if !strings.Contains(buf.String(), "shutdown requested") {
		t.Fatalf("expected shutdown log; log=%s", buf.String())
	}
}

func TestDedupSkipInfoNotTracked(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.DebugLevel)
	c := New(fake.NewSimpleClientset(), Options{
		SkipInfo:    true,
		Dedup:       true,
		DedupWindow: 5 * time.Minute,
		Clock:       clock,
	}, log)

	ev := sampleEvent("Normal", "Scheduled", "assigned to node")
	c.onAdd(ev)
	ev.DeprecatedCount = 2
	c.onAdd(ev)
	if c.deduper.len() != 0 {
		t.Fatalf("skipped info events should not be tracked, keys=%d", c.deduper.len())
	}
	clock.Advance(5 * time.Minute)
	c.emitAll(c.deduper.sweep())
	if got := strings.TrimSpace(buf.String()); got != "" {
		t.Fatalf("expected no logs, got %s", got)
	}

	c.onAdd(warningPull(1))
	c.onUpdate(nil, warningPull(2))
	if c.deduper.len() != 1 {
		t.Fatalf("warning should be tracked, keys=%d", c.deduper.len())
	}
}

func TestDedupMaxKeysEvictsWithSummary(t *testing.T) {
	clock := newManualClock(time.Date(2026, 12, 1, 11, 39, 0, 0, time.UTC))
	d := newDeduper(clock, 5*time.Minute, 1)

	first := Summarize("add", warningPull(1))
	got := d.observe(first)
	if len(got) != 1 || got[0].kind != recordEvent {
		t.Fatalf("first observe: %+v", got)
	}
	second := Summarize("update", warningPull(2))
	if recs := d.observe(second); len(recs) != 0 {
		t.Fatalf("expected suppress, got %+v", recs)
	}

	otherEv := warningPull(1)
	otherEv.Regarding.Name = "other-pod"
	other := Summarize("add", otherEv)
	recs := d.observe(other)
	if len(recs) != 2 {
		t.Fatalf("want evicted summary + new first, got %+v", recs)
	}
	if recs[0].kind != recordSummary || recs[0].repeats != 1 || recs[0].summary.Count != 2 {
		t.Fatalf("evicted summary: %+v", recs[0])
	}
	if recs[1].kind != recordEvent || recs[1].summary.InvolvedName != "other-pod" {
		t.Fatalf("new first: %+v", recs[1])
	}
	if d.len() != 1 {
		t.Fatalf("keys = %d, want 1", d.len())
	}
}
