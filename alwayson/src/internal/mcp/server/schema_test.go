package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/version"
)

// TestListOutputSchemasArePlainArrays guards against output schemas MCP
// clients reject: the list property must be type "array" of objects, never
// `true` (from any) or ["null","array"] (from a bare slice).
func TestListOutputSchemasArePlainArrays(t *testing.T) {
	s := New(":0", version.Info{}, zerolog.Nop(), Sources{})
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	out := rr.Body.String()
	i := strings.Index(out, "{")
	if i < 0 {
		t.Fatalf("no JSON in response: %s", out)
	}
	var v struct {
		Result struct {
			Tools []struct {
				Name         string `json:"name"`
				OutputSchema struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"outputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out[i:])), &v); err != nil {
		t.Fatalf("decode: %v: %s", err, out)
	}
	want := map[string]string{"get_issues": "issues", "get_events": "events", "get_services": "services", "get_health": "health", "get_usage": "models"}
	seen := 0
	for _, tl := range v.Result.Tools {
		prop, ok := want[tl.Name]
		if !ok {
			continue
		}
		seen++
		raw := tl.OutputSchema.Properties[prop]
		var p struct {
			Type  any `json:"type"`
			Items struct {
				Type any `json:"type"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s.%s schema not an object: %s", tl.Name, prop, raw)
		}
		if p.Type != "array" || p.Items.Type != "object" {
			t.Errorf("%s.%s schema = %s, want type array of objects", tl.Name, prop, raw)
		}
	}
	if seen != len(want) {
		t.Fatalf("saw %d of %d list tools", seen, len(want))
	}
}

// The web UI is mounted at "/" on the same listener; /mcp must keep winning.
func TestHandleRootKeepsMCP(t *testing.T) {
	s := New(":0", version.Info{}, zerolog.Nop(), Sources{})
	s.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ui")) }))
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if !strings.Contains(rr.Body.String(), "get_issues") {
		t.Fatalf("/mcp shadowed by UI: %s", rr.Body.String())
	}
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
	if rr.Body.String() != "ui" {
		t.Fatalf("/ = %q", rr.Body.String())
	}
}
