package issue

import "strings"

// ServiceName is the display and filter name for an issue: Key.Service
// first, then Service.Name when the key was left blank.
func ServiceName(iss Issue) string {
	if s := strings.TrimSpace(iss.Key.Service); s != "" {
		return s
	}
	return strings.TrimSpace(iss.Service.Name)
}

// IsHigh reports whether s is warning (high) or critical.
func IsHigh(s Severity) bool {
	return Rank(s) >= Rank(Warning)
}
