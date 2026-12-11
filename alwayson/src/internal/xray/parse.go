package xray

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type nodeView struct {
	QN         string
	Kind       string
	Title      string
	Content    string
	Attrs      map[string]string
	Blast      float64
	hasBlast   bool
	Upstream   []string
	Downstream []string
}

func (n *nodeView) BlastOK() (float64, bool) {
	if n == nil {
		return 0, false
	}
	return n.Blast, n.hasBlast
}

func decodeResult(res *mcp.CallToolResult) (map[string]any, error) {
	if res == nil {
		return nil, fmt.Errorf("empty tool result")
	}
	if res.IsError {
		return nil, fmt.Errorf("tool error: %s", resultText(res))
	}
	if res.StructuredContent != nil {
		if m, ok := asMap(res.StructuredContent); ok {
			return m, nil
		}
	}
	text := strings.TrimSpace(resultText(res))
	if text == "" {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		// Non-JSON text: wrap it so callers can still read something.
		return map[string]any{"text": text}, nil
	}
	if m, ok := asMap(v); ok {
		return m, nil
	}
	return map[string]any{"value": v}, nil
}

func resultText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if c == nil {
			continue
		}
		switch t := c.(type) {
		case *mcp.TextContent:
			b.WriteString(t.Text)
		default:
			// Fall back to JSON in case the SDK adds other text-like types.
			raw, err := json.Marshal(c)
			if err != nil {
				continue
			}
			var probe struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(raw, &probe) == nil && probe.Text != "" {
				b.WriteString(probe.Text)
			}
		}
	}
	return b.String()
}

func asMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	switch m := v.(type) {
	case map[string]any:
		if m == nil {
			return nil, false
		}
		return m, true
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out, true
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil || out == nil {
			return nil, false
		}
		return out, true
	}
}

func parseHits(body map[string]any) []Hit {
	if body == nil {
		return nil
	}
	raw, ok := body["results"]
	if !ok {
		raw = body["hits"]
	}
	arr, ok := asSlice(raw)
	if !ok {
		return nil
	}
	var out []Hit
	for _, item := range arr {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		h := Hit{
			QN:      strField(m, "qn", "QN"),
			Kind:    strField(m, "kind", "Kind"),
			Title:   strField(m, "title", "Title"),
			Preview: strField(m, "preview", "Preview"),
			Repo:    strField(m, "repo", "Repo"),
			Parent:  strField(m, "parent", "Parent"),
			Score:   numField(m, "score", "Score"),
		}
		parsePreviewMeta(h.Preview).applyHit(&h)
		attrs := parsePreviewAttrs(h.Preview)
		if more, ok := stringMap(m["attrs"]); ok {
			metaFromAttrs(more).applyHit(&h)
			if attrs == nil {
				attrs = map[string]string{}
			}
			for k, v := range more {
				if strings.TrimSpace(v) != "" {
					attrs[k] = v
				}
			}
		}
		h.Attrs = attrs
		if r, ok := blastFromHit(m); ok && !h.BlastKnown {
			h.Blast, h.BlastKnown = r, true
		}
		if h.QN != "" || h.Title != "" || h.BlastKnown {
			out = append(out, h)
		}
	}
	return out
}

func parseNode(body map[string]any) *nodeView {
	if body == nil {
		return &nodeView{}
	}
	// Some servers wrap the node: {node:{...}} or {result:{...}}.
	if inner, ok := asMap(body["node"]); ok {
		body = inner
	} else if inner, ok := asMap(body["result"]); ok && strField(inner, "qn") != "" {
		body = inner
	}
	n := &nodeView{
		QN:      strField(body, "qn", "QN"),
		Kind:    strField(body, "kind", "Kind"),
		Title:   strField(body, "title", "Title"),
		Content: strField(body, "content", "Content", "description", "Description", "body", "text"),
	}
	if attrs, ok := stringMap(body["attrs"]); ok {
		n.Attrs = attrs
		if n.Title == "" {
			n.Title = firstNonEmpty(attrs["title"], attrs["name"])
		}
		if n.Content == "" {
			n.Content = firstNonEmpty(attrs["description"], attrs["summary"], attrs["content"])
		}
	}
	// Attrs are the primary source for blast_radius. Top-level fields and
	// content text only fill it when attrs lack the key.
	if r, ok := blastFromMap(attrsToAny(n.Attrs)); ok {
		n.Blast, n.hasBlast = r, true
	} else if r, ok := blastFromMap(body); ok {
		n.Blast, n.hasBlast = r, true
	} else if r, ok := blastFromText(n.Content); ok {
		n.Blast, n.hasBlast = r, true
	}
	// calls = downstream; called_by = upstream. Also accept aliases.
	n.Downstream = uniqueStrings(append(strList(body, "calls", "downstream", "depends_on", "dependencies"),
		edgeNames(body, "downstream", "depends_on")...))
	n.Upstream = uniqueStrings(append(strList(body, "called_by", "upstream", "depended_by", "dependents"),
		edgeNames(body, "upstream", "depended_by")...))
	return n
}

func parseImpact(body map[string]any, seed string) (up, down []string) {
	if body == nil {
		return nil, nil
	}
	arr, _ := asSlice(body["impacted"])
	var others []string
	for _, item := range arr {
		qn := ""
		switch v := item.(type) {
		case string:
			qn = v
		default:
			if m, okm := asMap(v); okm {
				qn = strField(m, "QN", "qn", "name", "title")
			}
		}
		if qn == "" || strings.EqualFold(qn, seed) {
			continue
		}
		others = append(others, qn)
	}
	// Impact is bidirectional; without per-edge direction we treat impacted
	// nodes as upstream (what a failure would reach). Downstream stays empty
	// unless the node already supplied it. Blast is never taken from impact.
	return uniqueStrings(others), down
}

// blastFromHit reads a numeric blast from a search_graph hit. The preferred
// field is "blast"; aliases and attrs.<name> are also accepted.
func blastFromHit(m map[string]any) (float64, bool) {
	if r, ok := blastFromMap(m); ok {
		return r, true
	}
	if attrs, ok := stringMap(m["attrs"]); ok {
		return blastFromMap(attrsToAny(attrs))
	}
	if nested, ok := asMap(m["attrs"]); ok {
		return blastFromMap(nested)
	}
	return 0, false
}

func parseNotes(body map[string]any) []Note {
	if body == nil {
		return nil
	}
	arr, ok := asSlice(body["notes"])
	if !ok {
		return nil
	}
	var out []Note
	for _, item := range arr {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		n := Note{
			QN:    strField(m, "qn"),
			At:    strField(m, "at"),
			Text:  strField(m, "text", "body", "content"),
			Title: strField(m, "title"),
		}
		if attrs, ok := stringMap(m["attrs"]); ok {
			n.Attrs = attrs
		}
		out = append(out, n)
	}
	return out
}

func parseSkills(body map[string]any) []Skill {
	if body == nil {
		return nil
	}
	arr, ok := asSlice(body["skills"])
	if !ok {
		arr, ok = asSlice(body["results"])
	}
	if !ok {
		return nil
	}
	var out []Skill
	for _, item := range arr {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		out = append(out, Skill{
			Name:        strField(m, "name", "title"),
			Description: strField(m, "description", "preview"),
			QN:          strField(m, "qn"),
			Markdown:    strField(m, "markdown", "content", "text"),
		})
	}
	return out
}

func parseSkill(body map[string]any) Skill {
	if body == nil {
		return Skill{}
	}
	if inner, ok := asMap(body["skill"]); ok {
		body = inner
	}
	return Skill{
		Name:        strField(body, "name", "title"),
		Description: strField(body, "description"),
		QN:          strField(body, "qn"),
		Markdown:    strField(body, "markdown", "content", "text"),
	}
}

func pickServiceHit(hits []Hit, name, namespace string, candidates []string) *Hit {
	if len(hits) == 0 {
		return nil
	}
	want := make([]string, 0, 1+len(candidates))
	if name != "" {
		want = append(want, strings.ToLower(strings.TrimSpace(name)))
	}
	for _, c := range candidates {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "" {
			want = append(want, c)
		}
	}
	var best *Hit
	bestScore := -1e9
	for i := range hits {
		h := &hits[i]
		if !isServiceKind(h.Kind) {
			continue
		}
		matched := false
		score := h.Score
		for _, w := range want {
			if w == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(h.Title), w) {
				matched = true
				score += 10
				break
			}
			if suf := qnSuffix(h.QN); suf != "" && strings.EqualFold(suf, w) {
				matched = true
				score += 8
				break
			}
		}
		if !matched {
			continue
		}
		hay := strings.ToLower(h.QN + " " + h.Title)
		if namespace != "" && strings.Contains(hay, strings.ToLower(namespace)) {
			score += 2
		}
		if score > bestScore {
			bestScore = score
			best = h
		}
	}
	return best
}

// qnSuffix is the service identity after the last "::" in a qualified name.
// Works for shapes like "<map>//<file>::<name>".
func qnSuffix(qn string) string {
	s := strings.TrimSpace(qn)
	if i := strings.LastIndex(s, "::"); i >= 0 {
		return s[i+2:]
	}
	return ""
}

// filterHitsByMap drops hits whose qn does not start with "<map>//" when a
// graph map is configured. An empty map leaves the list unchanged.
func filterHitsByMap(hits []Hit, graphMap string) []Hit {
	graphMap = strings.TrimSpace(graphMap)
	if graphMap == "" || len(hits) == 0 {
		return hits
	}
	prefix := graphMap + "//"
	var out []Hit
	for _, h := range hits {
		if strings.HasPrefix(h.QN, prefix) {
			out = append(out, h)
		}
	}
	return out
}

func qnTail(qn string) string {
	s := qn
	if i := strings.LastIndex(s, "::"); i >= 0 {
		s = s[i+2:]
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

func looksLikeName(title, name string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	n := strings.ToLower(strings.TrimSpace(name))
	return t != "" && (t == n || strings.Contains(t, n))
}

func blastFromMap(m map[string]any) (float64, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range []string{"blast_radius", "blastRadius", "blast", "radius"} {
		if v, ok := m[k]; ok {
			if r, ok := parseBlastValue(v); ok {
				return r, true
			}
		}
	}
	return 0, false
}

func blastFromText(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	// Try JSON or simple YAML-like "blast_radius: 0.4".
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) == nil {
		if r, ok := blastFromMap(obj); ok {
			return r, true
		}
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		for _, k := range []string{"blast_radius", "blastRadius", "blast", "radius"} {
			if strings.HasPrefix(strings.ToLower(line), strings.ToLower(k)+":") {
				val := strings.TrimSpace(line[len(k)+1:])
				if r, ok := parseBlastValue(val); ok {
					return r, true
				}
			}
		}
	}
	return 0, false
}

func parseBlastValue(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return normalizeBlast(t)
	case float32:
		return normalizeBlast(float64(t))
	case int:
		return normalizeBlast(float64(t))
	case int64:
		return normalizeBlast(float64(t))
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		return normalizeBlast(f)
	case string:
		s := strings.TrimSpace(t)
		pct := false
		if strings.HasSuffix(s, "%") {
			pct = true
			s = strings.TrimSuffix(s, "%")
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		if pct {
			f = f / 100
		}
		return normalizeBlast(f)
	default:
		return 0, false
	}
}

func normalizeBlast(f float64) (float64, bool) {
	if f < 0 {
		return 0, false
	}
	if f > 1 && f <= 100 {
		f = f / 100
	}
	if f > 1 {
		return 0, false
	}
	return f, true
}

func schemaKeys(schema any) map[string]bool {
	if schema == nil {
		return nil
	}
	m, ok := asMap(schema)
	if !ok {
		// jsonschema.Schema and similar: marshal then look for properties.
		b, err := json.Marshal(schema)
		if err != nil {
			return nil
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil
		}
	}
	props, ok := asMap(m["properties"])
	if !ok {
		return nil
	}
	keys := make(map[string]bool, len(props))
	for k := range props {
		keys[k] = true
	}
	return keys
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case string:
				if s := strings.TrimSpace(t); s != "" {
					return s
				}
			default:
				if s := strings.TrimSpace(fmt.Sprint(t)); s != "" && s != "<nil>" {
					return s
				}
			}
		}
	}
	return ""
}

func numField(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if f, ok := parseBlastValue(v); ok {
				return f
			}
			switch t := v.(type) {
			case float64:
				return t
			case int:
				return float64(t)
			}
		}
	}
	return 0
}

func strList(m map[string]any, keys ...string) []string {
	var out []string
	for _, k := range keys {
		arr, ok := asSlice(m[k])
		if !ok {
			continue
		}
		for _, item := range arr {
			switch t := item.(type) {
			case string:
				if s := strings.TrimSpace(t); s != "" {
					out = append(out, s)
				}
			default:
				if sub, ok := asMap(item); ok {
					if s := strField(sub, "qn", "QN", "name", "title"); s != "" {
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}

func edgeNames(m map[string]any, keys ...string) []string {
	if edges, ok := asMap(m["edges"]); ok {
		return strList(edges, keys...)
	}
	if rel, ok := asMap(m["relations"]); ok {
		return strList(rel, keys...)
	}
	return nil
}

func stringMap(v any) (map[string]string, bool) {
	switch m := v.(type) {
	case map[string]string:
		return m, true
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, val := range m {
			out[k] = fmt.Sprint(val)
		}
		return out, true
	default:
		return nil, false
	}
}

func attrsToAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func asSlice(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, true
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out, true
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		var out []any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, false
		}
		return out, true
	}
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
