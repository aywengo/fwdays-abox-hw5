package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/triageagent-dev/alwayson/internal/observe"
)

const (
	depUp   = "up"
	depDown = "down"
	depBoth = "both"
)

func (s *Server) getDependencies(ctx context.Context, _ *mcp.CallToolRequest, in getDependenciesArgs) (*mcp.CallToolResult, getDependenciesOut, error) {
	empty := getDependenciesOut{Upstream: []DependencyHop{}, Downstream: []DependencyHop{}}
	name, qn := strings.TrimSpace(in.Name), strings.TrimSpace(in.QN)
	if name == "" && qn == "" {
		return nil, empty, fmt.Errorf("name or qn is required")
	}
	dir, err := parseDirection(in.Direction)
	if err != nil {
		return nil, empty, err
	}
	depth := in.Depth
	if depth <= 0 {
		depth = 1
	}
	if depth > 3 {
		depth = 3
	}
	empty.Direction, empty.Depth = dir, depth
	if s == nil || s.src.Services == nil {
		empty.Note = "service catalog is not configured"
		return nil, empty, nil
	}

	seed, note, ok := s.lookupService(ctx, name, qn)
	if !ok {
		if note == "" {
			note = "no service with name=" + name
			if qn != "" {
				note = "no service with qn=" + qn
			}
		}
		empty.Service, empty.QN, empty.Note = name, qn, note
		return nil, empty, nil
	}

	index := s.serviceIndex()
	index[depKey(seed)] = seed
	out := getDependenciesOut{
		Service:    seed.Name,
		QN:         seed.QN,
		Direction:  dir,
		Depth:      depth,
		Upstream:   []DependencyHop{},
		Downstream: []DependencyHop{},
		Note:       note,
	}
	if dir == depUp || dir == depBoth {
		out.Upstream = s.walkDeps(ctx, seed, depUp, depth, index)
	}
	if dir == depDown || dir == depBoth {
		out.Downstream = s.walkDeps(ctx, seed, depDown, depth, index)
	}
	return nil, out, nil
}

func parseDirection(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", depBoth:
		return depBoth, nil
	case depUp, "upstream":
		return depUp, nil
	case depDown, "downstream":
		return depDown, nil
	default:
		return "", fmt.Errorf("direction must be up, down, or both")
	}
}

func (s *Server) lookupService(ctx context.Context, name, qn string) (observe.ServiceRecord, string, bool) {
	recs, note := s.src.Services.Query(ctx, observe.ServiceQuery{Name: name, QN: qn, Refresh: true})
	if len(recs) == 0 {
		return observe.ServiceRecord{}, note, false
	}
	return recs[0], note, true
}

func (s *Server) serviceIndex() map[string]observe.ServiceRecord {
	out := map[string]observe.ServiceRecord{}
	if s == nil || s.src.Services == nil {
		return out
	}
	for _, rec := range s.src.Services.ListCached() {
		if rec.Name != "" {
			out[rec.Name] = rec
		}
		if rec.QN != "" {
			out[rec.QN] = rec
		}
	}
	return out
}

type depItem struct {
	rec  observe.ServiceRecord
	dist int
	via  string
}

func (s *Server) walkDeps(ctx context.Context, seed observe.ServiceRecord, dir string, depth int, index map[string]observe.ServiceRecord) []DependencyHop {
	seen := map[string]bool{}
	markSeen(seen, seed)
	var q []depItem
	for _, id := range depEdges(seed, dir) {
		rec := s.resolveDep(ctx, id, index)
		if markSeen(seen, rec) {
			continue
		}
		q = append(q, depItem{rec: rec, dist: 1, via: seed.Name})
	}
	out := []DependencyHop{}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		out = append(out, DependencyHop{Name: firstNonEmpty(cur.rec.Name, cur.rec.QN), QN: cur.rec.QN, Distance: cur.dist, Via: cur.via})
		if cur.dist >= depth {
			continue
		}
		rec := s.freshEdges(ctx, cur.rec, index)
		for _, id := range depEdges(rec, dir) {
			nxt := s.resolveDep(ctx, id, index)
			if markSeen(seen, nxt) {
				continue
			}
			q = append(q, depItem{rec: nxt, dist: cur.dist + 1, via: firstNonEmpty(rec.Name, rec.QN)})
		}
	}
	return out
}

func depEdges(rec observe.ServiceRecord, dir string) []string {
	if dir == depUp {
		return rec.Upstream
	}
	return rec.Downstream
}

func (s *Server) resolveDep(ctx context.Context, id string, index map[string]observe.ServiceRecord) observe.ServiceRecord {
	id = strings.TrimSpace(id)
	if rec, ok := index[id]; ok {
		return rec
	}
	name, qn := id, ""
	if looksLikeQN(id) {
		qn, name = id, ""
	}
	if rec, _, ok := s.lookupService(ctx, name, qn); ok {
		index[depKey(rec)] = rec
		if rec.Name != "" {
			index[rec.Name] = rec
		}
		if rec.QN != "" {
			index[rec.QN] = rec
		}
		return rec
	}
	rec := observe.ServiceRecord{Name: id}
	if looksLikeQN(id) {
		rec.QN = id
		rec.Name = qnSuffix(id)
	}
	index[id] = rec
	return rec
}

func (s *Server) freshEdges(ctx context.Context, rec observe.ServiceRecord, index map[string]observe.ServiceRecord) observe.ServiceRecord {
	if len(rec.Upstream) > 0 || len(rec.Downstream) > 0 {
		return rec
	}
	got, _, ok := s.lookupService(ctx, rec.Name, rec.QN)
	if !ok {
		return rec
	}
	index[depKey(got)] = got
	if got.Name != "" {
		index[got.Name] = got
	}
	if got.QN != "" {
		index[got.QN] = got
	}
	return got
}

func looksLikeQN(s string) bool {
	return strings.Contains(s, "//") || strings.Contains(s, "::")
}

func qnSuffix(qn string) string {
	if i := strings.LastIndex(qn, "::"); i >= 0 && i+2 < len(qn) {
		return qn[i+2:]
	}
	if i := strings.LastIndex(qn, "/"); i >= 0 && i+1 < len(qn) {
		return qn[i+1:]
	}
	return qn
}

func depKey(rec observe.ServiceRecord) string {
	if rec.QN != "" {
		return rec.QN
	}
	return rec.Name
}

func markSeen(seen map[string]bool, rec observe.ServiceRecord) bool {
	for _, k := range []string{rec.QN, rec.Name} {
		if k != "" && seen[k] {
			return true
		}
	}
	for _, k := range []string{rec.QN, rec.Name} {
		if k != "" {
			seen[k] = true
		}
	}
	return false
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
