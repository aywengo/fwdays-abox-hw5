package issue

import "strings"

// Severity is the three-level impact score used for issues.
type Severity string

const (
	Info     Severity = "info"
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

var severityRank = map[Severity]int{
	Info:     0,
	Warning:  1,
	Critical: 2,
}

// ParseSeverity accepts info, warning, or critical (case-insensitive).
func ParseSeverity(s string) (Severity, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "info":
		return Info, true
	case "warning", "warn":
		return Warning, true
	case "critical", "crit":
		return Critical, true
	default:
		return "", false
	}
}

// FromBlast maps a 0..1 blast radius onto a starting severity.
// blast >= critical threshold → critical, blast >= warning threshold → warning,
// otherwise info. Boundaries are inclusive on the lower side of each band
// (0.2 is warning, 0.5 is critical when using the default thresholds).
func FromBlast(blast, warningThreshold, criticalThreshold float64) Severity {
	if blast >= criticalThreshold {
		return Critical
	}
	if blast >= warningThreshold {
		return Warning
	}
	return Info
}

// Clamp limits a model verdict to at most one step from start.
// Example: start info and model critical yields warning.
func Clamp(start, model Severity) Severity {
	sr, sok := severityRank[start]
	mr, mok := severityRank[model]
	if !sok {
		start = Info
		sr = 0
	}
	if !mok {
		return start
	}
	d := mr - sr
	if d > 1 {
		d = 1
	}
	if d < -1 {
		d = -1
	}
	return rankSeverity(sr + d)
}

// Rank is the order of a severity: info=0, warning=1, critical=2.
// Unknown values rank as info (0).
func Rank(s Severity) int {
	r, ok := severityRank[s]
	if !ok {
		return 0
	}
	return r
}

func rankSeverity(r int) Severity {
	switch r {
	case 1:
		return Warning
	case 2:
		return Critical
	default:
		return Info
	}
}
