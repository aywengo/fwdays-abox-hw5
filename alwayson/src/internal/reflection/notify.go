package reflection

import (
	"context"
	"strings"
	"time"

	"github.com/triageagent-dev/alwayson/internal/issue"
)

// NotifyIssueChange queues a reflection pass for the issue's workspace.
// Bursts are debounced (IssueDebounce). New critical/high changes bypass
// the early gap once; other changes wait until the gap expires and are
// never dropped. The hook is typically registered with issue.Store.OnChange.
func (r *Runner) NotifyIssueChange(ev issue.ChangeEvent) {
	if r == nil {
		return
	}
	ws := NormalizeWorkspace(ev.Workspace, r.cfg.DefaultWorkspace)
	if ws == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.stateLocked(ws)
	for _, id := range ev.IssueIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		found := false
		for _, have := range st.pendingIDs {
			if have == id {
				found = true
				break
			}
		}
		if !found {
			st.pendingIDs = append(st.pendingIDs, id)
		}
	}
	if ev.BypassesGap() {
		st.pendingHigh = true
	}
	r.armDebounceLocked(ws, st, r.cfg.IssueDebounce)
}

func (r *Runner) armDebounceLocked(ws string, st *wsState, delay time.Duration) {
	if delay <= 0 {
		delay = 45 * time.Second
	}
	if st.debounce != nil {
		st.debounce.Stop()
	}
	st.debounce = time.AfterFunc(delay, func() { r.flushIssueChanges(ws) })
}

func (r *Runner) flushIssueChanges(ws string) {
	ctx := r.runCtx()
	snap := r.snapshot(ctx, ws)
	now := r.d.Now()

	r.mu.Lock()
	st := r.stateLocked(ws)
	ids := append([]string(nil), st.pendingIDs...)
	if len(ids) == 0 {
		r.mu.Unlock()
		return
	}
	d := r.sched.DecideEx(now, *st, snap, DecisionOpts{FromIssueChange: true, PendingHigh: st.pendingHigh})
	if !d.Run {
		wait := d.Wait
		if wait <= 0 {
			wait = r.cfg.IssueDebounce
		}
		r.armDebounceLocked(ws, st, wait)
		r.mu.Unlock()
		r.log.Info().
			Str("workspace", ws).
			Str("trigger", TriggerIssueChange).
			Strs("issue_ids", ids).
			Dur("wait", wait).
			Int("open_issues", len(snap.OpenIssues)).
			Msg("reflection issue change queued until early gap expires")
		return
	}
	if r.running[ws] {
		r.armDebounceLocked(ws, st, 2*time.Second)
		r.mu.Unlock()
		return
	}
	r.running[ws] = true
	st.lastPass = now
	st.lastEarly = now
	st.lastFP = snap.Fingerprint
	st.lastHigh = highMap(snap)
	st.pendingIDs = nil
	st.pendingHigh = false
	r.mu.Unlock()

	r.log.Info().
		Str("workspace", ws).
		Str("trigger", TriggerIssueChange).
		Strs("issue_ids", ids).
		Bool("critical_bypass", d.Bypass).
		Str("fingerprint", snap.Fingerprint).
		Int("open_issues", len(snap.OpenIssues)).
		Strs("pressure", snap.Pressure).
		Msg("reflection pass starting")
	_, _ = r.runPass(ctx, ws, TriggerIssueChange, snap)

	r.mu.Lock()
	r.running[ws] = false
	st = r.stateLocked(ws)
	if len(st.pendingIDs) > 0 || st.pendingHigh {
		r.armDebounceLocked(ws, st, r.cfg.IssueDebounce)
	}
	r.mu.Unlock()
}

func (r *Runner) runCtx() context.Context {
	r.mu.Lock()
	ctx := r.ctx
	r.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// Stop cancels pending debounce timers. Safe to call more than once.
func (r *Runner) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, st := range r.state {
		if st.debounce != nil {
			st.debounce.Stop()
			st.debounce = nil
		}
	}
}
