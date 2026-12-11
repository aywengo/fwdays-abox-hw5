package filter

import (
	"encoding/json"
	"testing"
	"time"
)

func TestStringsUnmarshal(t *testing.T) {
	var s Strings
	if err := json.Unmarshal([]byte(`"open,closed"`), &s); err != nil || len(s) != 2 || s[0] != "open" {
		t.Fatalf("csv: %+v err=%v", s, err)
	}
	s = nil
	if err := json.Unmarshal([]byte(`["a","b"]`), &s); err != nil || len(s) != 2 {
		t.Fatalf("array: %+v err=%v", s, err)
	}
}

func TestParseStatusDefaultOpen(t *testing.T) {
	got, err := ParseStatus(nil, true)
	if err != nil || len(got) != 1 || got[0] != StatusOpen {
		t.Fatalf("default: %v %v", got, err)
	}
	got, err = ParseStatus(Strings{"any"}, true)
	if err != nil || got != nil {
		t.Fatalf("any: %v %v", got, err)
	}
	got, err = ParseStatus(Strings{"closed", "open"}, false)
	if err != nil || len(got) != 2 {
		t.Fatalf("list: %v %v", got, err)
	}
	if _, err := ParseStatus(Strings{"nope"}, true); err == nil {
		t.Fatal("expected invalid status")
	}
}

func TestParseDurationAndTimeWindow(t *testing.T) {
	d, ok := ParseDuration("7d")
	if !ok || d != 7*24*time.Hour {
		t.Fatalf("7d = %v", d)
	}
	d, ok = ParseDuration("1w")
	if !ok || d != 7*24*time.Hour {
		t.Fatalf("1w = %v", d)
	}
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	q, err := ParseTimeWindow("15m", "", "", "UTC", "", now, time.UTC, []string{"last_seen"}, "last_seen")
	if err != nil || !q.Since.Equal(now.Add(-15*time.Minute)) {
		t.Fatalf("since 15m: %+v err=%v", q, err)
	}
	q, err = ParseTimeWindow("", "", "2026-12-01", "Europe/London", "last_seen", now, time.UTC, []string{"last_seen"}, "last_seen")
	if err != nil {
		t.Fatal(err)
	}
	if !q.UntilExcl || q.Since.Hour() != 0 || q.Until.Sub(q.Since) != 24*time.Hour {
		t.Fatalf("date window: since=%v until=%v excl=%v", q.Since, q.Until, q.UntilExcl)
	}
	mid := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if !q.AcceptsTime(mid) || q.AcceptsTime(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("date membership")
	}
	if _, err := ParseTimeWindow("nope", "", "", "", "", now, time.UTC, []string{"last_seen"}, "last_seen"); err == nil {
		t.Fatal("bad since")
	}
	if _, err := ParseTimeWindow("", "", "2026-13-01", "UTC", "", now, time.UTC, []string{"last_seen"}, "last_seen"); err == nil {
		t.Fatal("bad date")
	}
}

func TestPageAndSort(t *testing.T) {
	in := []int{1, 2, 3, 4, 5}
	got, total, next := Page(in, 2, 2)
	if total != 5 || next != 4 || len(got) != 2 || got[0] != 3 {
		t.Fatalf("page: %v total=%d next=%d", got, total, next)
	}
	got, total, next = Page(in, 2, 4)
	if next != 0 || len(got) != 1 || got[0] != 5 {
		t.Fatalf("last page: %v next=%d", got, next)
	}
	keys, err := ParseSort("severity:desc,last_seen:asc", []string{"severity", "last_seen"}, nil)
	if err != nil || len(keys) != 2 || !keys[0].Desc || keys[1].Desc {
		t.Fatalf("sort: %+v err=%v", keys, err)
	}
}
