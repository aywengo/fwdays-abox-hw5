package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/observe"
	"github.com/triageagent-dev/alwayson/internal/version"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

func TestGetServicesIncludesDependencies(t *testing.T) {
	cache := observe.NewServiceCache()
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	qn := "trial-triage-services//catalog.json::api"
	cache.Put(xray.Service{
		Name: "api", QN: qn, Blast: 0.4, BlastKnown: true,
		Tier: 1, TierKnown: true, Dependents: 2, DependentsKnown: true,
		Upstream: []string{"payments", "db"}, Downstream: []string{"web"},
	}, now)
	cache.Put(xray.Service{Name: "payments", Upstream: []string{"db"}, Downstream: []string{"api"}}, now)
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{
		Services: &observe.Catalog{Cache: cache, Now: func() time.Time { return now }},
		Cache:    cache,
		Location: time.UTC,
	})
	ctx := context.Background()

	_, out, err := s.getServices(ctx, nil, getServicesArgs{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var api ServiceView
	for _, v := range asServices(t, out.Services) {
		if v.Name == "api" {
			api = v
		}
	}
	if api.Name != "api" || api.BlastRadius != 0.4 || api.Dependents != 2 {
		t.Fatalf("list api metadata: %+v", api)
	}
	if got, want := api.Upstream, []string{"payments", "db"}; !equalStrings(got, want) {
		t.Fatalf("list upstream = %v want %v", got, want)
	}
	if got, want := api.Downstream, []string{"web"}; !equalStrings(got, want) {
		t.Fatalf("list downstream = %v want %v", got, want)
	}

	finder := &toolFinder{
		byName: map[string]xray.Service{"api": {
			Name: "api", QN: qn, Blast: 0.7, BlastKnown: true, Dependents: 3, DependentsKnown: true,
			Upstream: []string{"vault"}, Downstream: []string{"web", "mobile"},
		}},
		byQN: map[string]xray.Service{qn: {
			Name: "api", QN: qn, Blast: 0.7, BlastKnown: true, Dependents: 3, DependentsKnown: true,
			Upstream: []string{"vault"}, Downstream: []string{"web", "mobile"},
		}},
	}
	s.src.Services = &observe.Catalog{Cache: cache, Finder: finder, Now: func() time.Time { return now }}
	_, out, err = s.getServices(ctx, nil, getServicesArgs{Name: "api"})
	if err != nil {
		t.Fatal(err)
	}
	sv := asServices(t, out.Services)
	if len(sv) != 1 || sv[0].BlastRadius != 0.7 || sv[0].Dependents != 3 {
		t.Fatalf("exact lookup should refresh the full node: %+v", out)
	}
	if got, want := sv[0].Upstream, []string{"vault"}; !equalStrings(got, want) {
		t.Fatalf("exact upstream = %v want %v (full node, not the stale cache)", got, want)
	}
	if got, want := sv[0].Downstream, []string{"web", "mobile"}; !equalStrings(got, want) {
		t.Fatalf("exact downstream = %v want %v", got, want)
	}
}

func TestGetDependenciesWalk(t *testing.T) {
	cache := observe.NewServiceCache()
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	cache.Put(xray.Service{Name: "web", Upstream: []string{"api"}}, now)
	cache.Put(xray.Service{Name: "api", QN: "map//svc/api", Upstream: []string{"payments", "db"}, Downstream: []string{"web"}}, now)
	cache.Put(xray.Service{Name: "payments", Upstream: []string{"db"}, Downstream: []string{"api"}}, now)
	cache.Put(xray.Service{Name: "db", Downstream: []string{"api", "payments"}}, now)
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{
		Services: &observe.Catalog{Cache: cache, Now: func() time.Time { return now }},
		Cache:    cache,
		Location: time.UTC,
	})
	ctx := context.Background()

	_, out, err := s.getDependencies(ctx, nil, getDependenciesArgs{Name: "api", Direction: "up", Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out.Service != "api" || out.Direction != "up" || out.Depth != 1 || len(out.Downstream) != 0 {
		t.Fatalf("up/1 header: %+v", out)
	}
	if hops := hopNames(out.Upstream); hops["payments"] != 1 || hops["db"] != 1 || len(out.Upstream) != 2 {
		t.Fatalf("up/1 hops: %+v", out.Upstream)
	}

	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "web", Direction: "up", Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	hops := hopNames(out.Upstream)
	if hops["api"] != 1 || hops["payments"] != 2 || hops["db"] != 2 {
		t.Fatalf("web up/2 = %+v", out.Upstream)
	}

	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{QN: "map//svc/api", Direction: "down", Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if hops := hopNames(out.Downstream); hops["web"] != 1 || len(out.Upstream) != 0 || len(out.Downstream) != 1 {
		t.Fatalf("down/1 = %+v", out)
	}

	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "db", Direction: "down", Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	hops = hopNames(out.Downstream)
	if hops["api"] != 1 || hops["payments"] != 1 || hops["web"] != 2 {
		t.Fatalf("db down/2 = %+v", out.Downstream)
	}

	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Upstream) != 2 || len(out.Downstream) != 1 || out.Direction != "both" || out.Depth != 1 {
		t.Fatalf("default both/1: %+v", out)
	}

	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "missing"})
	if err != nil || out.Note == "" || len(out.Upstream)+len(out.Downstream) != 0 {
		t.Fatalf("missing: %+v err=%v", out, err)
	}
	if _, _, err = s.getDependencies(ctx, nil, getDependenciesArgs{}); err == nil {
		t.Fatal("name or qn required")
	}
	if _, _, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "api", Direction: "sideways"}); err == nil {
		t.Fatal("bad direction")
	}
	_, out, err = s.getDependencies(ctx, nil, getDependenciesArgs{Name: "api", Depth: 99})
	if err != nil || out.Depth != 3 {
		t.Fatalf("depth should clamp to 3, got %+v err=%v", out, err)
	}

	// In-process facade used by chat, voice and reflection.
	in := NewInternal(s.src, zerolog.Nop())
	m, err := in.Call(ctx, "get_dependencies", map[string]any{"name": "web", "direction": "up", "depth": 2})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m["upstream"])
	var hopsList []DependencyHop
	if err := json.Unmarshal(raw, &hopsList); err != nil {
		t.Fatal(err)
	}
	if hopNames(hopsList)["db"] != 2 {
		t.Fatalf("internal call: %+v", m)
	}
}

func TestGetServicesSchemaDocumentsDependencies(t *testing.T) {
	s := New(":0", version.Info{}, zerolog.Nop(), Sources{})
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	body := rr.Body.String()
	if !strings.Contains(body, "get_dependencies") {
		t.Fatalf("tools/list missing get_dependencies: %s", body)
	}
	i := strings.Index(body, "{")
	var v struct {
		Result struct {
			Tools []struct {
				Name         string `json:"name"`
				Description  string `json:"description"`
				OutputSchema struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"outputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(body[i:])), &v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var services json.RawMessage
	var depsDesc string
	for _, tl := range v.Result.Tools {
		if tl.Name == "get_services" {
			services = tl.OutputSchema.Properties["services"]
			if !strings.Contains(tl.Description, "upstream") || !strings.Contains(tl.Description, "downstream") {
				t.Fatalf("get_services description should mention upstream/downstream: %s", tl.Description)
			}
		}
		if tl.Name == "get_dependencies" {
			depsDesc = tl.Description
		}
	}
	if !strings.Contains(depsDesc, "direction") || !strings.Contains(string(services), `"upstream"`) || !strings.Contains(string(services), `"downstream"`) {
		t.Fatalf("schema missing dependency fields: depsDesc=%q services=%s", depsDesc, services)
	}
}

func hopNames(hops []DependencyHop) map[string]int {
	out := map[string]int{}
	for _, h := range hops {
		out[h.Name] = h.Distance
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
