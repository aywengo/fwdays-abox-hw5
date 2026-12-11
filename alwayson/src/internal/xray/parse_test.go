package xray

import "testing"

func TestParseHitsBlastFromSearchHit(t *testing.T) {
	cases := []struct {
		name string
		hit  map[string]any
		want float64
	}{
		{"blast field", map[string]any{"qn": "map//svc/api", "kind": "Service", "title": "api", "blast": 0.4}, 0.4},
		{"blast_radius field", map[string]any{"qn": "map//svc/api", "title": "api", "blast_radius": 0.5}, 0.5},
		{"attrs.blast", map[string]any{"qn": "map//svc/api", "title": "api", "attrs": map[string]any{"blast": "0.3"}}, 0.3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := parseHits(map[string]any{"results": []any{tc.hit}})
			if len(hits) != 1 || !hits[0].BlastKnown || hits[0].Blast != tc.want {
				t.Fatalf("hits = %+v, want blast %v known", hits, tc.want)
			}
		})
	}
}

func TestParseHitsMissingBlast(t *testing.T) {
	hits := parseHits(map[string]any{
		"results": []any{
			map[string]any{"qn": "map//svc/api", "kind": "Service", "title": "api", "preview": "frontend API", "score": 0.9},
		},
	})
	if len(hits) != 1 || hits[0].BlastKnown || hits[0].Blast != 0 {
		t.Fatalf("missing blast should be unknown/0, got %+v", hits)
	}
	if pickServiceHit(hits, "api", "ate-system", nil) == nil {
		t.Fatal("expected a hit")
	}
}

func TestParseNodeEdgesWithoutUsingBlastForIngest(t *testing.T) {
	n := parseNode(map[string]any{
		"qn":        "map//svc/api",
		"title":     "api",
		"content":   "frontend API",
		"attrs":     map[string]any{"blast_radius": "0.4"},
		"calls":     []any{"map//svc/db"},
		"called_by": []any{"map//svc/web"},
	})
	if len(n.Downstream) != 1 || n.Downstream[0] != "map//svc/db" {
		t.Fatalf("downstream = %v", n.Downstream)
	}
	if len(n.Upstream) != 1 || n.Upstream[0] != "map//svc/web" {
		t.Fatalf("upstream = %v", n.Upstream)
	}
}

func TestParseImpactDoesNotDeriveBlast(t *testing.T) {
	up, down := parseImpact(map[string]any{
		"count": 3,
		"impacted": []any{
			map[string]any{"QN": "map//svc/api", "Depth": 0},
			map[string]any{"QN": "map//svc/web", "Depth": 1},
			map[string]any{"QN": "map//svc/job", "Depth": 1},
		},
	}, "map//svc/api")
	if len(up) != 2 {
		t.Fatalf("up = %v", up)
	}
	if len(down) != 0 {
		t.Fatalf("down = %v", down)
	}
}

func TestParseBlastPercentageAndYAML(t *testing.T) {
	if r, ok := parseBlastValue("40%"); !ok || r != 0.4 {
		t.Fatalf("40%% = %v %v", r, ok)
	}
	if r, ok := blastFromText("name: api\nblast_radius: 0.5\n"); !ok || r != 0.5 {
		t.Fatalf("yaml blast = %v %v", r, ok)
	}
}

func TestPickServiceIgnoresUnrelated(t *testing.T) {
	hits := []Hit{{QN: "map//svc/other", Title: "other", Kind: "Service", Score: 1}}
	if pickServiceHit(hits, "api", "", nil) != nil {
		t.Fatal("unrelated hit should not match")
	}
}
