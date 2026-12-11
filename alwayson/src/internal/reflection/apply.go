package reflection

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/triageagent-dev/alwayson/internal/analyzer"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/rules"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// ReflectionType is the memory note type of reflection items.
const ReflectionType = "reflection"

// Item statuses.
const (
	StatusActive     = "active"
	StatusExpired    = "expired"
	StatusRejected   = "rejected"
	StatusSuperseded = "superseded"
)

var memoryKinds = map[string]string{"fact": "30d", "pattern": "30d", "theory": "7d", "question": "7d"}

// memItem is one current reflection memory item.
type memItem struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Statement   string `json:"statement"`
	Verified    bool   `json:"verified"`
	CheckStatus string `json:"check_status,omitempty"`
	QN          string `json:"qn,omitempty"`
}

func itemMemoryKey(key string) string { return "reflection:" + key }

// loadItems reads active reflection items for ws from the memory map.
func (r *Runner) loadItems(ctx context.Context, ws string) map[string]memItem {
	out := map[string]memItem{}
	if r.d.Memory == nil {
		return out
	}
	notes, err := r.d.Memory.SearchMemory(ctx, "reflection "+ws, "type="+ReflectionType, 100)
	if err != nil {
		r.log.Warn().Err(err).Str("workspace", ws).Msg("load reflection memory failed")
		return out
	}
	for _, n := range notes {
		a := n.Attrs
		if !strings.EqualFold(a["type"], ReflectionType) || a["workspace"] != ws {
			continue
		}
		if st := a["status"]; st != "" && st != StatusActive {
			continue
		}
		key := strings.TrimPrefix(a["memory_key"], "reflection:")
		if key == "" || key == a["memory_key"] {
			continue
		}
		out[key] = memItem{
			Key:         key,
			Kind:        a["memory_kind"],
			Statement:   n.Text,
			Verified:    a["verified"] == "true",
			CheckStatus: a["check_status"],
			QN:          n.QN,
		}
	}
	return out
}

func itemsOut(items map[string]memItem) []memItem {
	out := make([]memItem, 0, len(items))
	for _, it := range items {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func notesOut(notes []xray.Note) []map[string]any {
	out := []map[string]any{}
	for _, n := range notes {
		out = append(out, map[string]any{"qn": n.QN, "title": n.Title, "text": n.Text, "at": n.At, "attrs": n.Attrs})
	}
	return out
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	s = slugRe.ReplaceAllString(s, "")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// isNoise rejects raw alerts and temporary noise: very short statements and
// statements that just repeat a raw event message.
func (p *passRun) isNoise(statement string) bool {
	s := strings.ToLower(strings.TrimSpace(statement))
	if len(s) < 12 {
		return true
	}
	for _, m := range p.rawMessages {
		if s == m || strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// applyMemory enforces the caps (at most MaxMemoryWrites add/replace, at most
// MaxRetire expire/reject) and persists through Memory.Remember, which does
// lookup-before-save and forgets a superseded note only after the new note
// is saved.
func (p *passRun) applyMemory(ctx context.Context, ops []MemoryOp, model string, rec *HealthRecord) {
	r := p.r
	writes, retires := 0, 0
	for _, op := range ops {
		kind := strings.ToLower(strings.TrimSpace(op.Op))
		switch kind {
		case "add", "replace":
			if writes >= r.cfg.MaxMemoryWrites {
				rec.MemorySkipped++
				r.log.Info().Str("workspace", p.ws).Str("op", kind).Str("key", op.Key).Int("cap", r.cfg.MaxMemoryWrites).Msg("reflection memory write skipped: per-pass cap reached")
				continue
			}
			if err := p.write(ctx, kind, op, model); err != nil {
				rec.MemorySkipped++
				r.log.Info().Err(err).Str("workspace", p.ws).Str("op", kind).Str("key", op.Key).Msg("reflection memory write skipped")
				continue
			}
			writes++
		case "expire", "reject":
			if retires >= r.cfg.MaxRetire {
				rec.MemorySkipped++
				continue
			}
			status := StatusExpired
			if kind == "reject" {
				status = StatusRejected
			}
			target := slug(op.Target)
			if err := p.retire(ctx, target, status, op.Reason, model); err != nil {
				rec.MemorySkipped++
				r.log.Info().Err(err).Str("workspace", p.ws).Str("op", kind).Str("target", target).Msg("reflection memory retire skipped")
				continue
			}
			retires++
		default:
			rec.MemorySkipped++
		}
	}
	rec.MemoryWritten, rec.MemoryRetired = writes, retires
}

func (p *passRun) write(ctx context.Context, op string, m MemoryOp, model string) error {
	r := p.r
	if r.d.Memory == nil {
		return fmt.Errorf("x-ray memory is not configured")
	}
	key := slug(m.Key)
	target := slug(m.Target)
	if op == "replace" {
		if target == "" {
			target = key
		}
		if key == "" {
			key = target
		}
		if _, ok := p.items[target]; !ok {
			return fmt.Errorf("replace target %q is not a current item", target)
		}
	}
	if key == "" {
		return fmt.Errorf("key is required")
	}
	mk := strings.ToLower(strings.TrimSpace(m.Kind))
	ttl, ok := memoryKinds[mk]
	if !ok {
		return fmt.Errorf("invalid kind %q (want fact, pattern, theory, or question)", m.Kind)
	}
	statement := strings.Join(strings.Fields(m.Statement), " ")
	if p.isNoise(statement) {
		return fmt.Errorf("statement looks like a raw alert or noise")
	}
	if len(statement) > 600 {
		statement = statement[:600] + "…"
	}
	verified, checkStatus := false, "none"
	if m.Check != nil {
		ok, err := p.runCheck(ctx, *m.Check)
		switch {
		case err != nil:
			checkStatus = "error"
			r.log.Info().Err(err).Str("workspace", p.ws).Str("key", key).Msg("reflection claim check error")
		case ok:
			verified, checkStatus = true, "passed"
		default:
			checkStatus = "failed"
			if mk == "fact" {
				mk, ttl = "theory", memoryKinds["theory"]
			}
		}
	}
	text := statement
	if ev := strings.TrimSpace(m.Evidence); ev != "" {
		text += " Evidence: " + trim(ev, 300)
	}
	extra := map[string]string{
		"workspace":      p.ws,
		"memory_key":     itemMemoryKey(key),
		"memory_kind":    mk,
		"verified":       fmt.Sprint(verified),
		"check_status":   checkStatus,
		"status":         StatusActive,
		"statement_hash": shortHash(statement),
		"source":         "reflection",
	}
	if model != "" {
		extra["model"] = model
	}
	if err := r.d.Memory.Remember(ctx, text, "reflection "+mk+" "+key, ReflectionType, p.ws, ttl, extra); err != nil {
		return err
	}
	r.log.Info().Str("workspace", p.ws).Str("op", op).Str("key", key).Str("kind", mk).Bool("verified", verified).Str("check_status", checkStatus).Msg("reflection memory saved")
	p.items[key] = memItem{Key: key, Kind: mk, Statement: statement, Verified: verified, CheckStatus: checkStatus}
	// Replacing under a new key: the old item is superseded only after the
	// new one was saved.
	if op == "replace" && target != key {
		if err := p.retire(ctx, target, StatusSuperseded, "replaced by "+key, model); err != nil {
			r.log.Warn().Err(err).Str("workspace", p.ws).Str("target", target).Msg("supersede old reflection item failed")
		}
	}
	return nil
}

// retire saves a tombstone for an existing item (status expired, rejected or
// superseded, short ttl). Remember's dedup then forgets the old note, after
// the tombstone is saved. Only current items can be retired.
func (p *passRun) retire(ctx context.Context, key, status, reason, model string) error {
	r := p.r
	it, ok := p.items[key]
	if !ok || key == "" {
		return fmt.Errorf("target %q is not a current item", key)
	}
	if r.d.Memory == nil {
		return fmt.Errorf("x-ray memory is not configured")
	}
	text := strings.ToUpper(status[:1]) + status[1:] + ": " + it.Statement
	if reason = strings.TrimSpace(reason); reason != "" {
		text += " Reason: " + trim(reason, 300)
	}
	extra := map[string]string{
		"workspace":      p.ws,
		"memory_key":     itemMemoryKey(key),
		"memory_kind":    it.Kind,
		"verified":       "false",
		"check_status":   firstNonEmpty(it.CheckStatus, "none"),
		"status":         status,
		"statement_hash": shortHash(it.Statement),
		"source":         "reflection",
	}
	if model != "" {
		extra["model"] = model
	}
	if err := r.d.Memory.Remember(ctx, text, "reflection "+status+" "+key, ReflectionType, p.ws, "1d", extra); err != nil {
		return err
	}
	r.log.Info().Str("workspace", p.ws).Str("key", key).Str("status", status).Str("reason", reason).Msg("reflection memory retired")
	delete(p.items, key)
	return nil
}

// runCheck evaluates a claim check against the agent's internal state via
// the in-process tools. Only read tools are allowed.
func (p *passRun) runCheck(ctx context.Context, c Check) (bool, error) {
	r := p.r
	if r.d.Tools == nil {
		return false, fmt.Errorf("internal tools are not configured")
	}
	tool := ""
	switch strings.ToLower(strings.TrimSpace(c.Source)) {
	case "issues":
		tool = "get_issues"
	case "events":
		tool = "get_events"
	case "services":
		tool = "get_services"
	default:
		return false, fmt.Errorf("invalid check source %q", c.Source)
	}
	args := map[string]any{}
	if s := strings.TrimSpace(c.ArgsJSON); s != "" {
		if err := json.Unmarshal([]byte(s), &args); err != nil {
			return false, fmt.Errorf("check args_json: %w", err)
		}
	}
	out, err := r.d.Tools.Call(ctx, tool, args)
	if err != nil {
		return false, err
	}
	if tool == "get_issues" {
		out = scopeIssues(out, p.ws)
	}
	n := countResult(out)
	switch strings.ToLower(strings.TrimSpace(c.Expect)) {
	case "exists":
		return n > 0, nil
	case "absent":
		return n == 0, nil
	case "count_gte":
		return n >= c.Value, nil
	case "count_lte":
		return n <= c.Value, nil
	default:
		return false, fmt.Errorf("invalid check expect %q", c.Expect)
	}
}

func countResult(out map[string]any) int {
	for _, k := range []string{"issues", "events", "services"} {
		if list, ok := out[k].([]any); ok {
			if t, ok := out["total"].(float64); ok && k != "issues" {
				return int(t)
			}
			return len(list)
		}
	}
	if t, ok := out["total"].(float64); ok {
		return int(t)
	}
	return 0
}

var impacts = map[string]bool{"none": true, "low": true, "medium": true, "high": true, "critical": true}

// assessRisks validates the risk assessment. A risk is confirmed only when
// it names an open issue in this workspace; a prediction alone never is.
func (p *passRun) assessRisks(in []RiskOut) []Risk {
	out := []Risk{}
	for _, ro := range in {
		pred := strings.TrimSpace(ro.Prediction)
		if pred == "" {
			continue
		}
		impact := strings.ToLower(strings.TrimSpace(ro.Impact))
		if !impacts[impact] {
			impact = "low"
		}
		rk := Risk{Prediction: pred, Service: ro.Service, Impact: impact, BusinessImpact: trim(ro.BusinessImpact, 300), Likelihood: clamp01(ro.Likelihood)}
		if id := strings.TrimSpace(ro.ConfirmedByIssue); id != "" {
			if iss, ok := p.issue(id); ok && issue.StatusOf(iss) == issue.StatusOpen {
				rk.Confirmed, rk.ConfirmedBy = true, id
			}
		}
		out = append(out, rk)
	}
	return out
}

func (p *passRun) issue(id string) (issue.Issue, bool) {
	if p.r.d.Issues == nil {
		return issue.Issue{}, false
	}
	iss, ok := p.r.d.Issues.Get(id)
	if !ok || iss.Workspace != p.ws {
		return issue.Issue{}, false
	}
	return iss, true
}

// sendMessages groups messages by cause, drops ones already announced, caps
// them, and sends through the announcer. No messages is the normal case.
func (p *passRun) sendMessages(ctx context.Context, in []MessageOut) int {
	r := p.r
	if len(in) == 0 || r.d.Announcer == nil {
		return 0
	}
	type group struct {
		msg analyzer.TeamMessage
		ids map[string]bool
	}
	var order []string
	groups := map[string]*group{}
	for _, m := range in {
		title := strings.TrimSpace(m.Title)
		if title == "" {
			continue
		}
		cause := strings.ToLower(strings.Join(strings.Fields(firstNonEmpty(m.Cause, title)), " "))
		g, ok := groups[cause]
		if !ok {
			g = &group{msg: analyzer.TeamMessage{Workspace: p.ws, Title: title, Cause: strings.TrimSpace(firstNonEmpty(m.Cause, title))}, ids: map[string]bool{}}
			groups[cause] = g
			order = append(order, cause)
		}
		if b := strings.TrimSpace(m.Body); b != "" {
			if g.msg.Body == "" {
				g.msg.Body = b
			} else {
				g.msg.Body += "; " + b
			}
		}
		if sev := strings.ToLower(strings.TrimSpace(m.Severity)); sev != "" {
			if s, ok := issue.ParseSeverity(sev); ok && issue.Rank(s) > rankOf(g.msg.Severity) {
				g.msg.Severity = string(s)
			}
		}
		for _, id := range m.IssueIDs {
			if _, ok := p.issue(strings.TrimSpace(id)); ok {
				g.ids[strings.TrimSpace(id)] = true
			}
		}
	}
	sent := 0
	for _, cause := range order {
		if sent >= r.cfg.MaxMessages {
			r.log.Info().Str("workspace", p.ws).Int("cap", r.cfg.MaxMessages).Msg("reflection messages capped")
			break
		}
		g := groups[cause]
		for id := range g.ids {
			g.msg.IssueIDs = append(g.msg.IssueIDs, id)
		}
		sort.Strings(g.msg.IssueIDs)
		g.msg.Key = shortHash(p.ws, cause, strings.Join(g.msg.IssueIDs, ","))
		if p.alreadyAnnounced(ctx, g.msg.Key) {
			r.log.Debug().Str("workspace", p.ws).Str("announce_key", g.msg.Key).Msg("reflection message already announced")
			continue
		}
		if err := r.d.Announcer.AnnounceMessage(ctx, g.msg); err != nil {
			r.log.Warn().Err(err).Str("workspace", p.ws).Msg("reflection message failed")
			continue
		}
		r.mu.Lock()
		r.announced[g.msg.Key] = true
		r.mu.Unlock()
		sent++
	}
	return sent
}

func rankOf(s string) int {
	if sev, ok := issue.ParseSeverity(s); ok {
		return issue.Rank(sev)
	}
	return -1
}

func (p *passRun) alreadyAnnounced(ctx context.Context, key string) bool {
	r := p.r
	r.mu.Lock()
	seen := r.announced[key]
	r.mu.Unlock()
	if seen {
		return true
	}
	if r.d.Memory == nil {
		return false
	}
	mk := "announce:" + key
	notes, err := r.d.Memory.SearchMemory(ctx, mk, "memory_key="+mk, 5)
	if err != nil {
		return false
	}
	for _, n := range notes {
		if n.Attrs["memory_key"] == mk {
			r.mu.Lock()
			r.announced[key] = true
			r.mu.Unlock()
			return true
		}
	}
	return false
}

// applyIssueActions runs optional issue actions. Off by default; with
// --reflection-issue-actions each action is validated (issue exists, belongs
// to the workspace, is open; merge needs the same service), capped, logged,
// and skipped in dry-run.
func (p *passRun) applyIssueActions(in []IssueAction, model string) []string {
	r := p.r
	if len(in) == 0 {
		return nil
	}
	if !r.cfg.IssueActions || r.d.Issues == nil {
		r.log.Info().Str("workspace", p.ws).Int("proposed", len(in)).Msg("reflection issue actions ignored: --reflection-issue-actions is off")
		return nil
	}
	var done []string
	for _, a := range in {
		if len(done) >= r.cfg.MaxActions {
			r.log.Info().Str("workspace", p.ws).Int("cap", r.cfg.MaxActions).Msg("reflection issue actions capped")
			break
		}
		desc, err := p.issueAction(a, model)
		ev := r.log.Info().Str("component", "reflection").Str("workspace", p.ws).Str("action", a.Op).Str("issue.id", a.IssueID).Str("target", a.TargetIssueID).Str("reason", a.Reason).Bool("dry_run", r.cfg.DryRun)
		if err != nil {
			ev.Err(err).Msg("reflection issue action rejected")
			continue
		}
		ev.Msg("reflection issue action")
		done = append(done, desc)
	}
	return done
}

func (p *passRun) issueAction(a IssueAction, model string) (string, error) {
	r := p.r
	op := strings.ToLower(strings.TrimSpace(a.Op))
	reason := strings.TrimSpace(a.Reason)
	if reason == "" {
		return "", fmt.Errorf("reason is required")
	}
	now := r.d.Now()
	prefix := ""
	if r.cfg.DryRun {
		prefix = "dry-run "
	}
	switch op {
	case "close":
		iss, ok := p.issue(a.IssueID)
		if !ok {
			return "", fmt.Errorf("issue %q not found in workspace %s", a.IssueID, p.ws)
		}
		if issue.StatusOf(iss) != issue.StatusOpen {
			return "", fmt.Errorf("issue %s is not open", iss.ID)
		}
		if !r.cfg.DryRun {
			if _, ok := r.d.Issues.Close(iss.ID, "reflection: "+reason, now); !ok {
				return "", fmt.Errorf("close %s failed", iss.ID)
			}
		}
		return prefix + "close " + iss.ID, nil
	case "merge":
		src, ok := p.issue(a.IssueID)
		if !ok {
			return "", fmt.Errorf("issue %q not found in workspace %s", a.IssueID, p.ws)
		}
		dst, ok := p.issue(a.TargetIssueID)
		if !ok {
			return "", fmt.Errorf("target issue %q not found in workspace %s", a.TargetIssueID, p.ws)
		}
		if src.ID == dst.ID {
			return "", fmt.Errorf("cannot merge an issue into itself")
		}
		if issue.StatusOf(src) != issue.StatusOpen || issue.StatusOf(dst) != issue.StatusOpen {
			return "", fmt.Errorf("both issues must be open")
		}
		if src.Key.Service != dst.Key.Service {
			return "", fmt.Errorf("merge needs the same service (%s vs %s)", src.Key.Service, dst.Key.Service)
		}
		if !r.cfg.DryRun {
			if _, _, ok := r.d.Issues.Merge(src.ID, dst.ID, now); !ok {
				return "", fmt.Errorf("merge %s into %s failed", src.ID, dst.ID)
			}
		}
		return prefix + "merge " + src.ID + "->" + dst.ID, nil
	case "update":
		iss, ok := p.issue(a.IssueID)
		if !ok {
			return "", fmt.Errorf("issue %q not found in workspace %s", a.IssueID, p.ws)
		}
		if issue.StatusOf(iss) != issue.StatusOpen {
			return "", fmt.Errorf("issue %s is not open", iss.ID)
		}
		sev, ok := issue.ParseSeverity(a.Severity)
		if !ok {
			return "", fmt.Errorf("invalid severity %q", a.Severity)
		}
		final := issue.Clamp(iss.Severity, sev)
		if final == iss.Severity {
			return "", fmt.Errorf("severity unchanged (%s)", final)
		}
		if !r.cfg.DryRun {
			if _, ok := r.d.Issues.RecordChange(iss.ID, final, "reflection: "+reason, model, 0, now); !ok {
				return "", fmt.Errorf("update %s failed", iss.ID)
			}
		}
		return prefix + "update " + iss.ID + " " + string(iss.Severity) + "->" + string(final), nil
	case "open":
		service := strings.TrimSpace(a.Service)
		if service == "" {
			return "", fmt.Errorf("service is required")
		}
		svc, ok := p.knownService(service)
		if !ok {
			return "", fmt.Errorf("service %q is not known to the agent", service)
		}
		sev, ok := issue.ParseSeverity(firstNonEmpty(a.Severity, "warning"))
		if !ok || sev == issue.Critical {
			// Reflection never opens a critical issue; that path announces.
			sev = issue.Warning
		}
		key := issue.Key{Service: service, Reason: "Reflection", InvolvedKind: "Service", InvolvedNamespace: svc.Namespace, InvolvedName: service}
		if r.cfg.DryRun {
			return prefix + "open " + service, nil
		}
		iss, isNew := r.d.Issues.OpenOrAppend(key, p.ws, svc, issue.EventRef{Reason: "Reflection", Note: trim(reason, 300), Count: 1, At: now}, sev, now)
		if !isNew {
			return "append " + iss.ID, nil
		}
		return "open " + iss.ID, nil
	default:
		return "", fmt.Errorf("invalid op %q", a.Op)
	}
}

func (p *passRun) knownService(name string) (issue.ServiceInfo, bool) {
	r := p.r
	if r.d.Issues != nil {
		for _, iss := range r.d.Issues.List() {
			if iss.Key.Service == name && iss.Workspace == p.ws {
				return iss.Service, true
			}
		}
	}
	if r.d.Tools != nil {
		out, err := r.d.Tools.Call(context.Background(), "get_services", map[string]any{"name": name})
		if err == nil {
			if list, ok := out["services"].([]any); ok && len(list) > 0 {
				info := issue.ServiceInfo{Name: name}
				if m, ok := list[0].(map[string]any); ok {
					if qn, ok := m["qn"].(string); ok {
						info.QN = qn
					}
				}
				return info, true
			}
		}
	}
	return issue.ServiceInfo{}, false
}

// applyRules creates optional temporary rules. Off by default; with
// --reflection-rules each rule needs a reason and at least one match field,
// its TTL is capped, at most MaxRules per pass, logged, skipped in dry-run.
func (p *passRun) applyRules(in []RuleOut) []string {
	r := p.r
	if len(in) == 0 {
		return nil
	}
	if !r.cfg.RulesEnabled || r.d.Rules == nil {
		r.log.Info().Str("workspace", p.ws).Int("proposed", len(in)).Msg("reflection rules ignored: --reflection-rules is off")
		return nil
	}
	var done []string
	for _, ro := range in {
		if len(done) >= r.cfg.MaxRules {
			r.log.Info().Str("workspace", p.ws).Int("cap", r.cfg.MaxRules).Msg("reflection rules capped")
			break
		}
		if strings.TrimSpace(ro.Reason) == "" {
			r.log.Info().Str("workspace", p.ws).Msg("reflection rule rejected: reason is required")
			continue
		}
		ttl := r.cfg.DefaultRuleTTL
		if s := strings.TrimSpace(ro.TTL); s != "" {
			d, err := time.ParseDuration(s)
			if err != nil || d <= 0 {
				r.log.Info().Str("workspace", p.ws).Str("ttl", s).Msg("reflection rule rejected: invalid ttl")
				continue
			}
			ttl = d
		}
		rule := rules.Rule{
			Workspace: p.ws,
			Action:    ro.Action,
			Reason:    trim(ro.Reason, 300),
			Source:    "reflection",
			Match: rules.Match{
				Reason: ro.MatchReason, Namespace: ro.MatchNamespace, Kind: ro.MatchKind,
				NamePrefix: ro.MatchNamePrefix, Service: ro.MatchService, MessageContains: ro.MatchMessage,
			},
		}
		ev := r.log.Info().Str("workspace", p.ws).Str("action", ro.Action).Str("reason", ro.Reason).Dur("ttl", ttl).Bool("dry_run", r.cfg.DryRun)
		if r.cfg.DryRun {
			if rule.Match.Empty() {
				ev.Msg("reflection rule rejected: no match field")
				continue
			}
			ev.Msg("reflection rule (dry-run)")
			done = append(done, "dry-run "+ro.Action)
			continue
		}
		added, err := r.d.Rules.Add(rule, ttl)
		if err != nil {
			ev.Err(err).Msg("reflection rule rejected")
			continue
		}
		ev.Str("rule.id", added.ID).Time("expires", added.Expires).Msg("reflection rule created")
		done = append(done, added.ID+" "+added.Action)
	}
	return done
}

func clamp01(f float64) float64 {
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

func trim(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
