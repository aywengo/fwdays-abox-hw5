// Package reflection is the reflection loop. For each workspace it reviews
// the current state, open issues, memory and predictions with an LLM that can
// call the agent's internal tools, and decides what the platform should
// remember. Each pass produces a health summary (required), at most three
// memory adds/replaces, optional team messages (quiet by default) and a risk
// assessment for predicted problems. Issue actions and temporary event rules
// are optional and off by default.
package reflection

import (
	"context"
	"time"

	"github.com/triageagent-dev/alwayson/internal/llm"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// HardMaxMemoryWrites is the absolute cap on memory adds/replaces per pass,
// enforced in code regardless of flags or what the model returns.
const HardMaxMemoryWrites = 3

// LLM types are shared with the UI chat (internal/llm).
type (
	LLM         = llm.LLM
	LLMRequest  = llm.Request
	ToolDecl    = llm.ToolDecl
	Turn        = llm.Turn
	ToolCall    = llm.ToolCall
	ToolResult  = llm.ToolResult
	LLMResponse = llm.Response
	GeminiLLM   = llm.Gemini
)

// Memory is the x-ray surface the loop needs. *xray.Client implements it.
// Remember is the lookup-before-save dedup path; the loop never calls forget
// directly (a superseded note is forgotten by Remember only after the new
// note is saved) and never calls update_code_graph.
type Memory interface {
	Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error
	Recall(ctx context.Context, query string, limit int) ([]xray.Note, error)
	SearchMemory(ctx context.Context, query, attr string, limit int) ([]xray.Note, error)
	GetMemoryNote(ctx context.Context, qn string) (*xray.Note, error)
}

// Tools are the agent's in-process tools (the functions behind the MCP
// tools get_issues, get_events, get_services, get_health, get_dependencies and get_usage).
// *mcpserver.Internal implements it.
type Tools interface {
	Specs() []mcpserver.ToolSpec
	Call(ctx context.Context, name string, args map[string]any) (map[string]any, error)
}

// Prediction is a predicted problem. A prediction alone never confirms an
// issue.
type Prediction struct {
	ID         string    `json:"id"`
	Workspace  string    `json:"workspace,omitempty"`
	Service    string    `json:"service,omitempty"`
	Problem    string    `json:"problem"`
	Likelihood float64   `json:"likelihood,omitempty"`
	Horizon    string    `json:"horizon,omitempty"`
	Source     string    `json:"source,omitempty"`
	At         time.Time `json:"at,omitempty"`
}

// PredictionSource supplies predictions for a workspace. The agent has no
// predictor of its own; MemoryPredictions reads prediction notes other flows
// wrote to x-ray, and NoPredictions returns none.
type PredictionSource interface {
	Predictions(ctx context.Context, workspace string) ([]Prediction, error)
}

// NoPredictions is the empty PredictionSource.
type NoPredictions struct{}

// Predictions implements PredictionSource.
func (NoPredictions) Predictions(context.Context, string) ([]Prediction, error) { return nil, nil }

// PassOutput is the structured result of one pass (the submit_reflection
// arguments).
type PassOutput struct {
	HealthSummary string        `json:"health_summary" jsonschema:"required: one or two sentences on the workspace's current health"`
	Memory        []MemoryOp    `json:"memory,omitempty" jsonschema:"memory updates: at most 3 add/replace per pass; expire or reject old or wrong items; never raw alerts or temporary noise"`
	Messages      []MessageOut  `json:"messages,omitempty" jsonschema:"team messages only for something new and worth people's attention; group changes with the same cause; usually empty"`
	Risks         []RiskOut     `json:"risks,omitempty" jsonschema:"risk assessment for predicted problems: likely business impact; a prediction alone does not confirm an issue"`
	IssueActions  []IssueAction `json:"issue_actions,omitempty" jsonschema:"optional issue actions (open, close, merge, update); ignored unless enabled"`
	Rules         []RuleOut     `json:"rules,omitempty" jsonschema:"optional temporary rules limiting how matching events are handled; ignored unless enabled"`
}

// MemoryOp is one memory update.
type MemoryOp struct {
	Op        string `json:"op" jsonschema:"add, replace, expire, or reject"`
	Key       string `json:"key,omitempty" jsonschema:"stable short slug for the item, for example ingress-oom-after-deploy; required for add and replace"`
	Target    string `json:"target,omitempty" jsonschema:"key of the existing item to replace, expire, or reject"`
	Kind      string `json:"kind,omitempty" jsonschema:"fact, pattern, theory, or question"`
	Statement string `json:"statement,omitempty" jsonschema:"the lasting fact, recurring pattern, theory, or open question"`
	Evidence  string `json:"evidence,omitempty" jsonschema:"short evidence (issue ids, counts, time range)"`
	Reason    string `json:"reason,omitempty" jsonschema:"why an item is replaced, expired, or rejected"`
	Check     *Check `json:"check,omitempty" jsonschema:"optional check against live data; the item is verified only if the check passes"`
}

// Check is a claim check evaluated against the agent's internal state.
type Check struct {
	Source   string `json:"source" jsonschema:"issues, events, or services"`
	ArgsJSON string `json:"args_json,omitempty" jsonschema:"JSON object of filter arguments for get_issues, get_events, or get_services, for example {\"service\":\"api\",\"status\":\"open\"}"`
	Expect   string `json:"expect" jsonschema:"exists, absent, count_gte, or count_lte"`
	Value    int    `json:"value,omitempty" jsonschema:"threshold for count_gte or count_lte"`
}

// MessageOut is one proposed team message.
type MessageOut struct {
	Title    string   `json:"title"`
	Body     string   `json:"body,omitempty"`
	Cause    string   `json:"cause,omitempty" jsonschema:"shared cause; messages with the same cause are combined"`
	Severity string   `json:"severity,omitempty" jsonschema:"info, warning, or critical"`
	IssueIDs []string `json:"issue_ids,omitempty"`
}

// RiskOut is the assessment of one predicted problem.
type RiskOut struct {
	Prediction       string  `json:"prediction" jsonschema:"prediction id or short description"`
	Service          string  `json:"service,omitempty"`
	Impact           string  `json:"impact" jsonschema:"likely business impact: none, low, medium, high, or critical"`
	BusinessImpact   string  `json:"business_impact,omitempty" jsonschema:"one sentence on who or what is affected"`
	Likelihood       float64 `json:"likelihood,omitempty" jsonschema:"0-1"`
	ConfirmedByIssue string  `json:"confirmed_by_issue,omitempty" jsonschema:"id of an open issue in this workspace that confirms the problem, if any"`
}

// IssueAction is an optional issue action.
type IssueAction struct {
	Op            string `json:"op" jsonschema:"open, close, merge, or update"`
	IssueID       string `json:"issue_id,omitempty"`
	TargetIssueID string `json:"target_issue_id,omitempty" jsonschema:"merge target"`
	Service       string `json:"service,omitempty" jsonschema:"service for open"`
	Severity      string `json:"severity,omitempty" jsonschema:"info, warning, or critical for open and update"`
	Reason        string `json:"reason" jsonschema:"required justification"`
}

// RuleOut is an optional temporary rule.
type RuleOut struct {
	Action          string `json:"action" jsonschema:"suppress (skip ingest) or downgrade (remember only, never an issue)"`
	Reason          string `json:"reason" jsonschema:"required justification"`
	TTL             string `json:"ttl,omitempty" jsonschema:"duration like 30m or 2h; capped by the agent"`
	MatchReason     string `json:"match_reason,omitempty"`
	MatchNamespace  string `json:"match_namespace,omitempty"`
	MatchKind       string `json:"match_kind,omitempty"`
	MatchNamePrefix string `json:"match_name_prefix,omitempty"`
	MatchService    string `json:"match_service,omitempty"`
	MatchMessage    string `json:"match_message_contains,omitempty"`
}

// Risk is a validated risk assessment stored on the health record.
type Risk struct {
	Prediction     string  `json:"prediction"`
	Service        string  `json:"service,omitempty"`
	Impact         string  `json:"impact"`
	BusinessImpact string  `json:"business_impact,omitempty"`
	Likelihood     float64 `json:"likelihood,omitempty"`
	Confirmed      bool    `json:"confirmed"`
	ConfirmedBy    string  `json:"confirmed_by,omitempty"`
}
