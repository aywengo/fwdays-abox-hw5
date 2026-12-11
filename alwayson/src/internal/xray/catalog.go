package xray

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// catalogMeta is the service-map metadata published on a search preview
// and on get_graph_node attrs.
type catalogMeta struct {
	Blast           float64
	BlastKnown      bool
	GraphSeverity   string
	Tier            int
	TierKnown       bool
	Dependents      int
	DependentsKnown bool
	Team            string
	Domain          string
	Description     string
}

func (m catalogMeta) applyHit(h *Hit) {
	if h == nil {
		return
	}
	if m.BlastKnown {
		h.Blast, h.BlastKnown = m.Blast, true
	}
	if m.GraphSeverity != "" {
		h.GraphSeverity = m.GraphSeverity
	}
	if m.TierKnown {
		h.Tier, h.TierKnown = m.Tier, true
	}
	if m.DependentsKnown {
		h.Dependents, h.DependentsKnown = m.Dependents, true
	}
	if m.Team != "" {
		h.Team = m.Team
	}
	if m.Domain != "" {
		h.Domain = m.Domain
	}
	if m.Description != "" {
		h.Description = m.Description
	}
}

func (m catalogMeta) applyService(s *Service) {
	if s == nil {
		return
	}
	if m.BlastKnown {
		s.Blast, s.BlastKnown = m.Blast, true
	}
	if m.GraphSeverity != "" {
		s.GraphSeverity = m.GraphSeverity
	}
	if m.TierKnown {
		s.Tier, s.TierKnown = m.Tier, true
	}
	if m.DependentsKnown {
		s.Dependents, s.DependentsKnown = m.Dependents, true
	}
	if m.Team != "" {
		s.Team = m.Team
	}
	if m.Domain != "" {
		s.Domain = m.Domain
	}
}

// overlayMeta keeps primary values and fills gaps from fallback.
func overlayMeta(primary, fallback catalogMeta) catalogMeta {
	out := primary
	if !out.BlastKnown && fallback.BlastKnown {
		out.Blast, out.BlastKnown = fallback.Blast, true
	}
	if out.GraphSeverity == "" {
		out.GraphSeverity = fallback.GraphSeverity
	}
	if !out.TierKnown && fallback.TierKnown {
		out.Tier, out.TierKnown = fallback.Tier, true
	}
	if !out.DependentsKnown && fallback.DependentsKnown {
		out.Dependents, out.DependentsKnown = fallback.Dependents, true
	}
	if out.Team == "" {
		out.Team = fallback.Team
	}
	if out.Domain == "" {
		out.Domain = fallback.Domain
	}
	if strings.TrimSpace(out.Description) == "" {
		out.Description = fallback.Description
	}
	return out
}

// parsePreviewMeta reads whitespace-separated key:value tokens from the
// start of a search preview (after an optional leading name token) and
// returns the remaining free-text as Description.
func parsePreviewMeta(preview string) catalogMeta {
	fields := strings.Fields(preview)
	var meta catalogMeta
	started := false
	i := 0
	for ; i < len(fields); i++ {
		k, v, ok := splitMetaToken(fields[i])
		if !ok {
			if started {
				break
			}
			continue
		}
		started = true
		applyMetaValue(&meta, k, v)
	}
	meta.Description = strings.TrimSpace(strings.Join(fields[i:], " "))
	return meta
}

// parsePreviewAttrs collects every leading key:value token from a preview
// (including memory fields such as issue_id, event_name, type, workspace).
func parsePreviewAttrs(preview string) map[string]string {
	fields := strings.Fields(preview)
	out := map[string]string{}
	started := false
	for _, f := range fields {
		k, v, ok := splitMetaToken(f)
		if !ok {
			if started {
				break
			}
			continue
		}
		started = true
		out[strings.ToLower(k)] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func splitMetaToken(tok string) (key, val string, ok bool) {
	k, v, found := strings.Cut(tok, ":")
	if !found || k == "" || v == "" {
		return "", "", false
	}
	if !isMetaKey(k) {
		return "", "", false
	}
	return k, v, true
}

func isMetaKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if unicode.IsLetter(r) || r == '_' {
			continue
		}
		if unicode.IsDigit(r) && i > 0 {
			continue
		}
		return false
	}
	return true
}

func applyMetaValue(m *catalogMeta, key string, val any) {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "blast_radius", "blastradius", "blast", "radius":
		if r, ok := parseBlastValue(val); ok {
			m.Blast, m.BlastKnown = r, true
		}
	case "severity":
		if s := parseGraphSeverity(fmtString(val)); s != "" {
			m.GraphSeverity = s
		}
	case "tier":
		if n, ok := parseIntValue(val); ok {
			m.Tier, m.TierKnown = n, true
		}
	case "dependents":
		if n, ok := parseIntValue(val); ok {
			m.Dependents, m.DependentsKnown = n, true
		}
	case "team":
		if s := strings.TrimSpace(fmtString(val)); s != "" {
			m.Team = s
		}
	case "domain":
		if s := strings.TrimSpace(fmtString(val)); s != "" {
			m.Domain = s
		}
	}
}

func parseGraphSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "info":
		return "info"
	case "warning", "warn":
		return "warning"
	case "critical", "crit":
		return "critical"
	default:
		return ""
	}
}

func parseIntValue(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int32:
		return int(t), true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case float32:
		return int(t), true
	case json.Number:
		i, err := t.Int64()
		return int(i), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	default:
		s := strings.TrimSpace(fmtString(v))
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
}

func fmtString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return strings.Trim(string(b), `"`)
}

func metaFromAttrs(attrs map[string]string) catalogMeta {
	var m catalogMeta
	for k, v := range attrs {
		applyMetaValue(&m, k, v)
	}
	return m
}

func metaFromAnyMap(attrs map[string]any) catalogMeta {
	var m catalogMeta
	for k, v := range attrs {
		applyMetaValue(&m, k, v)
	}
	return m
}

func metaFromNode(n *nodeView) catalogMeta {
	if n == nil {
		return catalogMeta{}
	}
	// Only attrs are the primary catalog source. Top-level node fields such as
	// blast are ignored here so they cannot override a search preview when
	// attrs lack blast_radius.
	m := metaFromAttrs(n.Attrs)
	m.Description = strings.TrimSpace(n.Content)
	if strings.TrimSpace(n.Content) != "" {
		stripped := parsePreviewMeta(n.Content)
		if stripped.BlastKnown || stripped.GraphSeverity != "" {
			if m.Description == strings.TrimSpace(n.Content) || strings.TrimSpace(m.Description) == "" {
				m.Description = stripped.Description
			}
		}
	}
	return m
}

func metaFromHit(h Hit) catalogMeta {
	return catalogMeta{
		Blast:           h.Blast,
		BlastKnown:      h.BlastKnown,
		GraphSeverity:   h.GraphSeverity,
		Tier:            h.Tier,
		TierKnown:       h.TierKnown,
		Dependents:      h.Dependents,
		DependentsKnown: h.DependentsKnown,
		Team:            h.Team,
		Domain:          h.Domain,
		Description:     h.Description,
	}
}

func isServiceKind(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "service")
}
