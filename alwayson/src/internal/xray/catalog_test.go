package xray

import (
	"encoding/json"
	"strings"
	"testing"
)

// Official search_graph hit shape from x-ray, with catalog metadata in the preview.
const officialFrontendSearchJSON = `{
  "results": [
    {
      "file": "otel-demo-services.catalog.json",
      "kind": "service",
      "line": 0,
      "preview": "frontend blast_radius:0.156 severity:info tier:1 dependents:5 team:edge domain:edge Service src/frontend (compose service frontend). Calls ad (env AD_ADDR); cart (env CART_ADDR, gRPC CartService); che…",
      "qn": "otel-demo-services//otel-demo-services.catalog.json::frontend",
      "repo": "otel-demo-services",
      "score": 0.52764016,
      "title": "frontend"
    }
  ]
}`

func officialFrontendHit(t *testing.T) Hit {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(officialFrontendSearchJSON), &body); err != nil {
		t.Fatal(err)
	}
	hits := parseHits(body)
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	return hits[0]
}

func TestParseOfficialSearchHitPreviewTokens(t *testing.T) {
	h := officialFrontendHit(t)
	if h.Kind != "service" || h.Title != "frontend" {
		t.Fatalf("kind/title = %q %q", h.Kind, h.Title)
	}
	if h.QN != "otel-demo-services//otel-demo-services.catalog.json::frontend" {
		t.Fatalf("qn = %q", h.QN)
	}
	if !h.BlastKnown || h.Blast != 0.156 {
		t.Fatalf("blast = %v known=%v, want 0.156", h.Blast, h.BlastKnown)
	}
	if h.GraphSeverity != "info" {
		t.Fatalf("graph severity = %q", h.GraphSeverity)
	}
	if !h.TierKnown || h.Tier != 1 {
		t.Fatalf("tier = %v known=%v", h.Tier, h.TierKnown)
	}
	if !h.DependentsKnown || h.Dependents != 5 {
		t.Fatalf("dependents = %v known=%v", h.Dependents, h.DependentsKnown)
	}
	if h.Team != "edge" || h.Domain != "edge" {
		t.Fatalf("team/domain = %q %q", h.Team, h.Domain)
	}
	if !strings.HasPrefix(h.Description, "Service src/frontend") {
		t.Fatalf("description should be the preview remainder, got %q", h.Description)
	}
	if strings.Contains(h.Description, "blast_radius") || strings.Contains(h.Description, "severity:info") {
		t.Fatalf("description still contains catalog tokens: %q", h.Description)
	}
	if pickServiceHit([]Hit{h}, "frontend", "", nil) == nil {
		t.Fatal("title frontend should match")
	}
	if issueSev := issueFromBlast(h.Blast); issueSev != "info" {
		t.Fatalf("blast 0.156 should map to info (remember only), got %s", issueSev)
	}
}

func TestParsePreviewBlastThresholds(t *testing.T) {
	cases := []struct {
		blast string
		want  string
	}{
		{"0.2", "warning"},
		{"0.5", "critical"},
		{"0.156", "info"},
		{"0.199", "info"},
		{"0.499", "warning"},
	}
	for _, tc := range cases {
		preview := "frontend blast_radius:" + tc.blast + " severity:info tier:1 dependents:5 team:edge domain:edge Service src/frontend"
		h := parseHits(map[string]any{"results": []any{
			map[string]any{"kind": "service", "title": "frontend", "qn": "repo//cat.json::frontend", "preview": preview, "score": 0.5},
		}})
		if len(h) != 1 || !h[0].BlastKnown {
			t.Fatalf("blast %s: %+v", tc.blast, h)
		}
		if got := issueFromBlast(h[0].Blast); got != tc.want {
			t.Fatalf("blast %s: got %s want %s", tc.blast, got, tc.want)
		}
	}
}

func issueFromBlast(b float64) string {
	// Mirrors default --threshold-warning 0.2 / --threshold-critical 0.5.
	switch {
	case b >= 0.5:
		return "critical"
	case b >= 0.2:
		return "warning"
	default:
		return "info"
	}
}

func TestPickServiceRequiresKindServiceAndTitleOrQN(t *testing.T) {
	frontend := officialFrontendHit(t)

	// Non-service kinds are ignored even when the title and preview match.
	external := frontend
	external.Kind = "ExternalService"
	if pickServiceHit([]Hit{external}, "frontend", "", nil) != nil {
		t.Fatal("ExternalService must not match kind=service")
	}
	fileHit := frontend
	fileHit.Kind = "file"
	if pickServiceHit([]Hit{fileHit}, "frontend", "", nil) != nil {
		t.Fatal("file kind must not match")
	}

	// A higher-scoring hit that only mentions the name in the preview must lose
	// to an exact title match.
	noise := Hit{
		Kind:    "service",
		Title:   "cart",
		QN:      "otel-demo-services//otel-demo-services.catalog.json::cart",
		Preview: "cart talks to frontend blast_radius:0.9",
		Score:   0.99,
	}
	got := pickServiceHit([]Hit{noise, frontend}, "frontend", "", nil)
	if got == nil || got.Title != "frontend" {
		t.Fatalf("wanted title match, got %+v", got)
	}

	// qn suffix after :: matches when the title does not.
	qnOnly := Hit{
		Kind:  "service",
		Title: "Frontend Service",
		QN:    "otel-demo-services//otel-demo-services.catalog.json::frontend",
		Score: 0.1,
	}
	got = pickServiceHit([]Hit{qnOnly}, "frontend", "", nil)
	if got == nil {
		t.Fatal("qn ::frontend should match")
	}

	// Substring / preview-only hits do not match.
	if pickServiceHit([]Hit{noise}, "frontend", "", nil) != nil {
		t.Fatal("preview substring must not match")
	}
}

func TestParsePreviewMetaSkipsLeadingName(t *testing.T) {
	m := parsePreviewMeta("frontend blast_radius:0.156 severity:info tier:1 dependents:5 team:edge domain:edge Service src/frontend")
	if !m.BlastKnown || m.Blast != 0.156 || m.GraphSeverity != "info" || m.Tier != 1 || m.Dependents != 5 || m.Team != "edge" || m.Domain != "edge" {
		t.Fatalf("meta = %+v", m)
	}
	if m.Description != "Service src/frontend" {
		t.Fatalf("description = %q", m.Description)
	}
}

func TestMetaFromAttrsParsesStringAndNumeric(t *testing.T) {
	m := metaFromAttrs(map[string]string{
		"blast_radius": "0.156",
		"dependents":   "5",
		"domain":       "edge",
		"severity":     "info",
		"team":         "edge",
		"tier":         "1",
	})
	if !m.BlastKnown || m.Blast != 0.156 || m.Dependents != 5 || m.Tier != 1 || m.Team != "edge" || m.Domain != "edge" || m.GraphSeverity != "info" {
		t.Fatalf("string attrs = %+v", m)
	}
	m = metaFromAnyMap(map[string]any{
		"blast_radius": 0.156,
		"dependents":   5,
		"tier":         1,
		"team":         "edge",
		"domain":       "edge",
		"severity":     "info",
	})
	if !m.BlastKnown || m.Blast != 0.156 || m.Dependents != 5 || m.Tier != 1 {
		t.Fatalf("numeric attrs = %+v", m)
	}
}

func TestQNSuffixAndMapFilterForRouterShape(t *testing.T) {
	qn := "trial-triage-services//trial-triage-services.catalog.json::postgres"
	if got := qnSuffix(qn); got != "postgres" {
		t.Fatalf("qnSuffix(%q) = %q, want postgres", qn, got)
	}
	hit := Hit{Kind: "service", Title: "Postgres", QN: qn, Score: 0.5}
	if pickServiceHit([]Hit{hit}, "postgres", "", nil) == nil {
		t.Fatal("qn suffix after :: should match postgres")
	}

	wrong := Hit{Kind: "service", Title: "postgres", QN: "other-map//catalog.json::postgres", Score: 0.9}
	right := Hit{Kind: "service", Title: "postgres", QN: qn, Score: 0.1}
	filtered := filterHitsByMap([]Hit{wrong, right}, "trial-triage-services")
	if len(filtered) != 1 || filtered[0].QN != qn {
		t.Fatalf("filterHitsByMap = %+v", filtered)
	}
	if got := filterHitsByMap([]Hit{wrong, right}, ""); len(got) != 2 {
		t.Fatalf("empty map should keep all hits, got %d", len(got))
	}
	if got := filterHitsByMap([]Hit{wrong}, "trial-triage-services"); len(got) != 0 {
		t.Fatalf("out-of-map hits should be dropped, got %+v", got)
	}
}
