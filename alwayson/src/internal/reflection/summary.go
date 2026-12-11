package reflection

import (
	"fmt"
	"sort"
	"strings"

	"github.com/triageagent-dev/alwayson/internal/issue"
)

// OpenIssueFacts is a precomputed block for the first reflection user turn.
func OpenIssueFacts(issues []issue.Issue) map[string]any {
	bySev := map[string]int{}
	type svcAcc struct {
		name  string
		count int
		worst issue.Severity
		ids   []string
	}
	bySvc := map[string]*svcAcc{}
	ids := make([]string, 0, len(issues))
	for _, iss := range issues {
		sev := string(iss.Severity)
		if sev == "" {
			sev = string(issue.Info)
		}
		bySev[sev]++
		ids = append(ids, iss.ID)
		name := issue.ServiceName(iss)
		if name == "" {
			name = "(unknown)"
		}
		acc, ok := bySvc[name]
		if !ok {
			acc = &svcAcc{name: name, worst: iss.Severity}
			bySvc[name] = acc
		}
		acc.count++
		acc.ids = append(acc.ids, iss.ID)
		if issue.Rank(iss.Severity) > issue.Rank(acc.worst) {
			acc.worst = iss.Severity
		}
	}
	svcs := make([]*svcAcc, 0, len(bySvc))
	for _, acc := range bySvc {
		svcs = append(svcs, acc)
	}
	sort.Slice(svcs, func(i, j int) bool {
		if issue.Rank(svcs[i].worst) != issue.Rank(svcs[j].worst) {
			return issue.Rank(svcs[i].worst) > issue.Rank(svcs[j].worst)
		}
		if svcs[i].count != svcs[j].count {
			return svcs[i].count > svcs[j].count
		}
		return svcs[i].name < svcs[j].name
	})
	if len(svcs) > 8 {
		svcs = svcs[:8]
	}
	top := make([]map[string]any, 0, len(svcs))
	for _, acc := range svcs {
		top = append(top, map[string]any{
			"name":  acc.name,
			"open":  acc.count,
			"worst": string(acc.worst),
			"ids":   acc.ids,
		})
	}
	return map[string]any{
		"open_by_severity": bySev,
		"top_services":     top,
		"open_issue_ids":   ids,
	}
}

func hasHighIssues(issues []issue.Issue) bool {
	for _, iss := range issues {
		if issue.IsHigh(iss.Severity) {
			return true
		}
	}
	return false
}

// claimsHealthyDespiteIssues reports a summary that says the workspace is
// healthy or has no open issues while warning or critical issues are open.
func claimsHealthyDespiteIssues(summary string, snap Snapshot) bool {
	if !hasHighIssues(snap.OpenIssues) {
		return false
	}
	s := strings.ToLower(strings.Join(strings.Fields(summary), " "))
	phrases := []string{
		"currently healthy",
		"is healthy",
		"workspace is healthy",
		"workspace is currently healthy",
		"no open issues",
		"no open issue",
		"without open issues",
		"no issues reported",
		"no warning events",
		"all clear",
		"no problems",
		"no incidents",
	}
	for _, p := range phrases {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// DeterministicSummary builds a short factual line from the snapshot.
// Example: "Degraded: 2 open critical issues on ate-api-server (iss-1, iss-2)."
func DeterministicSummary(snap Snapshot) string {
	type grp struct {
		name string
		ids  []string
		sev  issue.Severity
	}
	bySevSvc := map[issue.Severity]map[string]*grp{}
	counts := map[issue.Severity]int{}
	for _, iss := range snap.OpenIssues {
		counts[iss.Severity]++
		name := issue.ServiceName(iss)
		if name == "" {
			name = "(unknown)"
		}
		svcs, ok := bySevSvc[iss.Severity]
		if !ok {
			svcs = map[string]*grp{}
			bySevSvc[iss.Severity] = svcs
		}
		g, ok := svcs[name]
		if !ok {
			g = &grp{name: name, sev: iss.Severity}
			svcs[name] = g
		}
		g.ids = append(g.ids, iss.ID)
	}
	var parts []string
	for _, sev := range []issue.Severity{issue.Critical, issue.Warning, issue.Info} {
		n := counts[sev]
		if n == 0 {
			continue
		}
		noun := "issue"
		if n != 1 {
			noun = "issues"
		}
		svcs := bySevSvc[sev]
		names := make([]string, 0, len(svcs))
		for name := range svcs {
			names = append(names, name)
		}
		sort.Strings(names)
		var svcParts []string
		for _, name := range names {
			g := svcs[name]
			sort.Strings(g.ids)
			svcParts = append(svcParts, fmt.Sprintf("%s (%s)", name, strings.Join(g.ids, ", ")))
		}
		where := strings.Join(svcParts, " and ")
		parts = append(parts, fmt.Sprintf("%d open %s %s on %s", n, string(sev), noun, where))
	}
	if len(parts) == 0 {
		return "The workspace has no open issues."
	}
	label := "Attention"
	if counts[issue.Critical] > 0 || counts[issue.Warning] > 0 {
		label = "Degraded"
	}
	sum := label + ": " + strings.Join(parts, "; ") + "."
	return limitSentences(strings.Join(strings.Fields(sum), " "), 2, 400)
}

func checkSummaryAgainstFacts(out *PassOutput, snap Snapshot) string {
	if out == nil || !claimsHealthyDespiteIssues(out.HealthSummary, snap) {
		return ""
	}
	return "health_summary contradicts open issues: " + DeterministicSummary(snap) + " Do not claim the workspace is healthy or that there are no open issues."
}
