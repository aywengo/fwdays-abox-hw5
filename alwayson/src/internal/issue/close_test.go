package issue

import (
	"testing"
	"time"
)

func TestCloseAndMerge(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s := NewStore()
	k1 := Key{Service: "api", Reason: "BackOff", InvolvedName: "a"}
	k2 := Key{Service: "api", Reason: "BackOff", InvolvedName: "b"}
	a, _ := s.OpenOrAppend(k1, "ws", ServiceInfo{}, EventRef{EventName: "e1"}, Warning, now)
	b, _ := s.OpenOrAppend(k2, "ws", ServiceInfo{}, EventRef{EventName: "e2"}, Warning, now)
	src, dst, ok := s.Merge(a.ID, b.ID, now)
	if !ok || StatusOf(src) != StatusClosed || src.CloseReason != "merged into "+b.ID || len(dst.Events) != 2 {
		t.Fatalf("merge = %+v %+v %v", src, dst, ok)
	}
	if _, _, ok := s.Merge(a.ID, b.ID, now); ok {
		t.Fatal("merging a closed issue must fail")
	}
	c, ok := s.Close(b.ID, "recovered", now)
	if !ok || StatusOf(c) != StatusClosed || c.CloseReason != "recovered" {
		t.Fatalf("close = %+v %v", c, ok)
	}
	if _, ok := s.Close(b.ID, "again", now); ok {
		t.Fatal("closing twice must fail")
	}
	// A new event with the closed key opens a fresh issue.
	n, isNew := s.OpenOrAppend(k2, "ws", ServiceInfo{}, EventRef{EventName: "e3"}, Warning, now)
	if !isNew || n.ID == b.ID {
		t.Fatalf("expected a fresh issue, got %+v new=%v", n, isNew)
	}
}
