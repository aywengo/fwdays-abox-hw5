package usage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/triageagent-dev/alwayson/internal/xray"
)

func testTracker(t *testing.T, now *time.Time, mem Memory) *Tracker {
	t.Helper()
	if now.IsZero() {
		*now = time.Date(2026, 12, 1, 15, 4, 0, 0, time.UTC)
	}
	return New(Config{
		Defaults:  DefaultLimit(),
		Workspace: "trial",
		Memory:    mem,
		Location:  time.UTC,
		Now:       func() time.Time { return *now },
	})
}

func TestCallTimeoutStyleWindowsAndCaps(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 4, 0, 0, time.UTC)
	tr := New(Config{
		Defaults: Limit{RPM: 2, TPM: 1000, RPD: 5, TPD: 5000, RPH: 3, TPH: 0, VoiceMinPerDay: 1},
		Location: time.UTC,
		Now:      func() time.Time { return now },
	})
	model := "gemini-3.8-flash"
	if err := tr.Allow(model, ComponentChat); err != nil {
		t.Fatal(err)
	}
	tr.Record(Event{Model: model, Component: ComponentChat, Input: 100, Output: 50, Tokens: 150, Latency: 20 * time.Millisecond})
	tr.Record(Event{Model: model, Component: ComponentChat, Input: 100, Output: 50, Tokens: 150})
	err := tr.Allow(model, ComponentChat)
	if !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want rpm cap, got %v", err)
	}
	var capErr *CapError
	if !errors.As(err, &capErr) || capErr.Limit != "rpm" || capErr.Window != "minute" {
		t.Fatalf("cap = %+v", capErr)
	}
	if !strings.Contains(UserMessage(err), "model cap reached, resets at ") {
		t.Fatalf("user message = %q", UserMessage(err))
	}

	// Next minute: rpm resets, rph still counts 2.
	now = now.Add(time.Minute)
	if err := tr.Allow(model, ComponentChat); err != nil {
		t.Fatal(err)
	}
	tr.Record(Event{Model: model, Component: ComponentChat, Tokens: 10})
	if err := tr.Allow(model, ComponentChat); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want rph cap, got %v", err)
	}

	// Token cap.
	now = time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC) // new hour
	tr2 := New(Config{Defaults: Limit{TPM: 100, TPD: 0, RPM: 0, RPD: 0}, Location: time.UTC, Now: func() time.Time { return now }})
	tr2.Record(Event{Model: model, Component: ComponentReflection, Tokens: 100})
	if err := tr2.Allow(model, ComponentReflection); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want tpm cap, got %v", err)
	}

	// Daily request cap.
	now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := now
	tr3 := New(Config{Defaults: Limit{RPD: 2, RPM: 0, RPH: 0}, Location: time.UTC, Now: func() time.Time { return clock }})
	tr3.Record(Event{Model: model, Component: ComponentDecision, Tokens: 1})
	clock = clock.Add(2 * time.Hour)
	tr3.Record(Event{Model: model, Component: ComponentDecision, Tokens: 1})
	if err := tr3.Allow(model, ComponentDecision); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want rpd cap, got %v", err)
	}
	clock = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	if err := tr3.Allow(model, ComponentDecision); err != nil {
		t.Fatalf("new day should reset rpd: %v", err)
	}

	// Zero = unlimited.
	tr4 := New(Config{Defaults: Limit{}, Location: time.UTC, Now: func() time.Time { return now }})
	for i := 0; i < 50; i++ {
		if err := tr4.Allow(model, ComponentChat); err != nil {
			t.Fatal(err)
		}
		tr4.Record(Event{Model: model, Component: ComponentChat, Tokens: 10_000})
	}

	// Voice minutes/day.
	tr5 := New(Config{Defaults: Limit{VoiceMinPerDay: 1, RPM: 0, RPD: 0}, Location: time.UTC, Now: func() time.Time { return now }})
	tr5.RecordVoice(model, ComponentVoice, 30*time.Second)
	if err := tr5.AllowVoice(model, 0); err != nil {
		t.Fatal(err)
	}
	if err := tr5.AllowVoice(model, 40*time.Second); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want vpd cap with session time, got %v", err)
	}
}

func TestParseLimitsAndPrices(t *testing.T) {
	def, per, err := ParseLimits([]string{
		"default=rpm:10,tpd:1000",
		"gemini-3.8-flash=rpm:5,vpd:15,cpd:2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if def.RPM != 10 || def.TPD != 1000 || def.RPD != 500 {
		t.Fatalf("defaults should merge, got %+v", def)
	}
	flash := ResolveLimit("gemini-3.8-flash", def, per)
	if flash.RPM != 5 || flash.VoiceMinPerDay != 15 || flash.CostPerDay != 2 || flash.TPD != 1000 {
		t.Fatalf("per-model merge %+v", flash)
	}
	if _, _, err := ParseLimits([]string{"nolequals"}); err == nil {
		t.Fatal("want parse error")
	}
	prices, err := ParsePrices([]string{"gemini-3.8-flash=in:1,out:2,think:3,audio_min:0.5"})
	if err != nil {
		t.Fatal(err)
	}
	p := prices["gemini-3.8-flash"]
	if p.InputPer1M != 1 || p.OutputPer1M != 2 || p.ThinkPer1M != 3 || p.AudioPerMin != 0.5 {
		t.Fatalf("price %+v", p)
	}
}

func TestDailyCostCap(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tr := New(Config{
		Defaults:       Limit{RPM: 0, RPD: 0},
		DailyCostLimit: 0.001, // $0.001
		Prices:         map[string]Price{"m": {InputPer1M: 5, OutputPer1M: 5, ThinkPer1M: 5}},
		Location:       time.UTC,
		Now:            func() time.Time { return now },
	})
	// 200 tokens input at $5/1M = $0.001 exactly after one 200-token call? 200/1e6*5 = 0.001
	tr.Record(Event{Model: "m", Component: ComponentChat, Input: 200, Tokens: 200})
	if err := tr.Allow("m", ComponentChat); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("want cost cap, got %v", err)
	}
	snap := tr.Snapshot()
	if snap.DailyCostEstimateUSD <= 0 || !strings.Contains(snap.Note, "estimates") {
		t.Fatalf("snapshot cost/note: %+v", snap)
	}
}

type fakeMem struct {
	mu          sync.Mutex
	notes       map[string]xray.Note
	rememberErr error
	searchErr   error
	remembers   int
}

func (f *fakeMem) Remember(_ context.Context, text, title, typ, about, ttl string, extra map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rememberErr != nil {
		return f.rememberErr
	}
	if f.notes == nil {
		f.notes = map[string]xray.Note{}
	}
	key := extra["memory_key"]
	attrs := map[string]string{"type": typ, "about": about, "ttl": ttl, "title": title}
	for k, v := range extra {
		attrs[k] = v
	}
	// Simulate lookup-before-save: skip if statement_hash unchanged.
	if old, ok := f.notes[key]; ok && old.Attrs["statement_hash"] == extra["statement_hash"] {
		return nil
	}
	f.remembers++
	f.notes[key] = xray.Note{QN: "session//" + key, Title: title, Text: text, Attrs: attrs}
	return nil
}

func (f *fakeMem) SearchMemory(_ context.Context, _, attr string, _ int) ([]xray.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	var out []xray.Note
	for _, n := range f.notes {
		if attr == "" || n.Attrs["type"] == strings.TrimPrefix(attr, "type=") {
			cp := n
			out = append(out, cp)
		}
	}
	return out, nil
}

func TestFlushAndLoadFromMemory(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 30, 0, 0, time.UTC)
	mem := &fakeMem{}
	tr := New(Config{Defaults: DefaultLimit(), Workspace: "trial", Memory: mem, Location: time.UTC, Now: func() time.Time { return now }})
	tr.Record(Event{Model: "gemini-3.8-flash", Component: ComponentChat, Input: 10, Output: 20, Thinking: 5, Tokens: 35, Latency: time.Second})
	tr.Record(Event{Model: "gemini-3.8-flash", Component: ComponentReflection, Tokens: 7})
	if err := tr.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mem.remembers != 1 {
		t.Fatalf("first flush remembers=%d", mem.remembers)
	}
	if err := tr.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mem.remembers != 1 {
		t.Fatalf("unchanged flush should not remember again, got %d", mem.remembers)
	}

	// Restart: new tracker loads today's bucket, daily cap sees prior usage.
	tr2 := New(Config{
		Defaults:  Limit{RPD: 2, RPM: 0, RPH: 0},
		Workspace: "trial",
		Memory:    mem,
		Location:  time.UTC,
		Now:       func() time.Time { return now.Add(2 * time.Hour) },
	})
	if err := tr2.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := tr2.Allow("gemini-3.8-flash", ComponentChat); !errors.Is(err, ErrUsageCapped) {
		t.Fatalf("daily cap should survive restart, got %v", err)
	}
	snap := tr2.Snapshot()
	if len(snap.Models) != 1 || snap.Models[0].Windows["day"].Requests != 2 {
		t.Fatalf("loaded snapshot = %+v", snap)
	}
	// Hour window from the 15:00 bucket should be empty in the 17:00 hour,
	// but the 15:00 data is still in the day total.
	if snap.Models[0].Windows["hour"].Requests != 0 {
		t.Fatalf("current hour after restart at 17:00 should be 0, got %+v", snap.Models[0].Windows["hour"])
	}

	// X-ray down: still counts in memory, flush retries.
	mem.rememberErr = errors.New("x-ray down")
	tr.Record(Event{Model: "gemini-3.8-flash", Component: ComponentChat, Tokens: 1})
	if err := tr.Flush(context.Background()); err == nil {
		t.Fatal("want flush error")
	}
	mem.rememberErr = nil
	if err := tr.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mem.remembers != 2 {
		t.Fatalf("retry should write, remembers=%d", mem.remembers)
	}

	// Search failure on load is non-fatal.
	mem.searchErr = errors.New("no search")
	tr3 := New(Config{Memory: mem, Workspace: "trial", Location: time.UTC, Now: func() time.Time { return now }})
	if err := tr3.Load(context.Background()); err == nil {
		t.Fatal("want load error")
	}
	if err := tr3.Allow("gemini-3.8-flash", ComponentChat); err != nil {
		t.Fatalf("tracker must stay usable: %v", err)
	}
}

func TestSnapshotJSON(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	tr := New(Config{Defaults: DefaultLimit(), Location: time.UTC, Now: func() time.Time { return now }})
	tr.Record(Event{Model: "m", Component: ComponentChat, Tokens: 9})
	b, err := json.Marshal(tr.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"models"`) || !strings.Contains(string(b), `"windows"`) {
		t.Fatalf("json = %s", b)
	}
}
