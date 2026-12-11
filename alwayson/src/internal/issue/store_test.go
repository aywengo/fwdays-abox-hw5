package issue

import (
	"testing"
	"time"
)

func TestOpenOrAppendDedup(t *testing.T) {
	s := NewStore()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	key := Key{Service: "api", Reason: "Failed", InvolvedKind: "Pod", InvolvedNamespace: "ns", InvolvedName: "api-x"}
	svc := ServiceInfo{Name: "api", Blast: 0.4}
	ev1 := EventRef{EventName: "e1", Reason: "Failed", Note: "pull", At: now}
	iss, isNew := s.OpenOrAppend(key, "ws", svc, ev1, Warning, now)
	if !isNew || iss.ID == "" || iss.Severity != Warning || iss.StartingSeverity != Warning {
		t.Fatalf("first open: %+v isNew=%v", iss, isNew)
	}
	id := iss.ID
	ev2 := EventRef{EventName: "e2", Reason: "Failed", Note: "pull", At: now.Add(time.Minute)}
	iss2, isNew2 := s.OpenOrAppend(key, "ws", svc, ev2, Critical, now.Add(time.Minute))
	if isNew2 {
		t.Fatal("expected append, not a new issue")
	}
	if iss2.ID != id {
		t.Fatalf("id changed: %s vs %s", iss2.ID, id)
	}
	if iss2.StartingSeverity != Warning || iss2.Severity != Warning {
		t.Fatalf("starting severity must be sticky: %+v", iss2)
	}
	if len(iss2.Events) != 2 {
		t.Fatalf("events = %d, want 2", len(iss2.Events))
	}
}

func TestRecordChange(t *testing.T) {
	s := NewStore()
	now := time.Unix(0, 0).UTC()
	key := Key{Service: "api", Reason: "Failed"}
	iss, _ := s.OpenOrAppend(key, "ws", ServiceInfo{Name: "api"}, EventRef{Note: "x"}, Warning, now)
	got, ok := s.RecordChange(iss.ID, Critical, "user impact", "gemini-decision-1", 0.8, now.Add(time.Second))
	if !ok {
		t.Fatal("missing issue")
	}
	if got.Severity != Critical || len(got.History) != 1 {
		t.Fatalf("change: %+v", got)
	}
	if got.History[0].From != Warning || got.History[0].To != Critical {
		t.Fatalf("history: %+v", got.History[0])
	}
}

func TestListAndCountOpenByService(t *testing.T) {
	s := NewStore()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.OpenOrAppend(Key{Service: "api", Reason: "Failed"}, "ws", ServiceInfo{Name: "api"}, EventRef{EventName: "e1"}, Warning, now)
	s.OpenOrAppend(Key{Service: "api", Reason: "Backoff"}, "ws", ServiceInfo{Name: "api"}, EventRef{EventName: "e2"}, Critical, now)
	s.OpenOrAppend(Key{Service: "web", Reason: "Failed"}, "ws", ServiceInfo{Name: "web"}, EventRef{EventName: "e3"}, Info, now)
	got := s.List()
	if len(got) != 3 {
		t.Fatalf("List = %d, want 3", len(got))
	}
	counts := s.CountOpenByService()
	if counts["api"] != 2 || counts["web"] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	iss, ok := s.Get(got[0].ID)
	if !ok || iss.ID != got[0].ID {
		t.Fatalf("Get(%s) = %+v %v", got[0].ID, iss, ok)
	}
	if _, ok := s.Get("iss-missing"); ok {
		t.Fatal("missing id should be false")
	}
}

func TestStatusAndCountOpenExcludesClosed(t *testing.T) {
	s := NewStore()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a, _ := s.OpenOrAppend(Key{Service: "api", Reason: "Failed"}, "ws", ServiceInfo{Name: "api"}, EventRef{EventName: "e1"}, Warning, now)
	b, _ := s.OpenOrAppend(Key{Service: "api", Reason: "Backoff"}, "ws", ServiceInfo{Name: "api"}, EventRef{EventName: "e2"}, Critical, now)
	if StatusOf(a) != StatusOpen || a.Status != StatusOpen {
		t.Fatalf("new issue status: %+v", a)
	}
	got, ok := s.SetStatus(a.ID, StatusClosed, now.Add(time.Hour))
	if !ok || got.Status != StatusClosed || !got.ClosedAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("SetStatus closed: %+v %v", got, ok)
	}
	if got.Updated != a.Updated {
		t.Fatalf("SetStatus must not change Updated: %v vs %v", got.Updated, a.Updated)
	}
	counts := s.CountOpenByService()
	if counts["api"] != 1 {
		t.Fatalf("open counts after close = %v, want api=1 (iss %s still open)", counts, b.ID)
	}
	if _, ok := s.SetStatus(a.ID, "nope", now); ok {
		t.Fatal("invalid status should fail")
	}
	reopen, ok := s.SetStatus(a.ID, StatusOpen, now)
	if !ok || reopen.Status != StatusOpen || !reopen.ClosedAt.IsZero() {
		t.Fatalf("re-open via SetStatus: %+v", reopen)
	}
	if StatusOf(Issue{}) != StatusOpen {
		t.Fatal("empty status should be open")
	}
}

func TestOnChangeNotifiesStatusAndSeverity(t *testing.T) {
	s := NewStore()
	var got []ChangeEvent
	s.OnChange(func(ev ChangeEvent) { got = append(got, ev) })
	now := time.Unix(0, 0).UTC()
	key := Key{Service: "api", Reason: "BackOff", InvolvedKind: "Pod", InvolvedNamespace: "ns", InvolvedName: "p1"}
	iss, isNew := s.OpenOrAppend(key, "ws", ServiceInfo{Name: "api"}, EventRef{Count: 1, At: now}, Critical, now)
	if !isNew || len(got) != 1 || got[0].Kind != ChangeOpened || got[0].IssueIDs[0] != iss.ID || !got[0].BypassesGap() {
		t.Fatalf("open: %+v isNew=%v", got, isNew)
	}
	// A repeated event must not notify.
	s.OpenOrAppend(key, "ws", ServiceInfo{Name: "api"}, EventRef{Count: 2, At: now}, Critical, now)
	if len(got) != 1 {
		t.Fatalf("append notified: %+v", got)
	}
	iss, ok := s.RecordChange(iss.ID, Warning, "downgrade", "test", 0.9, now)
	if !ok || len(got) != 2 || got[1].Kind != ChangeSeverity || got[1].From != Critical || got[1].To != Warning || got[1].BypassesGap() {
		t.Fatalf("severity down: %+v iss=%+v", got, iss)
	}
	iss, ok = s.RecordChange(iss.ID, Critical, "upgrade", "test", 0.9, now)
	if !ok || len(got) != 3 || !got[2].BypassesGap() {
		t.Fatalf("severity up should bypass: %+v", got)
	}
	// Same severity is recorded but must not notify.
	s.RecordChange(iss.ID, Critical, "noop", "test", 0.1, now)
	if len(got) != 3 {
		t.Fatalf("same severity notified: %+v", got)
	}
	if _, ok = s.Close(iss.ID, "done", now); !ok || len(got) != 4 || got[3].Kind != ChangeClosed || got[3].BypassesGap() {
		t.Fatalf("close: %+v", got)
	}
}

func TestOnChangeMergeAndSetStatus(t *testing.T) {
	s := NewStore()
	var got []ChangeEvent
	s.OnChange(func(ev ChangeEvent) { got = append(got, ev) })
	now := time.Unix(0, 0).UTC()
	a, _ := s.OpenOrAppend(Key{Service: "api", Reason: "A", InvolvedName: "a"}, "ws", ServiceInfo{Name: "api"}, EventRef{Count: 1, At: now}, Warning, now)
	b, _ := s.OpenOrAppend(Key{Service: "api", Reason: "B", InvolvedName: "b"}, "ws", ServiceInfo{Name: "api"}, EventRef{Count: 1, At: now}, Info, now)
	if len(got) != 2 {
		t.Fatalf("opens: %d", len(got))
	}
	_, _, ok := s.Merge(a.ID, b.ID, now)
	if !ok || len(got) != 3 || got[2].Kind != ChangeMerged || len(got[2].IssueIDs) != 2 || got[2].BypassesGap() {
		t.Fatalf("merge: %+v ok=%v", got, ok)
	}
	// Re-open the merged-away source via SetStatus should notify as open.
	if _, ok = s.SetStatus(a.ID, StatusOpen, now); !ok || len(got) != 4 || got[3].Kind != ChangeOpened {
		t.Fatalf("reopen: %+v", got)
	}
	if _, ok = s.SetStatus(a.ID, StatusOpen, now); !ok || len(got) != 4 {
		t.Fatalf("same status notified: %+v", got)
	}
	if _, ok = s.SetStatus(a.ID, StatusClosed, now); !ok || len(got) != 5 || got[4].Kind != ChangeClosed {
		t.Fatalf("set closed: %+v", got)
	}
}

func TestServiceNameFallsBackToServiceInfo(t *testing.T) {
	iss := Issue{Key: Key{}, Service: ServiceInfo{Name: "ate-api-server"}}
	if ServiceName(iss) != "ate-api-server" {
		t.Fatalf("ServiceName = %q", ServiceName(iss))
	}
	iss.Key.Service = "from-key"
	if ServiceName(iss) != "from-key" {
		t.Fatalf("key should win, got %q", ServiceName(iss))
	}
}
