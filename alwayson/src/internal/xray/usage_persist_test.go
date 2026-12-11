package xray_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
	"github.com/triageagent-dev/alwayson/internal/usage"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// storeCaller is a stateful fake x-ray client used to test usage persistence
// through *Client.Remember / SearchMemory (lookup-before-save, forget after).
type storeCaller struct {
	mu        sync.Mutex
	notes     map[string]storedNote // qn -> note
	seq       int
	down      atomic.Bool
	remembers int
	forgets   int
}

type storedNote struct {
	QN    string
	Title string
	Text  string
	Attrs map[string]string
}

func (s *storeCaller) ListTools(context.Context, string) ([]mcpclient.ToolInfo, error) {
	return nil, nil
}

func (s *storeCaller) CallTool(_ context.Context, _, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	if s.down.Load() {
		return nil, errors.New("x-ray unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notes == nil {
		s.notes = map[string]storedNote{}
	}
	switch tool {
	case "remember":
		s.remembers++
		s.seq++
		qn := "session//memory/usage-" + itoa(s.seq)
		attrs := parseAttrCSV(strArg(args, "attrs"))
		s.notes[qn] = storedNote{QN: qn, Title: strArg(args, "title"), Text: strArg(args, "text"), Attrs: attrs}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"qn": qn}}, nil
	case "forget":
		s.forgets++
		qn := strArg(args, "qn")
		delete(s.notes, qn)
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	case "search_graph":
		var results []any
		filter := strArg(args, "attr")
		for _, n := range s.notes {
			if !attrMatch(n.Attrs, filter) {
				continue
			}
			attrs := map[string]any{}
			for k, v := range n.Attrs {
				attrs[k] = v
			}
			results = append(results, map[string]any{
				"qn":      n.QN,
				"kind":    "Memory",
				"title":   n.Title,
				"preview": n.Text,
				"attrs":   attrs,
			})
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"results": results, "count": len(results)}}, nil
	case "get_graph_node":
		qn := strArg(args, "qn")
		n, ok := s.notes[qn]
		if !ok {
			return nil, errors.New("not found")
		}
		attrs := map[string]any{}
		for k, v := range n.Attrs {
			attrs[k] = v
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{
			"qn": n.QN, "kind": "Memory", "title": n.Title, "content": n.Text, "attrs": attrs,
		}}, nil
	default:
		return nil, errors.New("unknown tool " + tool)
	}
}

func strArg(args map[string]any, k string) string {
	if args == nil {
		return ""
	}
	v, _ := args[k].(string)
	return v
}

func parseAttrCSV(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out
}

func attrMatch(attrs map[string]string, filter string) bool {
	if strings.TrimSpace(filter) == "" {
		return true
	}
	k, v, ok := strings.Cut(filter, "=")
	if !ok {
		return true
	}
	return attrs[strings.TrimSpace(k)] == strings.TrimSpace(v)
}

func itoa(n int) string {
	return time.Duration(n).String() // cheap unique; not for display
}

func TestUsagePersistsThroughXRayClient(t *testing.T) {
	store := &storeCaller{}
	xr := xray.New(store, "xray", zerolog.Nop()).WithMemoryMap("session")
	now := time.Date(2026, 12, 1, 15, 30, 0, 0, time.UTC)
	clock := now
	tr := usage.New(usage.Config{
		Defaults:  usage.Limit{RPD: 3, RPM: 0, RPH: 0},
		Workspace: "trial",
		Memory:    xr,
		Location:  time.UTC,
		Now:       func() time.Time { return clock },
	})
	tr.Record(usage.Event{Model: "gemini-3.8-flash", Component: usage.ComponentChat, Tokens: 11, Input: 5, Output: 6})
	if err := tr.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.remembers != 1 {
		t.Fatalf("first flush remembers=%d", store.remembers)
	}

	// Unchanged flush should remember then skip via fingerprint (or still
	// call remember once if lookup says unchanged — either way no extra note).
	if err := tr.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Restart: load today's bucket from the same x-ray client.
	tr2 := usage.New(usage.Config{
		Defaults:  usage.Limit{RPD: 3, RPM: 0, RPH: 0},
		Workspace: "trial",
		Memory:    xr,
		Location:  time.UTC,
		Now:       func() time.Time { return clock.Add(time.Hour) },
	})
	if err := tr2.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := tr2.Snapshot()
	if len(snap.Models) != 1 || snap.Models[0].Windows["day"].Requests != 1 || snap.Models[0].Windows["day"].Tokens != 11 {
		b, _ := json.Marshal(snap)
		t.Fatalf("loaded snapshot = %s", b)
	}

	// Dirty write after load: new remember, then forget the old qn.
	tr2.Record(usage.Event{Model: "gemini-3.8-flash", Component: usage.ComponentChat, Tokens: 2})
	beforeForget := store.forgets
	if err := tr2.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.forgets <= beforeForget {
		t.Fatalf("expected forget of superseded usage note, forgets=%d", store.forgets)
	}

	// X-ray down: keep counting, flush fails, then succeeds after recovery.
	store.down.Store(true)
	tr2.Record(usage.Event{Model: "gemini-3.8-flash", Component: usage.ComponentChat, Tokens: 1})
	if err := tr2.Flush(context.Background()); err == nil {
		t.Fatal("want flush error while x-ray is down")
	}
	if err := tr2.Allow("gemini-3.8-flash", usage.ComponentChat); !errors.Is(err, usage.ErrUsageCapped) {
		// 3 records: orig + one after load + one while down = 3, rpd=3 so next allow is capped
		t.Fatalf("in-memory cap should still apply, err=%v", err)
	}
	store.down.Store(false)
	if err := tr2.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
}
