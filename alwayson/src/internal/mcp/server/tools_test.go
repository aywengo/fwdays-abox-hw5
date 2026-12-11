package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/filter"
	"github.com/triageagent-dev/alwayson/internal/issue"
	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
	"github.com/triageagent-dev/alwayson/internal/observe"
	"github.com/triageagent-dev/alwayson/internal/version"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

func TestGetToolsEmptySources(t *testing.T) {
	s := New("unused", version.Info{Version: "dev"}, zerolog.Nop(), Sources{})
	ctx := context.Background()

	_, issues, err := s.getIssues(ctx, nil, getIssuesArgs{})
	if err != nil || issues.Note != "issue store is not configured" || len(asIssues(t, issues.Issues)) != 0 {
		t.Fatalf("get_issues empty: %+v err=%v", issues, err)
	}
	_, events, err := s.getEvents(ctx, nil, getEventsArgs{})
	if err != nil || events.Note != "event buffer is not configured" {
		t.Fatalf("get_events empty: %+v err=%v", events, err)
	}
	_, svcs, err := s.getServices(ctx, nil, getServicesArgs{})
	if err != nil || svcs.Note != "service catalog is not configured" {
		t.Fatalf("get_services empty: %+v err=%v", svcs, err)
	}
}

func TestGetIssuesStatusServiceTierDateSortPage(t *testing.T) {
	store := issue.NewStore()
	cache := observe.NewServiceCache()
	t0 := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	open := func(svc, reason string, sev issue.Severity, at time.Time, info issue.ServiceInfo) issue.Issue {
		iss, _ := store.OpenOrAppend(issue.Key{Service: svc, Reason: reason, InvolvedKind: "Pod", InvolvedNamespace: "ns", InvolvedName: svc + "-" + reason}, "panda", info, issue.EventRef{EventName: svc + "-ev", Reason: reason, Count: 3, Note: "boom", At: at}, sev, at)
		return iss
	}
	feInfo := issue.ServiceInfo{Name: "frontend", Team: "edge", Domain: "edge", Blast: 0.8, Tier: 1, TierKnown: true}
	pgInfo := issue.ServiceInfo{Name: "postgres", Team: "data", Domain: "data", Blast: 0.156, Tier: 2, TierKnown: true}
	issCrit := open("frontend", "BackOff", issue.Critical, t2, feInfo)
	issWarn := open("frontend", "Unhealthy", issue.Warning, t1, feInfo)
	issInfo := open("postgres", "BackOff", issue.Warning, t0, pgInfo)
	if _, ok := store.SetStatus(issInfo.ID, issue.StatusClosed, t2); !ok {
		t.Fatal("close")
	}
	cache.Put(xray.Service{Name: "frontend", QN: "map//::frontend", Blast: 0.8, BlastKnown: true, Tier: 1, TierKnown: true, Team: "edge", Domain: "edge"}, t2)
	cache.Put(xray.Service{Name: "postgres", QN: "map//::postgres", Blast: 0.156, BlastKnown: true, Tier: 2, TierKnown: true, Team: "data", Domain: "data"}, t2)

	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{
		Issues: store, Cache: cache, Now: func() time.Time { return now }, Location: time.UTC,
	})
	ctx := context.Background()

	// default status=open hides the closed issue
	_, out, err := s.getIssues(ctx, nil, getIssuesArgs{})
	if err != nil {
		t.Fatal(err)
	}
	got := asIssues(t, out.Issues)
	if out.Total != 2 || len(got) != 2 || got[0].IssueID != issCrit.ID || got[1].IssueID != issWarn.ID {
		t.Fatalf("default open sort: total=%d views=%v", out.Total, ids(got))
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{issue.StatusClosed}})
	if err != nil {
		t.Fatal(err)
	}
	got = asIssues(t, out.Issues)
	if out.Total != 1 || len(got) != 1 || got[0].IssueID != issInfo.ID || got[0].Status != "closed" || got[0].ClosedAt == "" {
		t.Fatalf("status closed: %+v", out)
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{"any"}})
	if err != nil || out.Total != 3 {
		t.Fatalf("status any: total=%d err=%v", out.Total, err)
	}

	// exact issue_id ignores list filters (including default-open would have hidden a closed one if applied)
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{IssueID: issInfo.ID, Service: filter.Strings{"frontend"}, Status: filter.Strings{"open"}})
	if err != nil {
		t.Fatal(err)
	}
	got = asIssues(t, out.Issues)
	if out.Total != 1 || len(got) != 1 || got[0].IssueID != issInfo.ID || got[0].Status != "closed" {
		t.Fatalf("exact issue_id ignores filters: %+v", out)
	}
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{IssueID: "iss-999"})
	if err != nil || out.Note != "no issue with issue_id=iss-999" || out.Total != 0 {
		t.Fatalf("missing issue_id: %+v", out)
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Service: filter.Strings{"frontend"}, Tier: filter.Strings{"1"}, Status: filter.Strings{"any"}})
	if err != nil || out.Total != 2 {
		t.Fatalf("service+tier: %+v err=%v", out, err)
	}
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Service: filter.Strings{"frontend"}, Tier: filter.Strings{"2"}, Status: filter.Strings{"any"}})
	if err != nil || out.Total != 0 {
		t.Fatalf("service+wrong tier: %+v", out)
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Date: "2026-12-01", TZ: "UTC", Status: filter.Strings{"any"}})
	if err != nil || out.Total != 2 { // last_seen t1 and t2; t0 is 30 Nov UTC
		t.Fatalf("date UTC: total=%d err=%v issues=%v", out.Total, err, ids(asIssues(t, out.Issues)))
	}
	utcIDs := map[string]bool{}
	for _, v := range asIssues(t, out.Issues) {
		utcIDs[v.IssueID] = true
	}
	if !utcIDs[issCrit.ID] || !utcIDs[issWarn.ID] || utcIDs[issInfo.ID] {
		t.Fatalf("date UTC members: %v", ids(asIssues(t, out.Issues)))
	}
	// 30 Nov 22:00 UTC is 1 Dec 07:00 JST (included); 1 Dec 16:00 UTC is 2 Dec 01:00 JST (excluded).
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Date: "2026-12-01", TZ: "Asia/Tokyo", Status: filter.Strings{"any"}})
	if err != nil || out.Total != 2 {
		t.Fatalf("date Tokyo: total=%d err=%v issues=%v", out.Total, err, ids(asIssues(t, out.Issues)))
	}
	tokIDs := map[string]bool{}
	for _, v := range asIssues(t, out.Issues) {
		tokIDs[v.IssueID] = true
	}
	if !tokIDs[issInfo.ID] || !tokIDs[issWarn.ID] || tokIDs[issCrit.ID] {
		t.Fatalf("date Tokyo members: %v", ids(asIssues(t, out.Issues)))
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Since: "2026-12-01T12:00:00Z", Until: "2026-12-01T18:00:00Z", Status: filter.Strings{"any"}})
	if err != nil || out.Total != 1 || asIssues(t, out.Issues)[0].IssueID != issCrit.ID {
		t.Fatalf("since/until: %+v err=%v", out, err)
	}
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Since: "6h", Status: filter.Strings{"open"}})
	if err != nil || out.Total != 1 || asIssues(t, out.Issues)[0].IssueID != issCrit.ID {
		t.Fatalf("relative since 6h from 18:00: %+v err=%v", out, err)
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{"any"}, Sort: "last_seen:asc", Limit: 1, Offset: 0})
	if err != nil || out.Total != 3 || out.NextOffset != 1 || len(asIssues(t, out.Issues)) != 1 || asIssues(t, out.Issues)[0].IssueID != issInfo.ID {
		t.Fatalf("page 1: %+v", out)
	}
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{"any"}, Sort: "last_seen:asc", Limit: 1, Offset: 1})
	if err != nil || out.NextOffset != 2 || asIssues(t, out.Issues)[0].IssueID != issWarn.ID {
		t.Fatalf("page 2: %+v", out)
	}
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{"any"}, Sort: "last_seen:asc", Limit: 1, Offset: 2})
	if err != nil || out.NextOffset != 0 || asIssues(t, out.Issues)[0].IssueID != issCrit.ID {
		t.Fatalf("page 3: %+v", out)
	}

	minB := 0.5
	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{MinBlastRadius: &minB, Status: filter.Strings{"any"}})
	if err != nil || out.Total != 2 {
		t.Fatalf("min blast 0.5: %+v err=%v", out, err)
	}

	_, out, err = s.getIssues(ctx, nil, getIssuesArgs{IssueID: issCrit.ID, Fields: filter.Strings{"issue_id", "severity"}})
	if err != nil {
		t.Fatal(err)
	}
	proj := asMaps(t, out.Issues)
	if len(proj) != 1 || proj[0]["issue_id"] != issCrit.ID || proj[0]["severity"] != "critical" {
		t.Fatalf("projection: %+v", proj)
	}
	if _, ok := proj[0]["service"]; ok {
		t.Fatalf("projection leaked service: %+v", proj[0])
	}
}

func TestFilterValidationErrors(t *testing.T) {
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{Issues: issue.NewStore(), Events: observe.NewEventBuffer(10), Services: &observe.Catalog{Cache: observe.NewServiceCache()}})
	ctx := context.Background()
	cases := []struct {
		name string
		fn   func() error
		want string
	}{
		{"status", func() error {
			_, _, err := s.getIssues(ctx, nil, getIssuesArgs{Status: filter.Strings{"nope"}})
			return err
		}, "invalid status"},
		{"severity", func() error {
			_, _, err := s.getIssues(ctx, nil, getIssuesArgs{Severity: filter.Strings{"urgent"}})
			return err
		}, "invalid severity"},
		{"min_severity", func() error { _, _, err := s.getIssues(ctx, nil, getIssuesArgs{MinSeverity: "urgent"}); return err }, "invalid min_severity"},
		{"since", func() error { _, _, err := s.getIssues(ctx, nil, getIssuesArgs{Since: "not-a-duration"}); return err }, "invalid since"},
		{"until", func() error { _, _, err := s.getEvents(ctx, nil, getEventsArgs{Until: "xyz"}); return err }, "invalid until"},
		{"date", func() error { _, _, err := s.getIssues(ctx, nil, getIssuesArgs{Date: "01-12-2026"}); return err }, "invalid date"},
		{"tz", func() error {
			_, _, err := s.getIssues(ctx, nil, getIssuesArgs{Date: "2026-12-01", TZ: "Not/AZone"})
			return err
		}, "invalid tz"},
		{"time_field", func() error { _, _, err := s.getIssues(ctx, nil, getIssuesArgs{TimeField: "created"}); return err }, "invalid time_field"},
		{"sort", func() error { _, _, err := s.getIssues(ctx, nil, getIssuesArgs{Sort: "nope:desc"}); return err }, "invalid sort field"},
		{"fields", func() error {
			_, _, err := s.getServices(ctx, nil, getServicesArgs{Fields: filter.Strings{"nope"}})
			return err
		}, "invalid fields"},
		{"tier", func() error {
			_, _, err := s.getServices(ctx, nil, getServicesArgs{Tier: filter.Strings{"x"}})
			return err
		}, "invalid tier"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestGetEventsFiltersAndExact(t *testing.T) {
	buf := observe.NewEventBuffer(100)
	cache := observe.NewServiceCache()
	t0 := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	t1 := t0.Add(30 * time.Minute)
	buf.Record(observe.EventRecord{
		EventName: "frontend-1", EventUID: "uid-1", EventNamespace: "edge",
		Type: "Warning", Reason: "BackOff", Message: "ImagePullBackOff",
		InvolvedKind: "Pod", InvolvedNamespace: "edge", InvolvedName: "frontend-abc",
		Count: 4, FirstSeen: t0, LastSeen: t1, Outcome: "issue:iss-1", Service: "frontend",
	})
	buf.Record(observe.EventRecord{
		EventName: "postgres-1", EventUID: "uid-pg", EventNamespace: "data",
		Type: "Warning", Reason: "BackOff", Message: "CrashLoop",
		InvolvedKind: "Pod", InvolvedNamespace: "data", InvolvedName: "postgres-0",
		Count: 1, FirstSeen: t1, LastSeen: t1, Outcome: "remembered", Service: "postgres",
	})
	cache.Put(xray.Service{Name: "frontend", Blast: 0.8, BlastKnown: true, Tier: 1, TierKnown: true, Team: "edge", Domain: "edge"}, t1)
	cache.Put(xray.Service{Name: "postgres", Blast: 0.156, BlastKnown: true, Tier: 2, TierKnown: true, Team: "data", Domain: "data"}, t1)
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{Events: buf, Cache: cache, Location: time.UTC})
	ctx := context.Background()

	_, out, err := s.getEvents(ctx, nil, getEventsArgs{EventName: "frontend-1", Reason: filter.Strings{"nope"}})
	if err != nil {
		t.Fatal(err)
	}
	ev := asEvents(t, out.Events)
	if out.Total != 1 || len(ev) != 1 || ev[0].EventName != "frontend-1" || ev[0].Tier != 1 {
		t.Fatalf("exact event_name: %+v", out)
	}
	_, out, err = s.getEvents(ctx, nil, getEventsArgs{EventName: "frontend"})
	if err != nil || out.Note != "no event with event_name=frontend" {
		t.Fatalf("substring event_name: %+v", out)
	}
	_, out, err = s.getEvents(ctx, nil, getEventsArgs{UID: "uid-pg"})
	if err != nil || asEvents(t, out.Events)[0].EventName != "postgres-1" {
		t.Fatalf("exact uid: %+v", out)
	}
	_, out, err = s.getEvents(ctx, nil, getEventsArgs{InvolvedNamespace: "edge", InvolvedKind: "Pod", InvolvedName: "frontend-abc"})
	if err != nil || asEvents(t, out.Events)[0].EventUID != "uid-1" {
		t.Fatalf("exact involved: %+v", out)
	}

	_, out, err = s.getEvents(ctx, nil, getEventsArgs{Service: filter.Strings{"frontend"}, Tier: filter.Strings{"1"}})
	if err != nil || out.Total != 1 || asEvents(t, out.Events)[0].EventName != "frontend-1" {
		t.Fatalf("service+tier: %+v", out)
	}
	_, out, err = s.getEvents(ctx, nil, getEventsArgs{Outcome: filter.Strings{"remembered"}})
	if err != nil || out.Total != 1 {
		t.Fatalf("outcome: %+v", out)
	}
	_, out, err = s.getEvents(ctx, nil, getEventsArgs{Sort: "count:desc", Limit: 1})
	if err != nil || out.Total != 2 || out.NextOffset != 1 || asEvents(t, out.Events)[0].Count != 4 {
		t.Fatalf("sort+page: %+v", out)
	}
}

func TestGetServicesFiltersRefreshAndExact(t *testing.T) {
	cache := observe.NewServiceCache()
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	qn := "trial-triage-services//catalog.json::postgres"
	cache.Put(xray.Service{
		Name: "postgres", QN: qn, Blast: 0.156, BlastKnown: true,
		Tier: 2, TierKnown: true, Team: "data", Domain: "data",
		Dependents: 5, DependentsKnown: true, GraphSeverity: "info",
	}, now)
	cache.Put(xray.Service{Name: "frontend", QN: "trial-triage-services//catalog.json::frontend", Blast: 0.8, BlastKnown: true, Tier: 1, TierKnown: true, Team: "edge", Domain: "edge"}, now.Add(time.Minute))
	store := issue.NewStore()
	_, _ = store.OpenOrAppend(issue.Key{Service: "postgres", Reason: "BackOff", InvolvedKind: "Pod", InvolvedName: "pg"}, "panda", issue.ServiceInfo{Name: "postgres"}, issue.EventRef{Count: 1}, issue.Warning, now)
	closed, _ := store.OpenOrAppend(issue.Key{Service: "frontend", Reason: "BackOff", InvolvedKind: "Pod", InvolvedName: "fe"}, "panda", issue.ServiceInfo{Name: "frontend"}, issue.EventRef{Count: 1}, issue.Warning, now)
	_, _ = store.SetStatus(closed.ID, issue.StatusClosed, now)

	finder := &toolFinder{
		byName: map[string]xray.Service{"postgres": {Name: "postgres", QN: qn, Blast: 0.9, BlastKnown: true, Team: "data"}},
		byQN:   map[string]xray.Service{qn: {Name: "postgres", QN: qn, Blast: 0.9, BlastKnown: true, Team: "data"}},
		list: []xray.Service{
			{Name: "postgres", QN: qn, Blast: 0.9, BlastKnown: true, Tier: 2, TierKnown: true},
			{Name: "frontend", QN: "trial-triage-services//catalog.json::frontend", Blast: 0.4, BlastKnown: true, Tier: 1, TierKnown: true},
		},
	}
	cat := &observe.Catalog{Cache: cache, Finder: finder, Issues: store, Now: func() time.Time { return now }}
	s := New("unused", version.Info{}, zerolog.Nop(), Sources{Services: cat, Cache: cache, Location: time.UTC})
	ctx := context.Background()

	_, out, err := s.getServices(ctx, nil, getServicesArgs{Name: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	sv := asServices(t, out.Services)
	if out.Total != 1 || sv[0].Name != "postgres" || sv[0].OpenIssues != 1 {
		t.Fatalf("exact name: %+v", out)
	}
	_, out, err = s.getServices(ctx, nil, getServicesArgs{QN: qn})
	if err != nil || asServices(t, out.Services)[0].Name != "postgres" {
		t.Fatalf("exact qn: %+v", out)
	}
	_, out, err = s.getServices(ctx, nil, getServicesArgs{Name: "post"})
	if err != nil || out.Note != "no service with name=post" || out.Total != 0 {
		t.Fatalf("substring name: %+v", out)
	}

	_, out, err = s.getServices(ctx, nil, getServicesArgs{Tier: filter.Strings{"1"}, Sort: "blast_radius:desc"})
	if err != nil || out.Total != 1 || asServices(t, out.Services)[0].Name != "frontend" {
		t.Fatalf("tier 1: %+v", out)
	}
	yes := true
	_, out, err = s.getServices(ctx, nil, getServicesArgs{HasOpenIssues: &yes})
	if err != nil || out.Total != 1 || asServices(t, out.Services)[0].Name != "postgres" {
		t.Fatalf("has_open_issues: %+v", out)
	}

	_, out, err = s.getServices(ctx, nil, getServicesArgs{Name: "postgres", Refresh: true})
	if err != nil || asServices(t, out.Services)[0].BlastRadius != 0.9 {
		t.Fatalf("refresh name: %+v", out)
	}
	finder.err = errors.New("down")
	_, out, err = s.getServices(ctx, nil, getServicesArgs{Refresh: true, Query: "services", Order: "blast_radius:desc"})
	if err != nil || out.Note != "x-ray search failed; returned cached services" || out.Total == 0 {
		t.Fatalf("refresh fail: %+v", out)
	}
}

func TestMCPToolsRoundTrip(t *testing.T) {
	store := issue.NewStore()
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	iss, _ := store.OpenOrAppend(issue.Key{Service: "frontend", Reason: "BackOff", InvolvedKind: "Pod", InvolvedName: "frontend"}, "panda", issue.ServiceInfo{Name: "frontend"}, issue.EventRef{EventName: "frontend-1", Count: 2}, issue.Warning, now)
	buf := observe.NewEventBuffer(10)
	buf.Record(observe.EventRecord{
		EventName: "frontend-1", EventUID: "uid-1", EventNamespace: "edge",
		Type: "Warning", Reason: "BackOff", InvolvedKind: "Pod", InvolvedNamespace: "edge", InvolvedName: "frontend",
		Count: 2, LastSeen: now, Outcome: "issue:" + iss.ID, Service: "frontend",
	})
	cache := observe.NewServiceCache()
	cache.Put(xray.Service{Name: "frontend", QN: "map//::frontend", Blast: 0.3, BlastKnown: true}, now)
	s := New("unused", version.Info{Version: "1.2.3"}, zerolog.Nop(), Sources{
		Issues:   store,
		Events:   buf,
		Services: &observe.Catalog{Cache: cache},
		Cache:    cache,
		Location: time.UTC,
	})
	hs := httptest.NewServer(s.Handler())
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
	for _, name := range []string{"get_version", "get_issues", "get_events", "get_services", "get_dependencies"} {
		if !have[name] {
			t.Fatalf("missing tool %s in %+v", name, tools)
		}
	}

	res, err := mgr.CallTool(ctx, "local", "get_issues", map[string]any{"issue_id": iss.ID})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("get_issues: %+v err=%v", res, err)
	}
	var issues getIssuesOut
	decode(t, res.StructuredContent, &issues)
	if issues.Total != 1 || asIssues(t, issues.Issues)[0].IssueID != iss.ID {
		t.Fatalf("round-trip get_issues: %+v", issues)
	}

	res, err = mgr.CallTool(ctx, "local", "get_events", map[string]any{"event_name": "frontend-1"})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("get_events: %+v err=%v", res, err)
	}
	var events getEventsOut
	decode(t, res.StructuredContent, &events)
	if asEvents(t, events.Events)[0].EventUID != "uid-1" {
		t.Fatalf("round-trip get_events: %+v", events)
	}

	res, err = mgr.CallTool(ctx, "local", "get_services", map[string]any{"qn": "map//::frontend"})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("get_services: %+v err=%v", res, err)
	}
	var svcs getServicesOut
	decode(t, res.StructuredContent, &svcs)
	if asServices(t, svcs.Services)[0].Name != "frontend" {
		t.Fatalf("round-trip get_services: %+v", svcs)
	}

	res, err = mgr.CallTool(ctx, "local", "get_issues", map[string]any{"status": "nope"})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected validation IsError, got %+v", res)
	}
}

func asIssues(t *testing.T, v any) []IssueView {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out []IssueView
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("issues %s: %v", b, err)
	}
	return out
}

func asEvents(t *testing.T, v any) []EventView {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out []EventView
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("events %s: %v", b, err)
	}
	return out
}

func asServices(t *testing.T, v any) []ServiceView {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out []ServiceView
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("services %s: %v", b, err)
	}
	return out
}

func asMaps(t *testing.T, v any) []map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("maps %s: %v", b, err)
	}
	return out
}

func ids(views []IssueView) []string {
	out := make([]string, len(views))
	for i, v := range views {
		out[i] = v.ID()
	}
	return out
}

func (v IssueView) ID() string { return v.IssueID }

func decode(t *testing.T, v any, dest any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, dest); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
}

type toolFinder struct {
	byName map[string]xray.Service
	byQN   map[string]xray.Service
	list   []xray.Service
	err    error
}

func (f *toolFinder) FindService(_ context.Context, name, _ string, _ []string) (*xray.Service, error) {
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.byName[name]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (f *toolFinder) SearchServices(_ context.Context, _, _ string, _ int) ([]xray.Service, error) {
	if f.err != nil {
		return nil, f.err
	}
	return append([]xray.Service(nil), f.list...), nil
}

func (f *toolFinder) GetServiceByQN(_ context.Context, qn string) (*xray.Service, error) {
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.byQN[qn]
	if !ok {
		return nil, nil
	}
	return &s, nil
}
