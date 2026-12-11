package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
	"github.com/triageagent-dev/alwayson/internal/version"
)

func TestNilManagerIsSafe(t *testing.T) {
	var m *mcpclient.Manager
	if _, err := m.CallTool(context.Background(), "s", "t", nil); !errors.Is(err, mcpclient.ErrDisabled) {
		t.Fatalf("CallTool: %v", err)
	}
	if _, err := m.ListTools(context.Background(), ""); !errors.Is(err, mcpclient.ErrDisabled) {
		t.Fatalf("ListTools: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if names := m.Servers(); names != nil {
		t.Fatalf("Servers = %v", names)
	}
	if m.HasServer("local") {
		t.Fatal("HasServer on nil manager")
	}
}

func TestGetVersionRoundTrip(t *testing.T) {
	info := version.Info{
		Version:     "1.2.3",
		Commit:      "abcdef",
		BuildDate:   "2026-12-01T00:00:00Z",
		GoVersion:   "go1.27.1",
		KubeContext: "trial",
		APIServer:   "https://k8s.example",
	}
	srv := mcpserver.New("unused", info, zerolog.Nop(), mcpserver.Sources{})
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mgr := mcpclient.Connect(ctx, []mcpclient.ServerSpec{{Name: "local", URL: hs.URL + "/mcp"}}, zerolog.Nop())
	if mgr == nil {
		t.Fatal("Connect returned nil")
	}
	t.Cleanup(func() { _ = mgr.Close() })

	tools, err := mgr.ListTools(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range tools {
		have[tool.Name] = true
	}
	for _, name := range []string{"get_version", "get_issues", "get_events", "get_services"} {
		if !have[name] {
			t.Fatalf("missing tool %s in %+v", name, tools)
		}
	}
	if !mgr.HasServer("local") || mgr.HasServer("missing") {
		t.Fatalf("HasServer local/missing = %v/%v", mgr.HasServer("local"), mgr.HasServer("missing"))
	}

	res, err := mgr.CallTool(ctx, "local", "get_version", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.IsError {
		t.Fatalf("call failed: %+v", res)
	}
	got := decodeInfo(t, res.StructuredContent)
	if got.Version != info.Version || got.Commit != info.Commit || got.BuildDate != info.BuildDate {
		t.Fatalf("structured = %+v, want %+v", got, info)
	}
	if got.KubeContext != info.KubeContext || got.APIServer != info.APIServer {
		t.Fatalf("cluster fields = %+v", got)
	}
	if got.GoVersion == "" {
		t.Fatal("missing goVersion")
	}

	if _, err := mgr.CallTool(ctx, "missing", "get_version", nil); err == nil {
		t.Fatal("expected missing server error")
	}
}

func TestConnectFailureDoesNotKillManager(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Closed port: connect should warn and leave an empty manager, not panic.
	mgr := mcpclient.Connect(ctx, []mcpclient.ServerSpec{{Name: "down", URL: "http://127.0.0.1:1/mcp"}}, zerolog.Nop())
	if mgr == nil {
		t.Fatal("Connect returned nil on failure; want empty manager")
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if _, err := mgr.CallTool(ctx, "down", "get_version", nil); err == nil {
		t.Fatal("expected not connected")
	}
}

func decodeInfo(t *testing.T, v any) version.Info {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var info version.Info
	if err := json.Unmarshal(b, &info); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return info
}
