package rules

import (
	"testing"
	"time"

	"github.com/triageagent-dev/alwayson/internal/controller"
)

func TestRulesValidateMatchAndExpire(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s := NewStore(2, time.Hour, func() time.Time { return now })
	if _, err := s.Add(Rule{Action: ActionSuppress}, time.Minute); err == nil {
		t.Fatal("rule without match must be rejected")
	}
	if _, err := s.Add(Rule{Action: "delete", Match: Match{Reason: "BackOff"}}, time.Minute); err == nil {
		t.Fatal("unknown action must be rejected")
	}
	r, err := s.Add(Rule{Workspace: "ws1", Action: ActionDowngrade, Match: Match{Reason: "BackOff", NamePrefix: "api-"}}, 10*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if r.Expires.Sub(r.Created) != time.Hour {
		t.Fatalf("ttl not capped: %s", r.Expires.Sub(r.Created))
	}
	ev := controller.Summary{Reason: "BackOff", InvolvedName: "api-1"}
	if a, id, ok := s.Gate("ws1", ev, "api"); !ok || a != ActionDowngrade || id != r.ID {
		t.Fatalf("gate = %s %s %v", a, id, ok)
	}
	if _, _, ok := s.Gate("ws2", ev, "api"); ok {
		t.Fatal("rule must not match another workspace")
	}
	if _, _, ok := s.Gate("ws1", controller.Summary{Reason: "BackOff", InvolvedName: "db-1"}, "db"); ok {
		t.Fatal("name prefix must match")
	}
	now = now.Add(2 * time.Hour)
	if _, _, ok := s.Gate("ws1", ev, "api"); ok {
		t.Fatal("expired rule must not match")
	}
	if len(s.Active()) != 0 {
		t.Fatal("expired rule still active")
	}
}
