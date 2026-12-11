package reflection

import (
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/observe"
)

// Triggers for a pass.
const (
	TriggerScheduled   = "scheduled"
	TriggerChange      = "change"
	TriggerIssueChange = "issue_change"
	TriggerManual      = "manual"
)

// PressureReasons are Warning event reasons that signal resource pressure.
var PressureReasons = map[string]bool{
	"OOMKilling":               true,
	"OOMKilled":                true,
	"SystemOOM":                true,
	"Evicted":                  true,
	"EvictionThresholdMet":     true,
	"Preempted":                true,
	"FailedScheduling":         true,
	"NodeHasDiskPressure":      true,
	"NodeHasMemoryPressure":    true,
	"NodeHasPIDPressure":       true,
	"FreeDiskSpaceFailed":      true,
	"ImageGCFailed":            true,
	"InsufficientResources":    true,
	"NodeNotReady":             true,
	"KubeletHasDiskPressure":   true,
	"KubeletHasMemoryPressure": true,
}

// Snapshot is the cheap state the 10-minute change check looks at.
type Snapshot struct {
	Workspace   string
	OpenIssues  []issue.Issue
	Pressure    []string // distinct pressure reasons seen in the window
	Predictions []Prediction
	Fingerprint string
}

// Decision is the scheduler's answer for one workspace check.
type Decision struct {
	Run     bool
	Trigger string
	Wait    time.Duration // if !Run and Wait > 0, retry then; the change is not dropped
	Bypass  bool          // critical/high bypass used this time
}

// DecisionOpts qualifies an early-pass decision.
type DecisionOpts struct {
	FromIssueChange bool // flushed from the issue-store hook
	PendingHigh     bool // queued changes include a new or raised high/critical issue
}

// wsState is the scheduler's memory for one workspace.
type wsState struct {
	lastPass    time.Time                 // last attempt (scheduled or early)
	lastEarly   time.Time                 // last early (change-triggered) attempt
	lastFP      string                    // fingerprint at the last attempt
	summaryAt   time.Time                 // last successful summary
	lastHigh    map[string]issue.Severity // open warning/critical ids at last pass
	pendingIDs  []string
	pendingHigh bool
	debounce    *time.Timer
}

// Schedule holds the timing knobs.
type Schedule struct {
	Interval       time.Duration // scheduled pass interval (default 3h)
	MinEarlyGap    time.Duration // min gap between early passes per workspace (default 30m)
	StaleAfter     time.Duration // summary older than this needs review (default 6h)
	CriticalBypass bool          // new critical/high bypasses MinEarlyGap once
}

// NeedsReview reports whether a workspace needs a scheduled pass: open
// issues, resource pressure, or a missing or out-of-date summary.
func (s Schedule) NeedsReview(now time.Time, st wsState, snap Snapshot) bool {
	if len(snap.OpenIssues) > 0 || len(snap.Pressure) > 0 {
		return true
	}
	return st.summaryAt.IsZero() || now.Sub(st.summaryAt) >= s.StaleAfter
}

// Decide returns whether to start a pass now and why. A scheduled pass runs
// when Interval has passed since the last attempt and the workspace needs
// review. An early pass runs when the state fingerprint changed since the
// last attempt, with at least MinEarlyGap since the last early pass and
// since the last attempt of any kind.
func (s Schedule) Decide(now time.Time, st wsState, snap Snapshot) (bool, string) {
	d := s.DecideEx(now, st, snap, DecisionOpts{PendingHigh: HasNewHigh(st.lastHigh, snap)})
	return d.Run, d.Trigger
}

// DecideEx is Decide with queue/bypass details. A fingerprint change (or an
// issue-store flush) starts an early pass. New critical/high issues bypass
// MinEarlyGap once when CriticalBypass is set; other changes return Wait so
// the caller can run them when the gap expires instead of dropping them.
func (s Schedule) DecideEx(now time.Time, st wsState, snap Snapshot, opts DecisionOpts) Decision {
	if !opts.FromIssueChange && (st.lastPass.IsZero() || now.Sub(st.lastPass) >= s.Interval) {
		if s.NeedsReview(now, st, snap) {
			return Decision{Run: true, Trigger: TriggerScheduled}
		}
		if !opts.FromIssueChange && (st.lastFP == "" || snap.Fingerprint == st.lastFP) {
			return Decision{}
		}
	}
	fpChanged := st.lastFP != "" && snap.Fingerprint != st.lastFP
	if !opts.FromIssueChange && !fpChanged {
		return Decision{}
	}
	trigger := TriggerChange
	if opts.FromIssueChange {
		trigger = TriggerIssueChange
	}
	high := opts.PendingHigh || HasNewHigh(st.lastHigh, snap)
	if s.CriticalBypass && high {
		return Decision{Run: true, Trigger: trigger, Bypass: true}
	}
	wait := s.earlyGapLeft(now, st)
	if wait > 0 {
		return Decision{Trigger: trigger, Wait: wait}
	}
	return Decision{Run: true, Trigger: trigger}
}

func (s Schedule) earlyGapLeft(now time.Time, st wsState) time.Duration {
	if s.MinEarlyGap <= 0 || st.lastPass.IsZero() {
		return 0
	}
	wait := time.Duration(0)
	if !st.lastEarly.IsZero() {
		if left := s.MinEarlyGap - now.Sub(st.lastEarly); left > wait {
			wait = left
		}
	}
	if left := s.MinEarlyGap - now.Sub(st.lastPass); left > wait {
		wait = left
	}
	if wait < 0 {
		return 0
	}
	return wait
}

// HasNewHigh reports a newly opened or raised warning/critical issue since
// the last recorded high set.
func HasNewHigh(prev map[string]issue.Severity, snap Snapshot) bool {
	for _, iss := range snap.OpenIssues {
		if !issue.IsHigh(iss.Severity) {
			continue
		}
		old, ok := prev[iss.ID]
		if !ok || issue.Rank(iss.Severity) > issue.Rank(old) {
			return true
		}
	}
	return false
}

func highMap(snap Snapshot) map[string]issue.Severity {
	m := map[string]issue.Severity{}
	for _, iss := range snap.OpenIssues {
		if issue.IsHigh(iss.Severity) {
			m[iss.ID] = iss.Severity
		}
	}
	return m
}

// SameWorkspace reports whether a and b refer to the same workspace.
// Empty values are treated as def (the controller's default workspace).
func SameWorkspace(a, b, def string) bool {
	return NormalizeWorkspace(a, def) == NormalizeWorkspace(b, def)
}

// NormalizeWorkspace trims ws and substitutes def when ws is empty.
func NormalizeWorkspace(ws, def string) string {
	ws = strings.TrimSpace(ws)
	if ws == "" {
		return strings.TrimSpace(def)
	}
	return ws
}

// BuildSnapshot computes open issues, pressure and the fingerprint for a
// workspace. Events in the buffer belong to defaultWS (one controller watches
// one cluster).
func BuildSnapshot(ws, defaultWS string, issues []issue.Issue, events []observe.EventRecord, preds []Prediction, now time.Time, window time.Duration) Snapshot {
	snap := Snapshot{Workspace: ws, Predictions: preds}
	for _, iss := range issues {
		if !SameWorkspace(iss.Workspace, ws, defaultWS) || issue.StatusOf(iss) != issue.StatusOpen {
			continue
		}
		snap.OpenIssues = append(snap.OpenIssues, iss)
	}
	sort.Slice(snap.OpenIssues, func(i, j int) bool { return snap.OpenIssues[i].ID < snap.OpenIssues[j].ID })
	if ws == defaultWS {
		seen := map[string]bool{}
		cutoff := now.Add(-window)
		for _, ev := range events {
			if !PressureReasons[ev.Reason] || ev.LastSeen.Before(cutoff) {
				continue
			}
			if !seen[ev.Reason] {
				seen[ev.Reason] = true
				snap.Pressure = append(snap.Pressure, ev.Reason)
			}
		}
		sort.Strings(snap.Pressure)
	}
	snap.Fingerprint = fingerprint(snap)
	return snap
}

// fingerprint hashes what matters for "did the state change": open issue
// ids with severity and a log2 bucket of their event count (so repeats of
// the same event do not look like a change each time), pressure reasons and
// prediction ids.
func fingerprint(s Snapshot) string {
	var parts []string
	for _, iss := range s.OpenIssues {
		var count int32
		if n := len(iss.Events); n > 0 {
			count = iss.Events[n-1].Count
		}
		if c := int32(len(iss.Events)); c > count {
			count = c
		}
		parts = append(parts, "i:"+iss.ID+":"+string(iss.Severity)+":"+strconv.Itoa(bucket(count)))
	}
	for _, p := range s.Pressure {
		parts = append(parts, "p:"+p)
	}
	ids := make([]string, 0, len(s.Predictions))
	for _, p := range s.Predictions {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	for _, id := range ids {
		parts = append(parts, "f:"+id)
	}
	return shortHash(strings.Join(parts, "|"))
}

func bucket(n int32) int {
	if n <= 0 {
		return 0
	}
	return bits.Len32(uint32(n))
}
