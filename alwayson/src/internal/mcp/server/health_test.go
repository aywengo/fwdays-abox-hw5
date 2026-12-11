package server

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
)

type fakeHealth []map[string]any

func (f fakeHealth) ListHealth() []map[string]any { return f }

func TestGetHealthAndInternalCall(t *testing.T) {
	src := Sources{Health: fakeHealth{
		{"workspace": "a", "summary": "A ok.", "at": "2026-12-01T10:00:00Z"},
		{"workspace": "b", "summary": "B degraded.", "at": "2026-12-01T11:00:00Z"},
	}}
	in := NewInternal(src, zerolog.Nop())
	out, err := in.Call(context.Background(), "get_health", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := out["health"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["workspace"] != "b" {
		t.Fatalf("health = %+v", out)
	}
	out, err = in.Call(context.Background(), "get_health", map[string]any{"workspace": "a"})
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := out["health"].([]any); len(list) != 1 {
		t.Fatalf("workspace filter = %+v", out)
	}
	empty := NewInternal(Sources{}, zerolog.Nop())
	out, err = empty.Call(context.Background(), "get_health", nil)
	if err != nil || out["note"] == "" {
		t.Fatalf("disabled health = %+v %v", out, err)
	}
	if list, ok := out["health"].([]any); !ok || len(list) != 0 {
		t.Fatalf("health must be an empty list, got %+v", out["health"])
	}
	if _, err := in.Call(context.Background(), "update_code_graph", nil); err == nil {
		t.Fatal("unknown tool must fail")
	}
	names := map[string]bool{}
	for _, s := range in.Specs() {
		names[s.Name] = s.InputSchema != nil
	}
	for _, n := range []string{"get_issues", "get_events", "get_services", "get_health", "get_dependencies"} {
		if !names[n] {
			t.Fatalf("spec %s missing", n)
		}
	}
}
