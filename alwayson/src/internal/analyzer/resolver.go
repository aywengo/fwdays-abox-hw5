package analyzer

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/triageagent-dev/alwayson/internal/controller"
)

// ServiceRef is a best-effort service identity derived from an Event.
type ServiceRef struct {
	Name       string
	Namespace  string
	Candidates []string
}

// ServiceResolver turns an involved object into a service name to look up
// in the graph. The default implementation uses name heuristics only; a
// later implementation may do a cheap GET for labels
// (app.kubernetes.io/name or app).
type ServiceResolver interface {
	Resolve(s controller.Summary) ServiceRef
}

// HeuristicResolver derives a service name from the involved object's kind
// and name (Pod ReplicaSet hash stripping, StatefulSet ordinals, etc.) plus
// the involved namespace.
type HeuristicResolver struct{}

var (
	podHashRE = regexp.MustCompile(`^[a-z0-9]{5}$`)
	rsHashRE  = regexp.MustCompile(`^[a-z0-9]{8,10}$`)
	digitsRE  = regexp.MustCompile(`^[0-9]+$`)
)

// Resolve implements ServiceResolver.
func (HeuristicResolver) Resolve(s controller.Summary) ServiceRef {
	name := strings.TrimSpace(s.InvolvedName)
	kind := s.InvolvedKind
	ref := ServiceRef{
		Name:      name,
		Namespace: s.InvolvedNamespace,
	}
	if name == "" {
		return ref
	}
	derived := deriveServiceName(kind, name)
	cands := []string{}
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		cands = append(cands, v)
	}
	add(derived)
	add(name)
	ref.Name = derived
	ref.Candidates = cands
	return ref
}

func deriveServiceName(kind, name string) string {
	switch strings.ToLower(kind) {
	case "pod":
		if stripped, ok := stripPodHashes(name); ok {
			return stripped
		}
		if stripped, ok := stripTrailingOrdinal(name); ok {
			return stripped
		}
		return name
	case "replicaset", "controllerrevision":
		if stripped, ok := stripTrailingHash(name); ok {
			return stripped
		}
		return name
	case "job":
		if stripped, ok := stripTrailingOrdinal(name); ok {
			return stripped
		}
		return name
	default:
		// Service, Deployment, StatefulSet, DaemonSet, Ingress, etc.
		return name
	}
}

func stripPodHashes(name string) (string, bool) {
	parts := strings.Split(name, "-")
	if len(parts) < 3 {
		return "", false
	}
	pod, rs := parts[len(parts)-1], parts[len(parts)-2]
	if podHashRE.MatchString(pod) && rsHashRE.MatchString(rs) {
		return strings.Join(parts[:len(parts)-2], "-"), true
	}
	return "", false
}

func stripTrailingHash(name string) (string, bool) {
	parts := strings.Split(name, "-")
	if len(parts) < 2 {
		return "", false
	}
	if rsHashRE.MatchString(parts[len(parts)-1]) {
		return strings.Join(parts[:len(parts)-1], "-"), true
	}
	return "", false
}

func stripTrailingOrdinal(name string) (string, bool) {
	parts := strings.Split(name, "-")
	if len(parts) < 2 {
		return "", false
	}
	last := parts[len(parts)-1]
	if digitsRE.MatchString(last) && isAllDigits(last) {
		return strings.Join(parts[:len(parts)-1], "-"), true
	}
	return "", false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
