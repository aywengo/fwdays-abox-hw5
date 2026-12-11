// Package rules holds temporary event-handling rules created by the
// reflection loop (--reflection-rules). A rule limits how matching Warning
// events are handled for a bounded time: suppress skips ingest entirely,
// downgrade remembers the event but never opens or appends to an issue.
package rules

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/triageagent-dev/alwayson/internal/controller"
)

// Actions a rule may take on a matching event.
const (
	ActionSuppress  = "suppress"
	ActionDowngrade = "downgrade"
)

// Match selects events. Every non-empty field must match (AND). At least
// one field is required so a rule can never match everything.
type Match struct {
	Reason          string `json:"reason,omitempty"`
	Namespace       string `json:"namespace,omitempty"`
	Kind            string `json:"kind,omitempty"`
	NamePrefix      string `json:"name_prefix,omitempty"`
	Service         string `json:"service,omitempty"`
	MessageContains string `json:"message_contains,omitempty"`
}

// Empty reports whether no field is set.
func (m Match) Empty() bool {
	return strings.TrimSpace(m.Reason) == "" && strings.TrimSpace(m.Namespace) == "" &&
		strings.TrimSpace(m.Kind) == "" && strings.TrimSpace(m.NamePrefix) == "" &&
		strings.TrimSpace(m.Service) == "" && strings.TrimSpace(m.MessageContains) == ""
}

// Rule is one temporary rule.
type Rule struct {
	ID        string    `json:"id"`
	Workspace string    `json:"workspace,omitempty"`
	Action    string    `json:"action"`
	Match     Match     `json:"match"`
	Reason    string    `json:"reason,omitempty"`
	Source    string    `json:"source,omitempty"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	Hits      int       `json:"hits"`
}

// Store is a bounded, thread-safe set of rules. Expired rules are ignored
// and pruned on write.
type Store struct {
	mu     sync.Mutex
	rules  []Rule
	seq    int
	max    int
	maxTTL time.Duration
	now    func() time.Time
}

// NewStore returns a store holding at most max active rules, each lasting at
// most maxTTL. now may be nil (time.Now).
func NewStore(max int, maxTTL time.Duration, now func() time.Time) *Store {
	if max <= 0 {
		max = 20
	}
	if maxTTL <= 0 {
		maxTTL = 6 * time.Hour
	}
	if now == nil {
		now = time.Now
	}
	return &Store{max: max, maxTTL: maxTTL, now: now}
}

// MaxTTL is the cap applied to every rule.
func (s *Store) MaxTTL() time.Duration { return s.maxTTL }

// Add validates and stores a rule. ttl is clamped to the store's max TTL.
func (s *Store) Add(r Rule, ttl time.Duration) (Rule, error) {
	if s == nil {
		return Rule{}, fmt.Errorf("rules store is not configured")
	}
	r.Action = strings.ToLower(strings.TrimSpace(r.Action))
	switch r.Action {
	case ActionSuppress, ActionDowngrade:
	default:
		return Rule{}, fmt.Errorf("invalid rule action %q (want suppress or downgrade)", r.Action)
	}
	if r.Match.Empty() {
		return Rule{}, fmt.Errorf("rule needs at least one match field")
	}
	if ttl <= 0 {
		return Rule{}, fmt.Errorf("rule needs a positive ttl")
	}
	if ttl > s.maxTTL {
		ttl = s.maxTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	if len(s.rules) >= s.max {
		return Rule{}, fmt.Errorf("too many active rules (%d)", s.max)
	}
	s.seq++
	r.ID = fmt.Sprintf("rule-%d", s.seq)
	r.Created = now
	r.Expires = now.Add(ttl)
	r.Hits = 0
	s.rules = append(s.rules, r)
	return r, nil
}

// Active returns copies of unexpired rules.
func (s *Store) Active() []Rule {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out []Rule
	for _, r := range s.rules {
		if now.Before(r.Expires) {
			out = append(out, r)
		}
	}
	return out
}

// Check returns the first active rule matching the event and service, and
// counts the hit. service may be empty when the event has no resolved service;
// rules that require a service then do not match.
func (s *Store) Check(workspace string, ev controller.Summary, service string) (Rule, bool) {
	if s == nil {
		return Rule{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for i := range s.rules {
		r := &s.rules[i]
		if !now.Before(r.Expires) {
			continue
		}
		if r.Workspace != "" && workspace != "" && r.Workspace != workspace {
			continue
		}
		if matches(r.Match, ev, service) {
			r.Hits++
			return *r, true
		}
	}
	return Rule{}, false
}

func (s *Store) pruneLocked(now time.Time) {
	kept := s.rules[:0]
	for _, r := range s.rules {
		if now.Before(r.Expires) {
			kept = append(kept, r)
		}
	}
	s.rules = kept
}

func matches(m Match, ev controller.Summary, service string) bool {
	if m.Empty() {
		return false
	}
	if v := strings.TrimSpace(m.Reason); v != "" && v != ev.Reason {
		return false
	}
	if v := strings.TrimSpace(m.Namespace); v != "" && v != ev.InvolvedNamespace && v != ev.EventNamespace {
		return false
	}
	if v := strings.TrimSpace(m.Kind); v != "" && !strings.EqualFold(v, ev.InvolvedKind) {
		return false
	}
	if v := strings.TrimSpace(m.NamePrefix); v != "" && !strings.HasPrefix(ev.InvolvedName, v) {
		return false
	}
	if v := strings.TrimSpace(m.Service); v != "" && v != service {
		return false
	}
	if v := strings.TrimSpace(m.MessageContains); v != "" && !strings.Contains(strings.ToLower(ev.Message), strings.ToLower(v)) {
		return false
	}
	return true
}

// Gate implements analyzer.EventGate.
func (s *Store) Gate(workspace string, ev controller.Summary, service string) (action, ruleID string, ok bool) {
	r, ok := s.Check(workspace, ev, service)
	if !ok {
		return "", "", false
	}
	return r.Action, r.ID, true
}
