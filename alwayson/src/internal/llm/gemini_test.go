package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"

	"github.com/google/jsonschema-go/jsonschema"
)

type testOut struct {
	HealthSummary string   `json:"health_summary"`
	Memory        []string `json:"memory,omitempty"`
}

func TestGeminiSchemaCleansTypeLists(t *testing.T) {
	sch, _ := jsonschema.For[testOut](nil)
	s := GeminiSchema(sch)
	b, _ := json.Marshal(s)
	out := string(b)
	if strings.Contains(out, `"null"`) || strings.Contains(out, "additionalProperties") || strings.Contains(out, "$schema") {
		t.Fatalf("schema not cleaned: %s", out)
	}
	m := s.(map[string]any)
	props := m["properties"].(map[string]any)
	if props["memory"].(map[string]any)["type"] != "array" {
		t.Fatalf("memory type = %v", props["memory"])
	}
	req, _ := m["required"].([]any)
	found := false
	for _, r := range req {
		if r == "health_summary" {
			found = true
		}
	}
	if !found {
		t.Fatalf("health_summary must be required: %v", m["required"])
	}
}

func TestCallTimeoutSelection(t *testing.T) {
	now := time.Date(2026, 12, 1, 22, 40, 0, 0, time.UTC)
	cases := []struct {
		name     string
		deadline time.Time
		has      bool
		d        time.Duration
		want     time.Duration
	}{
		{"default without deadline", time.Time{}, false, 0, 2 * time.Minute},
		{"flag without deadline", time.Time{}, false, 90 * time.Second, 90 * time.Second},
		{"pass deadline far away", now.Add(5 * time.Minute), true, 2 * time.Minute, 2 * time.Minute},
		{"bounded by remaining pass time", now.Add(40 * time.Second), true, 2 * time.Minute, 40 * time.Second},
		{"deadline passed", now.Add(-time.Second), true, 2 * time.Minute, 0},
	}
	for _, c := range cases {
		if got := CallTimeout(now, c.deadline, c.has, c.d); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
	// Never the shared 30s --gemini-timeout unless the pass itself is that short.
	if got := CallTimeout(now, now.Add(5*time.Minute), true, 0); got <= 30*time.Second {
		t.Fatalf("per-turn timeout must not fall back to 30s, got %s", got)
	}
}

func TestRetryable(t *testing.T) {
	yes := []error{
		genai.APIError{Code: 504, Status: "DEADLINE_EXCEEDED"},
		&genai.APIError{Code: 503},
		genai.APIError{Code: 429},
		fmt.Errorf("reflection model x: %w", genai.APIError{Code: 400, Status: "UNAVAILABLE"}),
		errors.New("Error 504, Message: Deadline expired before operation could complete., Status: DEADLINE_EXCEEDED"),
	}
	for _, e := range yes {
		if !Retryable(e) {
			t.Errorf("want retryable: %v", e)
		}
	}
	for _, e := range []error{nil, genai.APIError{Code: 400, Status: "INVALID_ARGUMENT"}, errors.New("boom")} {
		if Retryable(e) {
			t.Errorf("want not retryable: %v", e)
		}
	}
}
