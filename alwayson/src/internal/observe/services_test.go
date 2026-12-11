package observe

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/triageagent-dev/alwayson/internal/xray"
)

type fakeFinder struct {
	byName map[string]xray.Service
	byQN   map[string]xray.Service
	list   []xray.Service
	err    error

	lastQuery, lastOrder string
	lastLimit            int
	lastQN, lastName     string
}

func (f *fakeFinder) FindService(_ context.Context, name, _ string, _ []string) (*xray.Service, error) {
	f.lastName = name
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.byName[name]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

func (f *fakeFinder) SearchServices(_ context.Context, query, order string, limit int) ([]xray.Service, error) {
	f.lastQuery, f.lastOrder, f.lastLimit = query, order, limit
	if f.err != nil {
		return nil, f.err
	}
	return append([]xray.Service(nil), f.list...), nil
}

func (f *fakeFinder) GetServiceByQN(_ context.Context, qn string) (*xray.Service, error) {
	f.lastQN = qn
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.byQN[qn]
	if !ok {
		return nil, nil
	}
	return &s, nil
}

type fakeCounter map[string]int

func (c fakeCounter) CountOpenByService() map[string]int { return c }

func TestCatalogExactNameAndQN(t *testing.T) {
	cache := NewServiceCache()
	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	pg := xray.Service{
		Name: "postgres", QN: "trial-triage-services//catalog.json::postgres",
		Blast: 0.156, BlastKnown: true, Tier: 1, TierKnown: true,
		Team: "edge", Domain: "data", Dependents: 5, DependentsKnown: true,
		GraphSeverity: "info",
	}
	fe := xray.Service{
		Name: "frontend", QN: "trial-triage-services//catalog.json::frontend",
		Blast: 0.8, BlastKnown: true,
	}
	cache.Put(pg, now)
	cache.Put(fe, now.Add(time.Minute))
	cat := &Catalog{Cache: cache, Issues: fakeCounter{"postgres": 2, "frontend": 0}, Now: func() time.Time { return now }}

	recs, note := cat.Query(context.Background(), ServiceQuery{Name: "postgres"})
	if note != "" || len(recs) != 1 || recs[0].Name != "postgres" || recs[0].OpenIssues != 2 {
		t.Fatalf("exact name: recs=%+v note=%q", recs, note)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{QN: pg.QN})
	if note != "" || len(recs) != 1 || recs[0].Name != "postgres" {
		t.Fatalf("exact qn: recs=%+v note=%q", recs, note)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{Name: "post"})
	if len(recs) != 0 || note != "no service with name=post" {
		t.Fatalf("substring name: recs=%+v note=%q", recs, note)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{QN: "missing"})
	if len(recs) != 0 || note != "no service with qn=missing" {
		t.Fatalf("missing qn: recs=%+v note=%q", recs, note)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{Name: "frontend", QN: pg.QN})
	if len(recs) != 0 || note != "no service with qn="+pg.QN {
		t.Fatalf("name/qn mismatch: recs=%+v note=%q", recs, note)
	}

	list, note := cat.Query(context.Background(), ServiceQuery{Order: "blast_radius:desc", Limit: 1})
	if note != "" || len(list) != 1 || list[0].Name != "frontend" {
		t.Fatalf("list blast desc limit: %+v note=%q", list, note)
	}
}

func TestCatalogRefresh(t *testing.T) {
	cache := NewServiceCache()
	now := time.Date(2026, 12, 1, 17, 30, 0, 0, time.UTC)
	cached := xray.Service{Name: "postgres", QN: "map//::postgres", Blast: 0.1, BlastKnown: true}
	cache.Put(cached, now)
	live := xray.Service{Name: "postgres", QN: "map//::postgres", Blast: 0.9, BlastKnown: true, Team: "data"}
	front := xray.Service{Name: "frontend", QN: "map//::frontend", Blast: 0.4, BlastKnown: true}
	finder := &fakeFinder{
		byName: map[string]xray.Service{"postgres": live},
		byQN:   map[string]xray.Service{live.QN: live},
		list:   []xray.Service{live, front},
	}
	cat := &Catalog{Cache: cache, Finder: finder, Now: func() time.Time { return now }}

	recs, note := cat.Query(context.Background(), ServiceQuery{Name: "postgres", Refresh: true})
	if note != "" || len(recs) != 1 || recs[0].Blast != 0.9 || finder.lastName != "postgres" {
		t.Fatalf("refresh by name: %+v note=%q lastName=%q", recs, note, finder.lastName)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{QN: live.QN, Refresh: true})
	if note != "" || len(recs) != 1 || finder.lastQN != live.QN {
		t.Fatalf("refresh by qn: %+v note=%q lastQN=%q", recs, note, finder.lastQN)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{Refresh: true, Order: "blast_radius:desc", Limit: 10})
	if note != "" || len(recs) != 2 || recs[0].Name != "postgres" || finder.lastQuery != "services" || finder.lastOrder != "blast_radius:desc" || finder.lastLimit != 10 {
		t.Fatalf("refresh list: %+v note=%q finder=%+v", recs, note, finder)
	}

	finder.err = errors.New("x-ray down")
	recs, note = cat.Query(context.Background(), ServiceQuery{Name: "postgres", Refresh: true})
	if len(recs) != 1 || recs[0].Name != "postgres" || note != "x-ray lookup failed; returned cached service" {
		t.Fatalf("refresh fail fallback: %+v note=%q", recs, note)
	}
	recs, note = cat.Query(context.Background(), ServiceQuery{Refresh: true})
	if len(recs) == 0 || note != "x-ray search failed; returned cached services" {
		t.Fatalf("refresh list fail: %+v note=%q", recs, note)
	}

	noXray := &Catalog{Cache: cache}
	recs, note = noXray.Query(context.Background(), ServiceQuery{Refresh: true})
	if note != "x-ray is not configured; returned cached services" || len(recs) == 0 {
		t.Fatalf("no finder refresh: %+v note=%q", recs, note)
	}

	empty, note := (*Catalog)(nil).Query(context.Background(), ServiceQuery{})
	if empty != nil || note != "service catalog is not configured" {
		t.Fatalf("nil catalog: %+v note=%q", empty, note)
	}
}
