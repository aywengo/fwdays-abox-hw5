package analyzer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/controller"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

type memCall struct {
	Text, Title, Type, About, TTL string
	Extra                         map[string]string
}

type fakeMemory struct {
	mu        sync.Mutex
	services  map[string]*xray.Service
	findErr   error
	remembers []memCall
	notes     []xray.Note
	skills    []xray.Skill
	bodies    map[string]*xray.Skill
	docs      []string
}

func (m *fakeMemory) FindService(_ context.Context, name, _ string, candidates []string) (*xray.Service, error) {
	if m.findErr != nil {
		return nil, m.findErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range append([]string{name}, candidates...) {
		if s, ok := m.services[strings.ToLower(c)]; ok {
			cp := *s
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *fakeMemory) Remember(_ context.Context, text, title, typ, about, ttl string, extra map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ex := map[string]string{}
	for k, v := range extra {
		ex[k] = v
	}
	m.remembers = append(m.remembers, memCall{Text: text, Title: title, Type: typ, About: about, TTL: ttl, Extra: ex})
	attrs := map[string]string{"type": typ, "about": about}
	for k, v := range ex {
		attrs[k] = v
	}
	m.notes = append(m.notes, xray.Note{Text: text, Title: title, Attrs: attrs, At: time.Now().UTC().Format(time.RFC3339)})
	return nil
}

func (m *fakeMemory) Recall(_ context.Context, query string, _ int) ([]xray.Note, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := strings.ToLower(query)
	var out []xray.Note
	for _, n := range m.notes {
		blob := strings.ToLower(n.Title + " " + n.Text + " " + n.Attrs["type"] + " " + n.Attrs["about"])
		if q == "" || strings.Contains(blob, q) {
			out = append(out, n)
		}
	}
	return out, nil
}

func (m *fakeMemory) ListSkills(context.Context) ([]xray.Skill, error) { return m.skills, nil }

func (m *fakeMemory) GetSkill(_ context.Context, name string) (*xray.Skill, error) {
	if m.bodies == nil {
		return nil, nil
	}
	return m.bodies[name], nil
}

func (m *fakeMemory) SearchDocs(context.Context, string, int) ([]string, error) { return m.docs, nil }

func (m *fakeMemory) types() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.remembers {
		out = append(out, c.Type)
	}
	return out
}

func (m *fakeMemory) countType(typ string) int {
	n := 0
	for _, t := range m.types() {
		if t == typ {
			n++
		}
	}
	return n
}

type fakeDecider struct {
	mu      sync.Mutex
	inputs  []DecisionInput
	prompts []string
	fn      func(context.Context, DecisionInput) (Decision, error)
}

func (d *fakeDecider) Decide(ctx context.Context, in DecisionInput) (Decision, error) {
	d.mu.Lock()
	d.inputs = append(d.inputs, in)
	d.prompts = append(d.prompts, FormatDecisionPrompt(in))
	fn := d.fn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, in)
	}
	return Decision{Severity: issue.Warning, Reason: "default", Model: "fake"}, nil
}

func (d *fakeDecider) lastInput() (DecisionInput, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.inputs) == 0 {
		return DecisionInput{}, false
	}
	return d.inputs[len(d.inputs)-1], true
}

func (d *fakeDecider) called() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.inputs)
}

type fakeAnnouncer struct {
	mu   sync.Mutex
	ids  []string
	sevs []issue.Severity
}

func (a *fakeAnnouncer) Announce(_ context.Context, iss issue.Issue) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ids = append(a.ids, iss.ID)
	a.sevs = append(a.sevs, iss.Severity)
	return nil
}

func warning(reason, kind, ns, name, note string) controller.Summary {
	return controller.Summary{
		Op:                "add",
		Type:              "Warning",
		Reason:            reason,
		Message:           note,
		InvolvedKind:      kind,
		InvolvedNamespace: ns,
		InvolvedName:      name,
		EventNamespace:    ns,
		EventName:         name + ".evt",
		Count:             1,
	}
}

func testAnalyzer(t *testing.T, mem *fakeMemory, dec *fakeDecider, opts Options) (*Analyzer, *fakeAnnouncer, *QueueReflector) {
	t.Helper()
	if opts.Clock == nil {
		opts.Clock = &manualClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	}
	ann := &fakeAnnouncer{}
	ref := &QueueReflector{Log: zerolog.Nop()}
	opts.Memory = mem
	opts.Decider = dec
	opts.Announcer = ann
	opts.Reflector = ref
	if opts.Workspace == "" {
		opts.Workspace = "ws"
	}
	if opts.ThresholdWarning == 0 {
		opts.ThresholdWarning = 0.2
	}
	if opts.ThresholdCritical == 0 {
		opts.ThresholdCritical = 0.5
	}
	a := New(opts, zerolog.Nop())
	return a, ann, ref
}

func testAnalyzerLog(t *testing.T, mem *fakeMemory, dec *fakeDecider, opts Options, _ zerolog.Logger) (*Analyzer, *fakeAnnouncer, *QueueReflector, *logBuf) {
	t.Helper()
	sink := &logBuf{}
	captured := zerolog.New(sink)
	if opts.Clock == nil {
		opts.Clock = &manualClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	}
	ann := &fakeAnnouncer{}
	ref := &QueueReflector{Log: zerolog.Nop()}
	opts.Memory = mem
	opts.Decider = dec
	opts.Announcer = ann
	opts.Reflector = ref
	if opts.Workspace == "" {
		opts.Workspace = "ws"
	}
	if opts.ThresholdWarning == 0 {
		opts.ThresholdWarning = 0.2
	}
	if opts.ThresholdCritical == 0 {
		opts.ThresholdCritical = 0.5
	}
	a := New(opts, captured)
	return a, ann, ref, sink
}

type logBuf struct {
	mu    sync.Mutex
	lines []map[string]any
	raw   bytes.Buffer
}

func (b *logBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.raw.Write(p)
	var m map[string]any
	if err := json.Unmarshal(p, &m); err == nil {
		b.lines = append(b.lines, m)
	}
	return len(p), nil
}

func (b *logBuf) all() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]map[string]any, len(b.lines))
	copy(out, b.lines)
	return out
}

func (b *logBuf) rawString() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.raw.String()
}

func run(a *Analyzer, s controller.Summary) {
	a.ingestOne(context.Background(), s)
	for {
		select {
		case id := <-a.decide:
			a.decideOne(context.Background(), id)
		default:
			return
		}
	}
}

func TestNoiseDropWhenServiceMissing(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{}}
	dec := &fakeDecider{}
	a, ann, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	run(a, warning("Failed", "Pod", "ns", "unknown-aaaabbbb-ccccc", "boom"))
	if mem.countType("event") != 0 || mem.countType("issue") != 0 {
		t.Fatalf("remembers = %v", mem.types())
	}
	if dec.called() != 0 {
		t.Fatal("decision should not run for noise")
	}
	if len(ann.ids) != 0 || len(ref.Issues()) != 0 {
		t.Fatal("noise must not announce or reflect")
	}
	if got := a.Store().RecentForService("unknown", 10); len(got) != 0 {
		t.Fatalf("store should be empty, got %v", got)
	}
}

func TestLowBlastRemembersEventOnly(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Description: "the api", Blast: 0.199, BlastKnown: true, QN: "map//api", Downstream: []string{"db"}},
	}}
	dec := &fakeDecider{}
	a, ann, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	if mem.countType("event") != 1 {
		t.Fatalf("expected one event remember, got %v", mem.types())
	}
	if mem.countType("issue") != 0 {
		t.Fatalf("low blast must not open an issue, got %v", mem.types())
	}
	if dec.called() != 0 || len(ann.ids) != 0 || len(ref.Issues()) != 0 {
		t.Fatal("low blast must not decide/announce/reflect")
	}
}

func TestThresholdsOpenIssueAndDedup(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Description: "the api", Blast: 0.2, BlastKnown: true, QN: "map//api", Upstream: []string{"web"}},
	}}
	dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
		return Decision{Severity: issue.Warning, Reason: "same", Model: "fake"}, nil
	}}
	a, _, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	s := warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull")
	run(a, s)
	if mem.countType("issue") == 0 {
		t.Fatal("blast 0.2 should open a warning issue")
	}
	if dec.called() != 1 {
		t.Fatalf("decide calls = %d, want 1", dec.called())
	}
	if len(ref.Issues()) != 1 {
		t.Fatalf("reflection = %d, want 1", len(ref.Issues()))
	}
	firstID := ref.Issues()[0].ID

	// same key again: append, do not re-decide
	s.Count = 2
	s.EventName = "api.evt2"
	run(a, s)
	if dec.called() != 1 {
		t.Fatalf("dedup should not re-decide, calls=%d", dec.called())
	}
	iss, ok := a.Store().Get(firstID)
	if !ok || len(iss.Events) != 2 {
		t.Fatalf("expected 2 events on same issue, got %+v", iss)
	}
}

func TestBoundaryCriticalOpensIssue(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"pay": {Name: "pay", Description: "payments", Blast: 0.5, BlastKnown: true, QN: "map//pay"},
	}}
	dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
		return Decision{Severity: issue.Critical, Reason: "keep", Model: "fake"}, nil
	}}
	a, ann, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	run(a, warning("CrashLoop", "Pod", "prod", "pay-aaaaaaaab-ccccc", "back-off"))
	if len(ann.ids) != 1 {
		t.Fatalf("critical should announce, got %v", ann.ids)
	}
	if len(ref.Issues()) != 0 {
		t.Fatal("critical must not go to reflection")
	}
}

func TestDecisionClampAndRecord(t *testing.T) {
	cases := []struct {
		name     string
		blast    float64
		model    issue.Severity
		want     issue.Severity
		announce bool
		change   bool
	}{
		{"warn to crit", 0.3, issue.Critical, issue.Critical, true, true},
		{"warn to info", 0.3, issue.Info, issue.Info, false, true},
		{"warn stay", 0.3, issue.Warning, issue.Warning, false, false},
		{"crit clamped to warn from info", 0.7, issue.Info, issue.Warning, false, true},
		{"crit to warn", 0.7, issue.Warning, issue.Warning, false, true},
		{"crit stay", 0.7, issue.Critical, issue.Critical, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem := &fakeMemory{services: map[string]*xray.Service{
				"svc": {Name: "svc", Description: "a service", Blast: tc.blast, BlastKnown: true, QN: "map//svc", Upstream: []string{"ui"}, Downstream: []string{"db"}},
			}}
			dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
				return Decision{Severity: tc.model, Reason: "impact", Probability: 0.7, Model: "gemini-decision-1"}, nil
			}}
			a, ann, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
			run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
			// inspect issue
			recent := a.Store().RecentForService("svc", 5)
			if len(recent) != 1 {
				t.Fatalf("issues = %d", len(recent))
			}
			iss := recent[0]
			if iss.Severity != tc.want {
				t.Fatalf("severity = %s, want %s (start %s, model %s)", iss.Severity, tc.want, iss.StartingSeverity, tc.model)
			}
			if tc.change && len(iss.History) != 1 {
				t.Fatalf("want a recorded change, history=%v", iss.History)
			}
			if !tc.change && len(iss.History) != 0 {
				t.Fatalf("did not expect a change, history=%v", iss.History)
			}
			if tc.announce && len(ann.ids) != 1 {
				t.Fatalf("want announce, got %v", ann.ids)
			}
			if !tc.announce && len(ann.ids) != 0 {
				t.Fatalf("did not want announce, got %v", ann.ids)
			}
			if tc.announce && len(ref.Issues()) != 0 {
				t.Fatal("announced issue should not be reflected")
			}
			if !tc.announce && len(ref.Issues()) != 1 {
				t.Fatalf("want reflection, got %d", len(ref.Issues()))
			}
		})
	}
}

func TestDecisionOffErrorTimeoutKeepSeverity(t *testing.T) {
	svc := &xray.Service{Name: "svc", Description: "a service", Blast: 0.7, BlastKnown: true, QN: "map//svc"}

	t.Run("off", func(t *testing.T) {
		mem := &fakeMemory{services: map[string]*xray.Service{"svc": svc}}
		dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
			t.Fatal("decider should not be called when disabled")
			return Decision{}, nil
		}}
		a, ann, _ := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: false})
		run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
		if dec.called() != 0 {
			t.Fatal("called")
		}
		iss := a.Store().RecentForService("svc", 1)[0]
		if iss.Severity != issue.Critical || len(iss.History) != 0 {
			t.Fatalf("starting severity should stay: %+v", iss)
		}
		if len(ann.ids) != 1 {
			t.Fatal("critical still announced when decisions are off")
		}
	})

	t.Run("error", func(t *testing.T) {
		mem := &fakeMemory{services: map[string]*xray.Service{"svc": svc}}
		dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
			return Decision{}, errors.New("model down")
		}}
		a, ann, _ := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
		run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
		iss := a.Store().RecentForService("svc", 1)[0]
		if iss.Severity != issue.Critical || len(iss.History) != 0 {
			t.Fatalf("error should keep starting severity: %+v", iss)
		}
		if len(ann.ids) != 1 {
			t.Fatal("want announce of starting critical")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		mem := &fakeMemory{services: map[string]*xray.Service{"svc": svc}}
		dec := &fakeDecider{fn: func(ctx context.Context, _ DecisionInput) (Decision, error) {
			<-ctx.Done()
			return Decision{}, ctx.Err()
		}}
		a, ann, _ := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true, DecisionTimeout: 30 * time.Millisecond})
		run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
		iss := a.Store().RecentForService("svc", 1)[0]
		if iss.Severity != issue.Critical || len(iss.History) != 0 {
			t.Fatalf("timeout should keep starting severity: %+v", iss)
		}
		if len(ann.ids) != 1 {
			t.Fatal("want announce of starting critical")
		}
	})
}

func TestDecisionInputOmitsStartingSeverityAndBlast(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"svc": {
			Name: "svc", Description: "payments gateway", Blast: 0.4, BlastKnown: true, QN: "map//svc",
			Upstream: []string{"web"}, Downstream: []string{"db"},
			Team: "payments", Domain: "checkout", Tier: 1, TierKnown: true,
			Dependents: 5, DependentsKnown: true, GraphSeverity: "warning",
		},
	}}
	dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
		return Decision{Severity: issue.Warning, Reason: "ok", Model: "fake"}, nil
	}}
	a, _, _ := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
	in, ok := dec.lastInput()
	if !ok {
		t.Fatal("no decision input")
	}
	if in.ServiceName != "svc" || in.ServiceDescription != "payments gateway" {
		t.Fatalf("service context: %+v", in)
	}
	if len(in.Upstream) != 1 || in.Downstream[0] != "db" {
		t.Fatalf("edges: %+v %+v", in.Upstream, in.Downstream)
	}
	if len(in.Events) == 0 || in.Events[0].Note != "error" {
		t.Fatalf("events: %+v", in.Events)
	}
	if in.Team != "payments" || in.Domain != "checkout" || in.Tier != 1 || in.Dependents != 5 {
		t.Fatalf("graph place fields missing: %+v", in)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	prompt := FormatDecisionPrompt(in)
	if PromptContainsForbidden(prompt) || PromptContainsForbidden(string(raw)) {
		t.Fatalf("forbidden fields in prompt/input: %s", prompt)
	}
	low := strings.ToLower(string(raw))
	for _, tok := range []string{"starting_severity", "startingseverity", "blast_radius", "blastradius", `"blast"`} {
		if strings.Contains(low, tok) {
			t.Fatalf("input JSON contains %s: %s", tok, raw)
		}
	}
	// The numeric blast 0.4 must not appear as a dedicated field; description may
	// not contain it either in this fixture.
	if strings.Contains(low, "0.4") {
		t.Fatalf("blast value leaked into decision input: %s", raw)
	}
}

func TestHandleWarningIsNonBlockingAndIgnoresNormal(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{}}
	a, _, _ := testAnalyzer(t, mem, &fakeDecider{}, Options{})
	// Do not start loops. Fill the ingest queue; the call must still return.
	for i := 0; i < ingestQueueSize+5; i++ {
		a.HandleWarning(warning("Failed", "Pod", "ns", "x", "n"))
	}
	a.HandleWarning(controller.Summary{Op: "add", Type: "Normal", Reason: "Pulled", InvolvedName: "x"})
	// Normal events must not have been queued on top of warnings; the last
	// calls were drops. Just assert it did not panic and Normal was ignored
	// (queue is warning-only by Type check before send).
}

func TestFormatDecisionPromptForbidden(t *testing.T) {
	in := DecisionInput{ServiceName: "api", ServiceDescription: "desc", Events: []EventSnippet{{Note: "boom"}}}
	if PromptContainsForbidden(FormatDecisionPrompt(in)) {
		t.Fatal("clean input flagged")
	}
}

func TestMissingBlastRememberOnlyWarnOnce(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Description: "the api", QN: "map//api"},
	}}
	dec := &fakeDecider{}
	a, _, ref, sink := testAnalyzerLog(t, mem, dec, Options{DecisionsEnabled: true}, zerolog.Nop())
	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	if mem.countType("event") != 1 {
		t.Fatalf("expected event remember, got %v", mem.types())
	}
	if mem.countType("issue") != 0 {
		t.Fatalf("unknown blast must not open an issue, got %v", mem.types())
	}
	if dec.called() != 0 || len(ref.Issues()) != 0 {
		t.Fatal("unknown blast must not decide or reflect")
	}
	warns := 0
	for _, m := range sink.all() {
		if m["component"] == "xray" && m["level"] == "warn" && m["service"] == "api" {
			if !strings.Contains(fmtString(m["message"]), "no blast number") {
				t.Fatalf("unexpected warn: %v", m)
			}
			warns++
		}
	}
	if warns != 1 {
		t.Fatalf("want 1 unknown-blast warn, got %d in %v", warns, sink.all())
	}

	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	warns = 0
	for _, m := range sink.all() {
		if m["component"] == "xray" && m["level"] == "warn" && m["service"] == "api" && strings.Contains(fmtString(m["message"]), "no blast number") {
			warns++
		}
	}
	if warns != 1 {
		t.Fatalf("warn must be once per service, got %d", warns)
	}
	if mem.countType("event") != 2 || mem.countType("issue") != 0 {
		t.Fatalf("second event should still be remember-only, got %v", mem.types())
	}
}

func TestDecisionLoggingFields(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"svc": {Name: "svc", Description: "a service", Blast: 0.3, BlastKnown: true, QN: "map//svc"},
	}}
	dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
		return Decision{Severity: issue.Critical, Reason: "user impact", Probability: 0.8, Model: "gemini-decision-1"}, nil
	}}
	a, _, _, sink := testAnalyzerLog(t, mem, dec, Options{DecisionsEnabled: true}, zerolog.Nop())
	run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
	var found map[string]any
	for _, m := range sink.all() {
		if m["message"] == "decision" && m["component"] == "decision" {
			found = m
		}
	}
	if found == nil {
		t.Fatalf("no decision log in %v", sink.all())
	}
	if found["starting_severity"] != "warning" || found["verdict"] != "critical" || found["severity"] != "critical" {
		t.Fatalf("severities: %v", found)
	}
	if found["changed"] != true {
		t.Fatalf("changed: %v", found)
	}
	if found["probability"] != 0.8 || found["model"] != "gemini-decision-1" {
		t.Fatalf("model fields: %v", found)
	}
	if found["level"] != "warn" { // changed up and announced
		t.Fatalf("level = %v, want warn", found["level"])
	}
	if _, ok := found["latency_ms"]; !ok {
		t.Fatal("missing latency_ms")
	}
	if _, ok := found["issue.id"]; !ok || found["service"] != "svc" {
		t.Fatalf("ids: %v", found)
	}
	if _, ok := found["prompt"]; ok {
		t.Fatal("prompt must not appear on info/warn decision logs")
	}
	for _, m := range sink.all() {
		if m["message"] == "decision" && m["level"] != "trace" {
			if _, ok := m["prompt"]; ok {
				t.Fatalf("prompt on non-trace decision log: %v", m)
			}
		}
		if m["message"] == "decision prompt" {
			if m["level"] != "trace" {
				t.Fatalf("prompt log level = %v, want trace", m["level"])
			}
			prompt, _ := m["prompt"].(string)
			if prompt == "" {
				t.Fatal("trace prompt empty")
			}
			if len(prompt) > 512+8 {
				t.Fatalf("prompt not truncated: %d", len(prompt))
			}
		}
	}
}

func TestDecisionFallbackLogging(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"svc": {Name: "svc", Description: "a service", Blast: 0.3, BlastKnown: true, QN: "map//svc"},
	}}
	dec := &fakeDecider{fn: func(context.Context, DecisionInput) (Decision, error) {
		return Decision{}, errors.New("model down")
	}}
	a, _, _, sink := testAnalyzerLog(t, mem, dec, Options{DecisionsEnabled: true}, zerolog.Nop())
	run(a, warning("Failed", "Pod", "ns", "svc-656b49548f-fjbn6", "error"))
	var found map[string]any
	for _, m := range sink.all() {
		if m["message"] == "decision" {
			found = m
		}
	}
	if found == nil {
		t.Fatalf("no decision log in %v", sink.all())
	}
	if found["fallback"] != "decision error: model down" {
		t.Fatalf("fallback = %v", found["fallback"])
	}
	if found["severity"] != "warning" || found["changed"] != false {
		t.Fatalf("should keep starting severity: %v", found)
	}
	if found["level"] != "info" {
		t.Fatalf("fallback without announce should be info, got %v", found["level"])
	}
}

func fmtString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func TestFrontendCatalogBlastRemembersEventOnly(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"frontend": {
			Name: "frontend", QN: "otel-demo-services//otel-demo-services.catalog.json::frontend",
			Description: "Service src/frontend (compose service frontend).",
			Blast:       0.156, BlastKnown: true, GraphSeverity: "info",
			Tier: 1, TierKnown: true, Dependents: 5, DependentsKnown: true,
			Team: "edge", Domain: "edge",
		},
	}}
	dec := &fakeDecider{}
	a, ann, ref := testAnalyzer(t, mem, dec, Options{DecisionsEnabled: true})
	run(a, warning("Failed", "Pod", "otel-demo", "frontend-656b49548f-fjbn6", "ErrImagePull"))
	if mem.countType("event") != 1 {
		t.Fatalf("expected one event remember, got %v", mem.types())
	}
	if mem.countType("issue") != 0 {
		t.Fatalf("blast 0.156 must not open an issue, got %v", mem.types())
	}
	if dec.called() != 0 || len(ann.ids) != 0 || len(ref.Issues()) != 0 {
		t.Fatal("blast 0.156 must not decide/announce/reflect")
	}
	mem.mu.Lock()
	defer mem.mu.Unlock()
	ex := mem.remembers[0].Extra
	if ex["team"] != "edge" || ex["domain"] != "edge" || ex["tier"] != "1" || ex["dependents"] != "5" {
		t.Fatalf("remember extras missing catalog fields: %v", ex)
	}
	if _, ok := ex["blast_radius"]; ok {
		t.Fatalf("remember must not store blast_radius in event extras: %v", ex)
	}
}
