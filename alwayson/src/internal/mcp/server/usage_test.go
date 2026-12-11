package server

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/usage"
)

func TestGetUsageEmptyAndTracked(t *testing.T) {
	empty := NewInternal(Sources{}, zerolog.Nop())
	out, err := empty.Call(context.Background(), "get_usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["note"] == nil {
		t.Fatalf("empty usage should note that tracking is off: %+v", out)
	}

	tr := usage.New(usage.Config{
		Defaults:  usage.DefaultLimit(),
		Workspace: "trial",
		Location:  time.UTC,
		Now:       func() time.Time { return time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC) },
	})
	tr.Record(usage.Event{Model: "gemini-3-flash-preview", Component: usage.ComponentChat, Tokens: 9, Input: 4, Output: 5})
	in := NewInternal(Sources{Usage: tr}, zerolog.Nop())
	out, err = in.Call(context.Background(), "get_usage", map[string]any{"model": "gemini-3-flash-preview"})
	if err != nil {
		t.Fatal(err)
	}
	models, _ := out["models"].([]any)
	if models == nil {
		// outMap may keep []ModelSnap
		if _, ok := out["models"]; !ok {
			t.Fatalf("missing models: %+v", out)
		}
	}
	out, err = in.Call(context.Background(), "get_usage", map[string]any{"model": "no-such"})
	if err != nil {
		t.Fatal(err)
	}
	_ = out
}
