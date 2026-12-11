package analyzer

import (
	"context"

	"github.com/triageagent-dev/alwayson/internal/controller"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// Memory is the x-ray surface the analyzer needs. *Adapter wraps *xray.Client;
// tests use a fake.
type Memory interface {
	FindService(ctx context.Context, name, namespace string, candidates []string) (*xray.Service, error)
	Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error
	Recall(ctx context.Context, query string, limit int) ([]xray.Note, error)
	ListSkills(ctx context.Context) ([]xray.Skill, error)
	GetSkill(ctx context.Context, name string) (*xray.Skill, error)
	SearchDocs(ctx context.Context, query string, limit int) ([]string, error)
}

// Adapter makes *xray.Client implement Memory.
type Adapter struct {
	Client *xray.Client
}

func (a Adapter) FindService(ctx context.Context, name, namespace string, candidates []string) (*xray.Service, error) {
	if a.Client == nil {
		return nil, nil
	}
	return a.Client.FindService(ctx, name, namespace, candidates)
}

func (a Adapter) Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error {
	if a.Client == nil {
		return nil
	}
	return a.Client.Remember(ctx, text, title, typ, about, ttl, extra)
}

func (a Adapter) Recall(ctx context.Context, query string, limit int) ([]xray.Note, error) {
	if a.Client == nil {
		return nil, nil
	}
	return a.Client.Recall(ctx, query, limit)
}

func (a Adapter) ListSkills(ctx context.Context) ([]xray.Skill, error) {
	if a.Client == nil {
		return nil, nil
	}
	return a.Client.ListSkills(ctx)
}

func (a Adapter) GetSkill(ctx context.Context, name string) (*xray.Skill, error) {
	if a.Client == nil {
		return nil, nil
	}
	return a.Client.GetSkill(ctx, name)
}

func (a Adapter) SearchDocs(ctx context.Context, query string, limit int) ([]string, error) {
	if a.Client == nil {
		return nil, nil
	}
	return a.Client.SearchDocs(ctx, query, limit)
}

func eventNote(s controller.Summary) (text, title string, extra map[string]string) {
	title = s.Reason
	if title == "" {
		title = "event"
	}
	text = "Warning " + s.Reason + " on " + s.InvolvedKind
	if s.InvolvedNamespace != "" || s.InvolvedName != "" {
		text += " " + s.InvolvedNamespace + "/" + s.InvolvedName
	}
	if s.Message != "" {
		text += ": " + s.Message
	}
	if s.Count > 0 {
		text += " (count=" + itoa32(s.Count) + ")"
	}
	extra = map[string]string{
		"reason":               s.Reason,
		"involved_kind":        s.InvolvedKind,
		"involved_name":        s.InvolvedName,
		"involved_namespace":   s.InvolvedNamespace,
		"event_name":           s.EventName,
		"event_namespace":      s.EventNamespace,
		"reporting_controller": s.ReportingController,
		"message":              s.Message,
		"count":                itoa32(s.Count),
	}
	return text, title, extra
}

func withGraphAttrs(extra map[string]string, svc issue.ServiceInfo) map[string]string {
	if extra == nil {
		extra = map[string]string{}
	}
	if svc.Team != "" {
		extra["team"] = svc.Team
	}
	if svc.Domain != "" {
		extra["domain"] = svc.Domain
	}
	if svc.TierKnown {
		extra["tier"] = itoa32(int32(svc.Tier))
	}
	if svc.DependentsKnown {
		extra["dependents"] = itoa32(int32(svc.Dependents))
	}
	return extra
}

func issueNote(iss issue.Issue) (text, title string, extra map[string]string) {
	title = "issue " + iss.ID
	text = "Issue " + iss.ID + " for service " + iss.Key.Service + " reason " + iss.Key.Reason + " on " + iss.Key.InvolvedKind + " " + iss.Key.InvolvedNamespace + "/" + iss.Key.InvolvedName + "."
	extra = map[string]string{
		"issue_id":           iss.ID,
		"workspace":          iss.Workspace,
		"severity":           string(iss.Severity),
		"starting_severity":  string(iss.StartingSeverity),
		"reason":             iss.Key.Reason,
		"involved_kind":      iss.Key.InvolvedKind,
		"involved_name":      iss.Key.InvolvedName,
		"involved_namespace": iss.Key.InvolvedNamespace,
		"status":             issue.StatusOf(iss),
	}
	if n := len(iss.Events); n > 0 {
		last := iss.Events[n-1]
		extra["count"] = itoa32(last.Count)
		if last.Note != "" {
			extra["message"] = last.Note
		}
	}
	if issue.StatusOf(iss) == issue.StatusClosed && !iss.ClosedAt.IsZero() {
		extra["closed_at"] = iss.ClosedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	if iss.CloseReason != "" {
		extra["close_reason"] = iss.CloseReason
	}
	return text, title, extra
}

func itoa32(n int32) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
