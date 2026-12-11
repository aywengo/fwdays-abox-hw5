package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/triageagent-dev/alwayson/internal/filter"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/observe"
	"github.com/triageagent-dev/alwayson/internal/usage"
)

var (
	issueTimeFields    = []string{"opened", "first_seen", "last_seen", "closed"}
	eventTimeFields    = []string{"first_seen", "last_seen"}
	serviceTimeFields  = []string{"last_looked_up"}
	issueSortFields    = []string{"last_seen", "first_seen", "opened", "closed", "severity", "count", "service", "issue_id", "blast_radius", "tier"}
	eventSortFields    = []string{"last_seen", "first_seen", "count", "reason", "namespace", "service", "event_name"}
	serviceSortFields  = []string{"blast_radius", "last_looked_up", "name", "qn", "tier", "dependents", "open_issue_count", "team", "domain"}
	issueFieldNames    = []string{"issue_id", "service", "severity", "starting_severity", "status", "count", "event_count", "first_seen", "last_seen", "closed_at", "workspace", "last_decision", "events", "tier", "team", "domain", "blast_radius"}
	eventFieldNames    = []string{"event_name", "uid", "namespace", "type", "reason", "message", "involved_kind", "involved_namespace", "involved_name", "count", "first_seen", "last_seen", "outcome", "service", "tier", "team", "domain", "blast_radius"}
	serviceFieldNames  = []string{"name", "qn", "blast_radius", "tier", "team", "domain", "dependents", "severity", "last_looked_up", "open_issue_count", "upstream", "downstream"}
	defaultIssueSort   = []filter.SortKey{{Field: "severity", Desc: true}, {Field: "last_seen", Desc: true}}
	defaultEventSort   = []filter.SortKey{{Field: "last_seen", Desc: true}}
	defaultServiceSort = []filter.SortKey{{Field: "last_looked_up", Desc: true}}
)

func (s *Server) getIssues(_ context.Context, _ *mcp.CallToolRequest, in getIssuesArgs) (*mcp.CallToolResult, getIssuesOut, error) {
	q, err := s.parseIssueQuery(in)
	if err != nil {
		return nil, getIssuesOut{Issues: []map[string]any{}}, err
	}
	if s == nil || s.src.Issues == nil {
		return nil, getIssuesOut{Issues: []map[string]any{}, Note: "issue store is not configured"}, nil
	}
	if id := strings.TrimSpace(in.IssueID); id != "" {
		iss, ok := s.src.Issues.Get(id)
		if !ok {
			return nil, getIssuesOut{Issues: []map[string]any{}, Total: 0, Note: "no issue with issue_id=" + id}, nil
		}
		items, err := filter.ProjectAll([]IssueView{issueView(iss, s.issueMeta(iss))}, q.Fields)
		if err != nil {
			return nil, getIssuesOut{Issues: []map[string]any{}}, err
		}
		return nil, getIssuesOut{Issues: toMaps(items), Total: 1}, nil
	}

	var views []IssueView
	for _, iss := range s.src.Issues.List() {
		if !matchIssue(iss, q, s.issueMeta(iss)) {
			continue
		}
		views = append(views, issueView(iss, s.issueMeta(iss)))
	}
	sortIssueViews(views, q.Sort)
	page, total, next := filter.Page(views, q.Limit, q.Offset)
	items, err := filter.ProjectAll(page, q.Fields)
	if err != nil {
		return nil, getIssuesOut{Issues: []map[string]any{}}, err
	}
	return nil, getIssuesOut{Issues: toMaps(items), Total: total, NextOffset: next}, nil
}

func (s *Server) getEvents(_ context.Context, _ *mcp.CallToolRequest, in getEventsArgs) (*mcp.CallToolResult, getEventsOut, error) {
	q, exact, err := s.parseEventQuery(in)
	if err != nil {
		return nil, getEventsOut{Events: []map[string]any{}}, err
	}
	if s == nil || s.src.Events == nil {
		return nil, getEventsOut{Events: []map[string]any{}, Note: "event buffer is not configured"}, nil
	}

	var recs []observe.EventRecord
	if exact.EventName != "" || exact.UID != "" || exact.ExactInvolved {
		recs = s.src.Events.Query(exact)
		out := getEventsOut{Events: []map[string]any{}, Total: 0}
		if len(recs) == 0 {
			out.Note = exactEventMiss(exact)
			return nil, out, nil
		}
		views := make([]EventView, 0, len(recs))
		for _, r := range recs {
			views = append(views, eventView(r, s.eventMeta(r)))
		}
		items, err := filter.ProjectAll(views, q.Fields)
		if err != nil {
			return nil, getEventsOut{Events: []map[string]any{}}, err
		}
		return nil, getEventsOut{Events: toMaps(items), Total: len(views)}, nil
	}

	var views []EventView
	for _, r := range s.src.Events.List() {
		if !matchEvent(r, q, s.eventMeta(r)) {
			continue
		}
		views = append(views, eventView(r, s.eventMeta(r)))
	}
	sortEventViews(views, q.Sort)
	page, total, next := filter.Page(views, q.Limit, q.Offset)
	items, err := filter.ProjectAll(page, q.Fields)
	if err != nil {
		return nil, getEventsOut{Events: []map[string]any{}}, err
	}
	return nil, getEventsOut{Events: toMaps(items), Total: total, NextOffset: next}, nil
}

func (s *Server) getServices(ctx context.Context, _ *mcp.CallToolRequest, in getServicesArgs) (*mcp.CallToolResult, getServicesOut, error) {
	q, err := s.parseServiceQuery(in)
	if err != nil {
		return nil, getServicesOut{Services: []map[string]any{}}, err
	}
	if s == nil || s.src.Services == nil {
		return nil, getServicesOut{Services: []map[string]any{}, Note: "service catalog is not configured"}, nil
	}

	name, qn := strings.TrimSpace(in.Name), strings.TrimSpace(in.QN)
	if name != "" || qn != "" {
		// Always load the full x-ray node on an exact lookup so upstream,
		// downstream, dependents and blast_radius are populated even when
		// a search preview or a stale cache entry lacks edges.
		recs, note := s.src.Services.Query(ctx, observe.ServiceQuery{Name: name, QN: qn, Refresh: true})
		if len(recs) == 0 {
			return nil, getServicesOut{Services: []map[string]any{}, Note: note}, nil
		}
		views := []ServiceView{serviceView(recs[0])}
		items, err := filter.ProjectAll(views, q.Fields)
		if err != nil {
			return nil, getServicesOut{Services: []map[string]any{}}, err
		}
		return nil, getServicesOut{Services: toMaps(items), Total: 1, Note: note}, nil
	}

	var recs []observe.ServiceRecord
	var note string
	if in.Refresh {
		recs, note = s.src.Services.Query(ctx, observe.ServiceQuery{
			Refresh: true,
			Query:   strings.TrimSpace(in.Query),
			Order:   strings.TrimSpace(in.Order),
			Limit:   filter.MaxLimit,
		})
	} else if lister, ok := s.src.Services.(interface {
		ListCached() []observe.ServiceRecord
	}); ok {
		recs = lister.ListCached()
	} else {
		recs, note = s.src.Services.Query(ctx, observe.ServiceQuery{Limit: filter.MaxLimit})
	}

	var views []ServiceView
	for _, r := range recs {
		if !matchService(r, q) {
			continue
		}
		views = append(views, serviceView(r))
	}
	sortServiceViews(views, q.Sort)
	page, total, next := filter.Page(views, q.Limit, q.Offset)
	items, err := filter.ProjectAll(page, q.Fields)
	if err != nil {
		return nil, getServicesOut{Services: []map[string]any{}}, err
	}
	return nil, getServicesOut{Services: toMaps(items), Total: total, NextOffset: next, Note: note}, nil
}

func (s *Server) parseIssueQuery(in getIssuesArgs) (filter.Query, error) {
	var q filter.Query
	var err error
	if q.Status, err = filter.ParseStatus(in.Status, true); err != nil {
		return q, err
	}
	q.Service, q.Team, q.Domain = in.Service.Values(), in.Team.Values(), in.Domain.Values()
	if q.Severity, q.MinSeverity, err = filter.ParseSeverities(in.Severity, in.MinSeverity); err != nil {
		return q, err
	}
	if q.Tiers, q.MinTier, q.MaxTier, err = filter.ParseTiers(in.Tier, in.MinTier, in.MaxTier); err != nil {
		return q, err
	}
	if q.MinBlast, q.MaxBlast, err = filter.ParseBlast(in.MinBlastRadius, in.MaxBlastRadius); err != nil {
		return q, err
	}
	tw, err := filter.ParseTimeWindow(in.Since, in.Until, in.Date, in.TZ, in.TimeField, s.now(), s.loc(), issueTimeFields, "last_seen")
	if err != nil {
		return q, err
	}
	q.Since, q.Until, q.UntilExcl, q.TimeField = tw.Since, tw.Until, tw.UntilExcl, tw.TimeField
	if q.Sort, err = filter.ParseSort(in.Sort, issueSortFields, defaultIssueSort); err != nil {
		return q, err
	}
	if q.Fields, err = filter.ParseFields(in.Fields, issueFieldNames); err != nil {
		return q, err
	}
	q.Limit, q.Offset = in.Limit, in.Offset
	return q, nil
}

func (s *Server) parseEventQuery(in getEventsArgs) (filter.Query, observe.EventQuery, error) {
	var q filter.Query
	var err error
	q.Service, q.Team, q.Domain = in.Service.Values(), in.Team.Values(), in.Domain.Values()
	q.Namespace, q.Reason, q.Kind, q.Outcome = in.Namespace.Values(), in.Reason.Values(), in.Kind.Values(), in.Outcome.Values()
	if q.Tiers, q.MinTier, q.MaxTier, err = filter.ParseTiers(in.Tier, in.MinTier, in.MaxTier); err != nil {
		return q, observe.EventQuery{}, err
	}
	if q.MinBlast, q.MaxBlast, err = filter.ParseBlast(in.MinBlastRadius, in.MaxBlastRadius); err != nil {
		return q, observe.EventQuery{}, err
	}
	tw, err := filter.ParseTimeWindow(in.Since, in.Until, in.Date, in.TZ, in.TimeField, s.now(), s.loc(), eventTimeFields, "last_seen")
	if err != nil {
		return q, observe.EventQuery{}, err
	}
	q.Since, q.Until, q.UntilExcl, q.TimeField = tw.Since, tw.Until, tw.UntilExcl, tw.TimeField
	if q.Sort, err = filter.ParseSort(in.Sort, eventSortFields, defaultEventSort); err != nil {
		return q, observe.EventQuery{}, err
	}
	if q.Fields, err = filter.ParseFields(in.Fields, eventFieldNames); err != nil {
		return q, observe.EventQuery{}, err
	}
	q.Limit, q.Offset = in.Limit, in.Offset
	exact := observe.EventQuery{
		EventName:         strings.TrimSpace(in.EventName),
		UID:               strings.TrimSpace(in.UID),
		InvolvedNamespace: strings.TrimSpace(in.InvolvedNamespace),
		InvolvedKind:      strings.TrimSpace(in.InvolvedKind),
		InvolvedName:      strings.TrimSpace(in.InvolvedName),
		Limit:             filter.MaxLimit,
	}
	exact.ExactInvolved = exact.InvolvedNamespace != "" && exact.InvolvedKind != "" && exact.InvolvedName != ""
	return q, exact, nil
}

func (s *Server) parseServiceQuery(in getServicesArgs) (filter.Query, error) {
	var q filter.Query
	var err error
	q.Service, q.Team, q.Domain = in.Service.Values(), in.Team.Values(), in.Domain.Values()
	if q.Tiers, q.MinTier, q.MaxTier, err = filter.ParseTiers(in.Tier, in.MinTier, in.MaxTier); err != nil {
		return q, err
	}
	if q.MinBlast, q.MaxBlast, err = filter.ParseBlast(in.MinBlastRadius, in.MaxBlastRadius); err != nil {
		return q, err
	}
	q.HasOpenIssues = in.HasOpenIssues
	tw, err := filter.ParseTimeWindow(in.Since, in.Until, in.Date, in.TZ, in.TimeField, s.now(), s.loc(), serviceTimeFields, "last_looked_up")
	if err != nil {
		return q, err
	}
	q.Since, q.Until, q.UntilExcl, q.TimeField = tw.Since, tw.Until, tw.UntilExcl, tw.TimeField
	if q.Sort, err = filter.ParseSort(in.Sort, serviceSortFields, defaultServiceSort); err != nil {
		return q, err
	}
	if q.Fields, err = filter.ParseFields(in.Fields, serviceFieldNames); err != nil {
		return q, err
	}
	q.Limit, q.Offset = in.Limit, in.Offset
	return q, nil
}

func matchIssue(iss issue.Issue, q filter.Query, meta svcMeta) bool {
	if !q.AcceptsStatus(iss.Status) {
		return false
	}
	if !filter.InList(issue.ServiceName(iss), q.Service) {
		return false
	}
	if !filter.InList(meta.Team, q.Team) || !filter.InList(meta.Domain, q.Domain) {
		return false
	}
	if !q.AcceptsSeverity(string(iss.Severity)) || !q.AcceptsTier(meta.Tier, meta.TierKnown) || !q.AcceptsBlast(meta.Blast, meta.BlastKnown) {
		return false
	}
	ts := iss.Updated
	switch q.TimeField {
	case "opened", "first_seen":
		ts = iss.Created
	case "closed":
		ts = iss.ClosedAt
	}
	return q.AcceptsTime(ts)
}

func matchEvent(r observe.EventRecord, q filter.Query, meta svcMeta) bool {
	if !filter.InList(r.EventNamespace, q.Namespace) || !filter.InList(r.Reason, q.Reason) || !filter.InList(r.InvolvedKind, q.Kind) || !filter.InList(r.Outcome, q.Outcome) {
		return false
	}
	if !filter.InList(r.Service, q.Service) || !filter.InList(meta.Team, q.Team) || !filter.InList(meta.Domain, q.Domain) {
		return false
	}
	if !q.AcceptsTier(meta.Tier, meta.TierKnown) || !q.AcceptsBlast(meta.Blast, meta.BlastKnown) {
		return false
	}
	ts := r.LastSeen
	if q.TimeField == "first_seen" {
		ts = r.FirstSeen
	}
	return q.AcceptsTime(ts)
}

func matchService(r observe.ServiceRecord, q filter.Query) bool {
	if !filter.InList(r.Name, q.Service) || !filter.InList(r.Team, q.Team) || !filter.InList(r.Domain, q.Domain) {
		return false
	}
	if !q.AcceptsTier(r.Tier, r.TierKnown) || !q.AcceptsBlast(r.Blast, r.BlastKnown) {
		return false
	}
	if q.HasOpenIssues != nil {
		has := r.OpenIssues > 0
		if has != *q.HasOpenIssues {
			return false
		}
	}
	return q.AcceptsTime(r.LastLookedUp)
}

type svcMeta struct {
	Tier       int
	TierKnown  bool
	Team       string
	Domain     string
	Blast      float64
	BlastKnown bool
}

func (s *Server) issueMeta(iss issue.Issue) svcMeta {
	m := svcMeta{
		Tier: iss.Service.Tier, TierKnown: iss.Service.TierKnown,
		Team: iss.Service.Team, Domain: iss.Service.Domain,
	}
	if iss.Service.Blast != 0 {
		m.Blast, m.BlastKnown = iss.Service.Blast, true
	}
	if rec, ok := s.cacheGet(iss.Key.Service, iss.Service.QN); ok {
		m = m.fill(rec)
	}
	if iss.Service.TierKnown {
		m.Tier, m.TierKnown = iss.Service.Tier, true
	}
	if iss.Service.Team != "" {
		m.Team = iss.Service.Team
	}
	if iss.Service.Domain != "" {
		m.Domain = iss.Service.Domain
	}
	if iss.Service.Blast != 0 {
		m.Blast, m.BlastKnown = iss.Service.Blast, true
	}
	return m
}

func (s *Server) eventMeta(r observe.EventRecord) svcMeta {
	rec, ok := s.cacheGet(r.Service, "")
	if !ok {
		return svcMeta{}
	}
	return svcMeta{}.fill(rec)
}

func (s *Server) cacheGet(name, qn string) (observe.ServiceRecord, bool) {
	if s == nil || s.src.Cache == nil {
		return observe.ServiceRecord{}, false
	}
	if qn != "" {
		if rec, ok := s.src.Cache.GetByQN(qn); ok {
			return rec, true
		}
	}
	if name != "" {
		return s.src.Cache.GetByName(name)
	}
	return observe.ServiceRecord{}, false
}

func (m svcMeta) fill(rec observe.ServiceRecord) svcMeta {
	if !m.TierKnown && rec.TierKnown {
		m.Tier, m.TierKnown = rec.Tier, true
	}
	if m.Team == "" {
		m.Team = rec.Team
	}
	if m.Domain == "" {
		m.Domain = rec.Domain
	}
	if !m.BlastKnown && rec.BlastKnown {
		m.Blast, m.BlastKnown = rec.Blast, true
	}
	return m
}

func (s *Server) now() time.Time {
	if s != nil && s.src.Now != nil {
		return s.src.Now()
	}
	return time.Now()
}

func (s *Server) loc() *time.Location {
	if s != nil && s.src.Location != nil {
		return s.src.Location
	}
	return time.Local
}

func issueView(iss issue.Issue, meta svcMeta) IssueView {
	v := IssueView{
		IssueID:          iss.ID,
		Service:          issue.ServiceName(iss),
		Severity:         string(iss.Severity),
		StartingSeverity: string(iss.StartingSeverity),
		Status:           issue.StatusOf(iss),
		EventCount:       len(iss.Events),
		FirstSeen:        rfc3339(iss.Created),
		LastSeen:         rfc3339(iss.Updated),
		ClosedAt:         rfc3339(iss.ClosedAt),
		Workspace:        iss.Workspace,
		Team:             meta.Team,
		Domain:           meta.Domain,
	}
	if meta.TierKnown {
		v.Tier = meta.Tier
	}
	if meta.BlastKnown {
		v.BlastRadius = meta.Blast
	}
	if n := len(iss.Events); n > 0 {
		v.Count = iss.Events[n-1].Count
		refs := make([]EventRefView, 0, n)
		for _, ev := range iss.Events {
			refs = append(refs, EventRefView{
				EventName: ev.EventName,
				Reason:    ev.Reason,
				Count:     ev.Count,
				Note:      ev.Note,
			})
		}
		v.Events = refs
	}
	if n := len(iss.History); n > 0 {
		ch := iss.History[n-1]
		v.LastDecision = &DecisionView{
			Verdict:     string(ch.To),
			Reason:      ch.Reason,
			Model:       ch.Model,
			From:        string(ch.From),
			Probability: ch.Probability,
			At:          rfc3339(ch.At),
		}
	}
	return v
}

func eventView(r observe.EventRecord, meta svcMeta) EventView {
	v := EventView{
		EventName:         r.EventName,
		EventUID:          r.EventUID,
		EventNamespace:    r.EventNamespace,
		Type:              r.Type,
		Reason:            r.Reason,
		Message:           r.Message,
		InvolvedKind:      r.InvolvedKind,
		InvolvedNamespace: r.InvolvedNamespace,
		InvolvedName:      r.InvolvedName,
		Count:             r.Count,
		FirstSeen:         rfc3339(r.FirstSeen),
		LastSeen:          rfc3339(r.LastSeen),
		Outcome:           r.Outcome,
		Service:           r.Service,
		Team:              meta.Team,
		Domain:            meta.Domain,
	}
	if meta.TierKnown {
		v.Tier = meta.Tier
	}
	if meta.BlastKnown {
		v.BlastRadius = meta.Blast
	}
	return v
}

func serviceView(r observe.ServiceRecord) ServiceView {
	v := ServiceView{
		Name:         r.Name,
		QN:           r.QN,
		Team:         r.Team,
		Domain:       r.Domain,
		Severity:     r.GraphSeverity,
		LastLookedUp: rfc3339(r.LastLookedUp),
		OpenIssues:   r.OpenIssues,
	}
	if r.BlastKnown {
		v.BlastRadius = r.Blast
	}
	if r.TierKnown {
		v.Tier = r.Tier
	}
	if r.DependentsKnown {
		v.Dependents = r.Dependents
	}
	v.Upstream = append([]string(nil), r.Upstream...)
	if v.Upstream == nil {
		v.Upstream = []string{}
	}
	v.Downstream = append([]string(nil), r.Downstream...)
	if v.Downstream == nil {
		v.Downstream = []string{}
	}
	return v
}

func sortIssueViews(out []IssueView, keys []filter.SortKey) {
	if len(keys) == 0 {
		keys = defaultIssueSort
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if filter.Less(keys, func(field string) int {
				a, b := out[j], out[i]
				switch field {
				case "severity":
					return filter.CmpInt(filter.SeverityRank(a.Severity), filter.SeverityRank(b.Severity))
				case "last_seen":
					return strings.Compare(a.LastSeen, b.LastSeen)
				case "first_seen", "opened":
					return strings.Compare(a.FirstSeen, b.FirstSeen)
				case "closed":
					return strings.Compare(a.ClosedAt, b.ClosedAt)
				case "count":
					return filter.CmpInt32(a.Count, b.Count)
				case "service":
					return filter.CmpString(a.Service, b.Service)
				case "issue_id":
					return filter.CmpString(a.IssueID, b.IssueID)
				case "blast_radius":
					return filter.CmpFloat(a.BlastRadius, b.BlastRadius)
				case "tier":
					return filter.CmpInt(a.Tier, b.Tier)
				default:
					return 0
				}
			}) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
}

func sortEventViews(out []EventView, keys []filter.SortKey) {
	if len(keys) == 0 {
		keys = defaultEventSort
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if filter.Less(keys, func(field string) int {
				a, b := out[j], out[i]
				switch field {
				case "last_seen":
					return strings.Compare(a.LastSeen, b.LastSeen)
				case "first_seen":
					return strings.Compare(a.FirstSeen, b.FirstSeen)
				case "count":
					return filter.CmpInt32(a.Count, b.Count)
				case "reason":
					return filter.CmpString(a.Reason, b.Reason)
				case "namespace":
					return filter.CmpString(a.EventNamespace, b.EventNamespace)
				case "service":
					return filter.CmpString(a.Service, b.Service)
				case "event_name":
					return filter.CmpString(a.EventName, b.EventName)
				default:
					return 0
				}
			}) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
}

func sortServiceViews(out []ServiceView, keys []filter.SortKey) {
	if len(keys) == 0 {
		keys = defaultServiceSort
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if filter.Less(keys, func(field string) int {
				a, b := out[j], out[i]
				switch field {
				case "blast_radius":
					return filter.CmpFloat(a.BlastRadius, b.BlastRadius)
				case "last_looked_up":
					return strings.Compare(a.LastLookedUp, b.LastLookedUp)
				case "name":
					return filter.CmpString(a.Name, b.Name)
				case "qn":
					return filter.CmpString(a.QN, b.QN)
				case "tier":
					return filter.CmpInt(a.Tier, b.Tier)
				case "dependents":
					return filter.CmpInt(a.Dependents, b.Dependents)
				case "open_issue_count":
					return filter.CmpInt(a.OpenIssues, b.OpenIssues)
				case "team":
					return filter.CmpString(a.Team, b.Team)
				case "domain":
					return filter.CmpString(a.Domain, b.Domain)
				default:
					return 0
				}
			}) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
}

func exactEventMiss(q observe.EventQuery) string {
	if q.EventName != "" {
		return "no event with event_name=" + q.EventName
	}
	if q.UID != "" {
		return "no event with uid=" + q.UID
	}
	return "no event for " + q.InvolvedKind + " " + q.InvolvedNamespace + "/" + q.InvolvedName
}

// toMaps converts any slice of views (typed or projected) into a list of JSON
// objects, so the tool output schema is a concrete array of objects; an empty
// or nil input becomes an empty list, never null.
func toMaps(v any) []map[string]any {
	out := []map[string]any{}
	if v == nil {
		return out
	}
	b, err := json.Marshal(v)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

func (s *Server) getHealth(_ context.Context, _ *mcp.CallToolRequest, in getHealthArgs) (*mcp.CallToolResult, getHealthOut, error) {
	if s == nil || s.src.Health == nil {
		return nil, getHealthOut{Health: []map[string]any{}, Note: "reflection is not enabled"}, nil
	}
	want := in.Workspace.Values()
	items := []map[string]any{}
	for _, m := range s.src.Health.ListHealth() {
		if m == nil || !wantWorkspace(want, healthWorkspace(m)) {
			continue
		}
		items = append(items, m)
	}
	sortHealth(items)
	total := len(items)
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if len(items) > limit {
		items = items[:limit]
	}
	out := getHealthOut{Health: items, Total: total}
	if total == 0 {
		out.Note = "no reflection pass has completed yet"
	}
	return nil, out, nil
}

func (s *Server) getUsage(_ context.Context, _ *mcp.CallToolRequest, in getUsageArgs) (*mcp.CallToolResult, getUsageOut, error) {
	if s == nil || s.src.Usage == nil {
		return nil, getUsageOut{Models: []usage.ModelSnap{}, Capped: []usage.CapEvent{}, Note: "usage tracking is not configured"}, nil
	}
	snap := s.src.Usage.Snapshot()
	models := snap.Models
	if m := strings.TrimSpace(in.Model); m != "" {
		filtered := make([]usage.ModelSnap, 0, 1)
		for _, row := range models {
			if row.Model == m {
				filtered = append(filtered, row)
			}
		}
		models = filtered
	}
	if models == nil {
		models = []usage.ModelSnap{}
	}
	capped := snap.Capped
	if capped == nil {
		capped = []usage.CapEvent{}
	}
	out := getUsageOut{
		StartedAt:            formatTime(snap.StartedAt),
		Now:                  formatTime(snap.Now),
		Note:                 snap.Note,
		Workspace:            snap.Workspace,
		DailyCostEstimateUSD: snap.DailyCostEstimateUSD,
		DailyCostLimitUSD:    snap.DailyCostLimitUSD,
		Models:               models,
		Capped:               capped,
	}
	if len(models) == 0 && out.Note == "" {
		out.Note = "no usage recorded yet"
	}
	return nil, out, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}
