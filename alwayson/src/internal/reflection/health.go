package reflection

import (
	"encoding/json"
	"sort"
	"sync"
	"time"
)

// HealthRecord is the latest reflection result for a workspace.
type HealthRecord struct {
	Workspace      string    `json:"workspace"`
	Summary        string    `json:"summary"`
	At             time.Time `json:"at"`
	Trigger        string    `json:"trigger,omitempty"`
	Model          string    `json:"model,omitempty"`
	PromptSource   string    `json:"prompt_source,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	OpenIssues     int       `json:"open_issues"`
	Pressure       []string  `json:"pressure,omitempty"`
	Predictions    int       `json:"predictions"`
	Risks          []Risk    `json:"risks"`
	MemoryWritten  int       `json:"memory_written"`
	MemoryRetired  int       `json:"memory_retired"`
	MemorySkipped  int       `json:"memory_skipped"`
	MessagesSent   int       `json:"messages_sent"`
	Actions        []string  `json:"actions,omitempty"`
	Rules          []string  `json:"rules,omitempty"`
	ToolCalls      int       `json:"tool_calls"`
	DurationMS     int64     `json:"duration_ms"`
	LastError      string    `json:"last_error,omitempty"`
	LastErrorAt    time.Time `json:"last_error_at,omitempty"`
	LastAttemptAt  time.Time `json:"last_attempt_at,omitempty"`
	SummaryUpdated bool      `json:"-"`
}

// HealthStore keeps the latest record per workspace. It implements
// mcpserver.HealthSource for get_health.
type HealthStore struct {
	mu   sync.Mutex
	byWS map[string]HealthRecord
}

// NewHealthStore returns an empty store.
func NewHealthStore() *HealthStore { return &HealthStore{byWS: map[string]HealthRecord{}} }

// Get returns the record for a workspace.
func (h *HealthStore) Get(ws string) (HealthRecord, bool) {
	if h == nil {
		return HealthRecord{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.byWS[ws]
	return r, ok
}

// Put stores a successful pass.
func (h *HealthStore) Put(r HealthRecord) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Risks == nil {
		r.Risks = []Risk{}
	}
	h.byWS[r.Workspace] = r
}

// Fail records a failed pass, keeping the last good summary.
func (h *HealthStore) Fail(ws string, at time.Time, err error) {
	if h == nil || err == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.byWS[ws]
	r.Workspace = ws
	r.LastError = err.Error()
	r.LastErrorAt = at
	r.LastAttemptAt = at
	if r.Risks == nil {
		r.Risks = []Risk{}
	}
	h.byWS[ws] = r
}

// ListHealth implements mcpserver.HealthSource.
func (h *HealthStore) ListHealth() []map[string]any {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	recs := make([]HealthRecord, 0, len(h.byWS))
	for _, r := range h.byWS {
		recs = append(recs, r)
	}
	h.mu.Unlock()
	sort.Slice(recs, func(i, j int) bool { return recs[i].At.After(recs[j].At) })
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			continue
		}
		m := map[string]any{}
		if json.Unmarshal(b, &m) == nil {
			if r.At.IsZero() {
				delete(m, "at")
			}
			if r.LastErrorAt.IsZero() {
				delete(m, "last_error_at")
			}
			if r.LastAttemptAt.IsZero() {
				delete(m, "last_attempt_at")
			}
			out = append(out, m)
		}
	}
	return out
}
