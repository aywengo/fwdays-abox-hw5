package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
)

func TestSummarizeUsesSeriesCount(t *testing.T) {
	ev := sampleEvent("Warning", "Failed", "pull failed")
	ev.Series = &eventsv1.EventSeries{Count: 4}
	ev.DeprecatedCount = 1

	s := Summarize("update", ev)
	if s.Count != 4 {
		t.Fatalf("Count = %d, want 4 (series)", s.Count)
	}
	if s.Type != "Warning" || s.Reason != "Failed" || s.Message != "pull failed" {
		t.Fatalf("unexpected summary: %+v", s)
	}
	if s.InvolvedKind != "Pod" || s.InvolvedNamespace != "default" || s.InvolvedName != "web-0" {
		t.Fatalf("involved object = %s/%s/%s", s.InvolvedKind, s.InvolvedNamespace, s.InvolvedName)
	}
}

func TestSummarizeFallsBackToDeprecatedCount(t *testing.T) {
	ev := sampleEvent("Normal", "Started", "container started")
	ev.DeprecatedCount = 7
	s := Summarize("add", ev)
	if s.Count != 7 {
		t.Fatalf("Count = %d, want 7", s.Count)
	}
}

func TestLogLevels(t *testing.T) {
	tests := []struct {
		name  string
		op    string
		typ   string
		level string
	}{
		{name: "warning add is warn", op: "add", typ: "Warning", level: "warn"},
		{name: "warning update is warn", op: "update", typ: "Warning", level: "warn"},
		{name: "normal add is info", op: "add", typ: "Normal", level: "info"},
		{name: "normal update is debug", op: "update", typ: "Normal", level: "debug"},
		{name: "normal delete is debug", op: "delete", typ: "Normal", level: "debug"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := zerolog.New(&buf).Level(zerolog.DebugLevel)
			c := New(fake.NewSimpleClientset(), Options{}, log)
			ev := sampleEvent(tt.typ, "BackOff", "back-off restarting")
			switch tt.op {
			case "add":
				c.onAdd(ev)
			case "update":
				c.onUpdate(nil, ev)
			case "delete":
				c.onDelete(ev)
			}
			got := parseLog(t, buf.Bytes())
			if got["level"] != tt.level {
				t.Fatalf("level = %v, want %s; log=%s", got["level"], tt.level, buf.String())
			}
			if got["reason"] != "BackOff" {
				t.Fatalf("reason = %v", got["reason"])
			}
			if got["involved.kind"] != "Pod" || got["involved.name"] != "web-0" {
				t.Fatalf("involved fields missing: %v", got)
			}
			if got["note"] != "back-off restarting" {
				t.Fatalf("note = %v", got["note"])
			}
			if got["op"] != tt.op {
				t.Fatalf("op = %v, want %s", got["op"], tt.op)
			}
		})
	}
}

func TestDeleteTombstone(t *testing.T) {
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.DebugLevel)
	c := New(fake.NewSimpleClientset(), Options{}, log)
	c.onDelete(cache.DeletedFinalStateUnknown{Key: "default/e1", Obj: sampleEvent("Warning", "Killing", "stopping container")})
	got := parseLog(t, buf.Bytes())
	if got["reason"] != "Killing" || got["level"] != "warn" {
		t.Fatalf("unexpected log: %s", buf.String())
	}
}

func TestIgnoreUnexpectedType(t *testing.T) {
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.DebugLevel)
	c := New(fake.NewSimpleClientset(), Options{}, log)
	c.onAdd("not-an-event")
	if !strings.Contains(buf.String(), "ignoring unexpected add object") {
		t.Fatalf("expected ignore log, got %q", buf.String())
	}
}

func TestStartSyncsWithFakeClientset(t *testing.T) {
	client := fake.NewSimpleClientset()
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.InfoLevel)
	c := New(client, Options{Namespace: "default"}, log)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	ev := sampleEvent("Normal", "Scheduled", "assigned to node")
	if _, err := client.EventsV1().Events("default").Create(ctx, ev, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create event: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), `"reason":"Scheduled"`) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for informer to log created event; log=%s", buf.String())
}

func sampleEvent(typ, reason, note string) *eventsv1.Event {
	return &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-0." + reason,
			Namespace: "default",
		},
		Type:                typ,
		Reason:              reason,
		Note:                note,
		Action:              "Test",
		ReportingController: "alwayson-test",
		Regarding: corev1.ObjectReference{
			Kind:      "Pod",
			Namespace: "default",
			Name:      "web-0",
		},
	}
}

func parseLog(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	line := bytes.TrimSpace(raw)
	if i := bytes.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("json: %v; log=%s", err, raw)
	}
	return m
}

func TestShouldLogSkipInfo(t *testing.T) {
	normalAdd := Summarize("add", sampleEvent("Normal", "Started", "ok"))
	normalUpdate := Summarize("update", sampleEvent("Normal", "Started", "ok"))
	normalDelete := Summarize("delete", sampleEvent("Normal", "Started", "ok"))
	warningAdd := Summarize("add", sampleEvent("Warning", "Failed", "boom"))
	warningUpdate := Summarize("update", sampleEvent("Warning", "Failed", "boom"))

	if !shouldLog(normalAdd, false) {
		t.Fatal("skip-info off should log Normal add")
	}
	if shouldLog(normalAdd, true) {
		t.Fatal("skip-info on should drop Normal add (info)")
	}
	if !shouldLog(normalUpdate, true) {
		t.Fatal("skip-info on should still log Normal update (debug)")
	}
	if !shouldLog(normalDelete, true) {
		t.Fatal("skip-info on should still log Normal delete (debug)")
	}
	if !shouldLog(warningAdd, true) || !shouldLog(warningUpdate, true) {
		t.Fatal("skip-info on should still log Warning events")
	}
}

func TestSkipInfoHandlers(t *testing.T) {
	tests := []struct {
		name    string
		skip    bool
		op      string
		typ     string
		wantLog bool
		level   string
	}{
		{name: "skip off logs normal add", skip: false, op: "add", typ: "Normal", wantLog: true, level: "info"},
		{name: "skip on drops normal add", skip: true, op: "add", typ: "Normal", wantLog: false},
		{name: "skip on logs warning add", skip: true, op: "add", typ: "Warning", wantLog: true, level: "warn"},
		{name: "skip on logs warning update", skip: true, op: "update", typ: "Warning", wantLog: true, level: "warn"},
		{name: "skip on logs normal update", skip: true, op: "update", typ: "Normal", wantLog: true, level: "debug"},
		{name: "skip on logs normal delete", skip: true, op: "delete", typ: "Normal", wantLog: true, level: "debug"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := zerolog.New(&buf).Level(zerolog.DebugLevel)
			c := New(fake.NewSimpleClientset(), Options{SkipInfo: tt.skip}, log)
			ev := sampleEvent(tt.typ, "BackOff", "back-off restarting")
			switch tt.op {
			case "add":
				c.onAdd(ev)
			case "update":
				c.onUpdate(nil, ev)
			case "delete":
				c.onDelete(ev)
			}
			got := strings.TrimSpace(buf.String())
			if !tt.wantLog {
				if got != "" {
					t.Fatalf("expected no event log, got %q", got)
				}
				return
			}
			fields := parseLog(t, buf.Bytes())
			if fields["level"] != tt.level {
				t.Fatalf("level = %v, want %s; log=%s", fields["level"], tt.level, got)
			}
			if fields["reason"] != "BackOff" {
				t.Fatalf("reason = %v", fields["reason"])
			}
		})
	}
}

func TestSkipInfoDoesNotHideLifecycleLogs(t *testing.T) {
	client := fake.NewSimpleClientset()
	var buf bytes.Buffer
	log := zerolog.New(&buf).Level(zerolog.InfoLevel)
	c := New(client, Options{Namespace: "default", SkipInfo: true}, log)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.Contains(buf.String(), "event cache synced") {
		t.Fatalf("expected lifecycle info log, got %s", buf.String())
	}

	ev := sampleEvent("Normal", "Scheduled", "assigned to node")
	if _, err := client.EventsV1().Events("default").Create(ctx, ev, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create event: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), `"reason":"Scheduled"`) {
			t.Fatalf("skip-info should have dropped Normal add; log=%s", buf.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
