package issue

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Key uniquely identifies an open issue: the service plus the event reason
// and involved object. Repeated events with the same key append, they do
// not open a new issue.
type Key struct {
	Service           string
	Reason            string
	InvolvedKind      string
	InvolvedNamespace string
	InvolvedName      string
}

func (k Key) String() string {
	return k.Service + "|" + k.Reason + "|" + k.InvolvedKind + "/" + k.InvolvedNamespace + "/" + k.InvolvedName
}

// EventRef is a compact pointer back to a Kubernetes Event.
type EventRef struct {
	EventNamespace string
	EventName      string
	Reason         string
	Note           string
	Count          int32
	At             time.Time
}

// Change is one recorded severity move (or attempted decision).
type Change struct {
	From        Severity
	To          Severity
	Reason      string
	Probability float64
	Model       string
	At          time.Time
}

// ServiceInfo is the graph view of a service stored with the issue.
// Blast is kept for ingest and must not be passed to the decision model.
type ServiceInfo struct {
	Name            string
	Namespace       string
	QN              string
	Description     string
	Blast           float64
	Team            string
	Domain          string
	Tier            int
	TierKnown       bool
	Dependents      int
	DependentsKnown bool
	Upstream        []string
	Downstream      []string
}

const (
	// StatusOpen is the default issue status. The agent opens issues but
	// does not close them; another flow may set StatusClosed later.
	StatusOpen   = "open"
	StatusClosed = "closed"
)

// StatusOf returns open or closed. An empty status is treated as open.
func StatusOf(iss Issue) string {
	if strings.EqualFold(strings.TrimSpace(iss.Status), StatusClosed) {
		return StatusClosed
	}
	return StatusOpen
}

// Issue is an in-memory (and x-ray-remembered) incident record.
type Issue struct {
	ID               string
	Workspace        string
	Key              Key
	StartingSeverity Severity
	Severity         Severity
	Status           string // open or closed; empty is treated as open
	ClosedAt         time.Time
	CloseReason      string
	Service          ServiceInfo
	Events           []EventRef
	History          []Change
	Created          time.Time
	Updated          time.Time
}

// Store is an in-memory issue store, keyed by Key.
type Store struct {
	mu        sync.Mutex
	byKey     map[Key]*Issue
	byID      map[string]*Issue
	seq       atomic.Uint64
	listeners []ChangeFunc
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		byKey: make(map[Key]*Issue),
		byID:  make(map[string]*Issue),
	}
}

// OnChange registers a listener called after a status or severity change
// (open, close, merge, severity up or down). Listeners run without the store
// lock held. Repeated event appends do not notify.
func (s *Store) OnChange(fn ChangeFunc) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

func (s *Store) emit(ev ChangeEvent) {
	if s == nil || ev.Kind == "" {
		return
	}
	s.mu.Lock()
	ls := append([]ChangeFunc(nil), s.listeners...)
	s.mu.Unlock()
	for _, fn := range ls {
		if fn != nil {
			fn(ev)
		}
	}
}

// OpenOrAppend returns the existing issue for key, appending ev, or opens a
// new one at starting severity. isNew is true only when a new issue is created.
func (s *Store) OpenOrAppend(key Key, workspace string, svc ServiceInfo, ev EventRef, starting Severity, now time.Time) (Issue, bool) {
	s.mu.Lock()
	if iss, ok := s.byKey[key]; ok {
		iss.Events = append(iss.Events, ev)
		iss.Updated = now
		if svc.QN != "" {
			iss.Service = svc
		}
		out := cloneIssue(iss)
		s.mu.Unlock()
		return out, false
	}
	id := fmt.Sprintf("iss-%d", s.seq.Add(1))
	iss := &Issue{
		ID:               id,
		Workspace:        workspace,
		Key:              key,
		StartingSeverity: starting,
		Severity:         starting,
		Status:           StatusOpen,
		Service:          svc,
		Events:           []EventRef{ev},
		Created:          now,
		Updated:          now,
	}
	s.byKey[key] = iss
	s.byID[id] = iss
	out := cloneIssue(iss)
	change := ChangeEvent{Workspace: workspace, IssueIDs: []string{id}, Kind: ChangeOpened, Severity: starting}
	s.mu.Unlock()
	s.emit(change)
	return out, true
}

// List returns copies of every issue in the store. The caller should treat
// them as open unless a future close path is added.
func (s *Store) List() []Issue {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Issue, 0, len(s.byID))
	for _, iss := range s.byID {
		out = append(out, cloneIssue(iss))
	}
	return out
}

// CountOpenByService returns the number of issues per service name.
func (s *Store) CountOpenByService() map[string]int {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for _, iss := range s.byID {
		if StatusOf(*iss) != StatusOpen {
			continue
		}
		name := iss.Key.Service
		if name == "" {
			name = iss.Service.Name
		}
		if name != "" {
			out[name]++
		}
	}
	return out
}

// Get returns a copy of the issue with id, or false if it is unknown.
func (s *Store) Get(id string) (Issue, bool) {
	if s == nil {
		return Issue{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	iss, ok := s.byID[id]
	if !ok {
		return Issue{}, false
	}
	return cloneIssue(iss), true
}

// SetStatus sets an issue's status (open or closed). It is a trivial setter
// for tests and for a later close flow; the agent itself never closes issues.
// ClosedAt is set when status is closed (at, or now if at is zero) and cleared
// when status is open. Updated is left unchanged.
func (s *Store) SetStatus(id, status string, at time.Time) (Issue, bool) {
	if s == nil {
		return Issue{}, false
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusOpen, StatusClosed:
	default:
		return Issue{}, false
	}
	s.mu.Lock()
	iss, ok := s.byID[id]
	if !ok {
		s.mu.Unlock()
		return Issue{}, false
	}
	st := strings.ToLower(strings.TrimSpace(status))
	prev := StatusOf(*iss)
	iss.Status = st
	if st == StatusClosed {
		if at.IsZero() {
			at = time.Now().UTC()
		}
		iss.ClosedAt = at
	} else {
		iss.ClosedAt = time.Time{}
		iss.CloseReason = ""
	}
	out := cloneIssue(iss)
	var change ChangeEvent
	notify := prev != StatusOf(out)
	if notify {
		kind := ChangeOpened
		if StatusOf(out) == StatusClosed {
			kind = ChangeClosed
		}
		change = ChangeEvent{Workspace: iss.Workspace, IssueIDs: []string{iss.ID}, Kind: kind, Severity: iss.Severity}
	}
	s.mu.Unlock()
	if notify {
		s.emit(change)
	}
	return out, true
}

// RecordChange applies a severity change and appends a history entry.
func (s *Store) RecordChange(id string, to Severity, reason, model string, probability float64, now time.Time) (Issue, bool) {
	s.mu.Lock()
	iss, ok := s.byID[id]
	if !ok {
		s.mu.Unlock()
		return Issue{}, false
	}
	from := iss.Severity
	ch := Change{From: from, To: to, Reason: reason, Probability: probability, Model: model, At: now}
	iss.History = append(iss.History, ch)
	iss.Severity = to
	iss.Updated = now
	out := cloneIssue(iss)
	notify := from != to
	change := ChangeEvent{Workspace: iss.Workspace, IssueIDs: []string{iss.ID}, Kind: ChangeSeverity, Severity: to, From: from, To: to}
	s.mu.Unlock()
	if notify {
		s.emit(change)
	}
	return out, true
}

// RecentForService returns copies of issues for a service, newest first, up to limit.
// Severity fields are included on the Issue value; callers that build a
// decision prompt must not forward them.
func (s *Store) RecentForService(service string, limit int) []Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Issue
	for _, iss := range s.byKey {
		if iss.Key.Service == service {
			out = append(out, cloneIssue(iss))
		}
	}
	// newest first
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Updated.After(out[i].Updated) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func cloneIssue(iss *Issue) Issue {
	c := *iss
	if iss.Events != nil {
		c.Events = append([]EventRef(nil), iss.Events...)
	}
	if iss.History != nil {
		c.History = append([]Change(nil), iss.History...)
	}
	c.Service.Upstream = append([]string(nil), iss.Service.Upstream...)
	c.Service.Downstream = append([]string(nil), iss.Service.Downstream...)
	return c
}

// Close marks an issue closed with a reason. Only the reflection loop calls
// it, and only when --reflection-issue-actions is on; the analyzer never
// closes issues. Returns false if the id is unknown or already closed.
func (s *Store) Close(id, reason string, at time.Time) (Issue, bool) {
	if s == nil {
		return Issue{}, false
	}
	s.mu.Lock()
	iss, ok := s.byID[id]
	if !ok || StatusOf(*iss) == StatusClosed {
		s.mu.Unlock()
		return Issue{}, false
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	iss.Status = StatusClosed
	iss.ClosedAt = at
	iss.CloseReason = reason
	iss.Updated = at
	// Free the key so a new event with the same key opens a fresh issue.
	if cur, ok := s.byKey[iss.Key]; ok && cur == iss {
		delete(s.byKey, iss.Key)
	}
	out := cloneIssue(iss)
	change := ChangeEvent{Workspace: iss.Workspace, IssueIDs: []string{iss.ID}, Kind: ChangeClosed, Severity: iss.Severity}
	s.mu.Unlock()
	s.emit(change)
	return out, true
}

// Merge appends src's events to dst and closes src with reason
// "merged into <dst>". Both must exist, differ, and be open.
func (s *Store) Merge(srcID, dstID string, at time.Time) (src, dst Issue, ok bool) {
	if s == nil || srcID == dstID {
		return Issue{}, Issue{}, false
	}
	s.mu.Lock()
	a, okA := s.byID[srcID]
	b, okB := s.byID[dstID]
	if !okA || !okB || StatusOf(*a) == StatusClosed || StatusOf(*b) == StatusClosed {
		s.mu.Unlock()
		return Issue{}, Issue{}, false
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	b.Events = append(b.Events, a.Events...)
	b.Updated = at
	a.Status = StatusClosed
	a.ClosedAt = at
	a.CloseReason = "merged into " + dstID
	a.Updated = at
	if cur, ok := s.byKey[a.Key]; ok && cur == a {
		delete(s.byKey, a.Key)
	}
	src, dst = cloneIssue(a), cloneIssue(b)
	sev := dst.Severity
	if Rank(src.Severity) > Rank(sev) {
		sev = src.Severity
	}
	change := ChangeEvent{Workspace: b.Workspace, IssueIDs: []string{srcID, dstID}, Kind: ChangeMerged, Severity: sev}
	s.mu.Unlock()
	s.emit(change)
	return src, dst, true
}
