package durable

import (
	"context"
	"fmt"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
)

type rcaArgs struct {
	Subject   string `json:"subject" jsonschema:"what is broken, in one sentence"`
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace of the broken object"`
	Object    string `json:"object,omitempty" jsonschema:"Kind/name of the broken object, when known"`
	Watch     bool   `json:"watch,omitempty" jsonschema:"keep checking after the report until the problem is gone"`
}

type idArgs struct {
	ID string `json:"id" jsonschema:"workflow id of an investigation or watch"`
}

type watchArgs struct {
	ID           string `json:"id" jsonschema:"workflow id of the watch"`
	Stop         bool   `json:"stop,omitempty" jsonschema:"end the watch"`
	EveryMinutes int    `json:"every_minutes,omitempty" jsonschema:"minutes between checks"`
}

type noArgs struct{}

type scheduleStatusArgs struct {
	Delay     string `json:"delay,omitempty" jsonschema:"duration to wait before posting cluster status, e.g. '5m', '30s', '1h' (default '5m')"`
	Reason    string `json:"reason,omitempty" jsonschema:"optional reason or context for the scheduled status report"`
	Namespace string `json:"namespace,omitempty" jsonschema:"optional Kubernetes namespace filter (empty = whole cluster)"`
}

type rescheduleStatusArgs struct {
	ID    string `json:"id" jsonschema:"workflow id of the status-in workflow (e.g. status-in-1211-185000)"`
	Delay string `json:"delay" jsonschema:"new delay from now, e.g. '0s' to trigger immediately, '2m', or '10m'"`
}

type kafkaSREStartArgs struct {
	Subject        string            `json:"subject" jsonschema:"summary of the Kafka/Strimzi SRE incident or remediation"`
	Namespace      string            `json:"namespace,omitempty" jsonschema:"Kubernetes namespace (default 'default')"`
	Object         string            `json:"object" jsonschema:"target Kubernetes object as Kind/name (e.g. Deployment/kafka-connect-orders)"`
	Application    string            `json:"application,omitempty" jsonschema:"optional app.k8s.io Application (e.g. Application/kafka-connect-orders)"`
	Container      string            `json:"container,omitempty" jsonschema:"container name to remediate"`
	TargetImage    string            `json:"target_image,omitempty" jsonschema:"target container image for write remediation"`
	ActionClass    string            `json:"action_class,omitempty" jsonschema:"ksre:action-class: read, write, or destructive"`
	AuthorityLevel string            `json:"authority_level,omitempty" jsonschema:"ksre:authority-level: observe, propose, or act-with-approval"`
	KafkaConfig    map[string]string `json:"kafka_config,omitempty" jsonschema:"optional Kafka/Strimzi config parameters to verify against safety invariants"`
}

type kafkaSREDecideArgs struct {
	ID       string `json:"id" jsonschema:"workflow id of the kafka-sre workflow"`
	Approved bool   `json:"approved" jsonschema:"true to approve and apply the remediation, false to reject"`
	Actor    string `json:"actor,omitempty" jsonschema:"name of the approving/rejecting operator"`
	Comment  string `json:"comment,omitempty" jsonschema:"reason or audit note for the decision"`
}

// The on-demand tools, for the chat, voice and MCP clients.
const (
	toolStartRCA         = "start_rca"
	toolGetRun           = "get_investigation"
	toolWatch            = "control_watch"
	toolReasonNow        = "run_reasoning"
	toolScheduleStatus   = "schedule_status"
	toolGetStatusSched   = "get_status_schedule"
	toolRescheduleStatus = "reschedule_status"
	toolCancelStatus     = "cancel_status"
	toolStartKafkaSRE    = "start_kafka_sre"
	toolGetKafkaSRE      = "get_kafka_sre"
	toolDecideKafkaSRE   = "decide_kafka_sre"
)

// leaderTools adds the leader's tools to another runner's.
type leaderTools struct {
	l    *Leader
	next mcpserver.ToolRunner
}

// Tools returns next with the leader's tools added; next may be nil.
func (l *Leader) Tools(next mcpserver.ToolRunner) mcpserver.ToolRunner { return leaderTools{l, next} }

func schema[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	return s
}

// Specs implements mcpserver.ToolRunner.
func (r leaderTools) Specs() []mcpserver.ToolSpec {
	var out []mcpserver.ToolSpec
	if r.next != nil {
		out = r.next.Specs()
	}
	return append(out,
		mcpserver.ToolSpec{Name: toolStartRCA, Description: "Start a root cause analysis by a spot. Returns its id and first hypothesis; the full report comes later.", InputSchema: schema[rcaArgs]()},
		mcpserver.ToolSpec{Name: toolGetRun, Description: "Where an investigation or watch is: state, hypothesis, report, checks.", InputSchema: schema[idArgs]()},
		mcpserver.ToolSpec{Name: toolWatch, Description: "Stop a watch or change how often it checks.", InputSchema: schema[watchArgs]()},
		mcpserver.ToolSpec{Name: toolReasonNow, Description: "Run the routine reasoning pass now.", InputSchema: schema[noArgs]()},
		mcpserver.ToolSpec{Name: toolScheduleStatus, Description: "Schedule a durable Temporal cluster status digest after a delay (default '5m'). Use when the user asks for status in N minutes/seconds.", InputSchema: schema[scheduleStatusArgs]()},
		mcpserver.ToolSpec{Name: toolGetStatusSched, Description: "Query the live countdown, due_at, and digest of a scheduled status-in Temporal workflow.", InputSchema: schema[idArgs]()},
		mcpserver.ToolSpec{Name: toolRescheduleStatus, Description: "Reschedule a waiting status-in Temporal workflow via Updatable Timer (extend, shorten, or '0s' to fire immediately).", InputSchema: schema[rescheduleStatusArgs]()},
		mcpserver.ToolSpec{Name: toolCancelStatus, Description: "Cancel a pending status-in Temporal workflow before it fires.", InputSchema: schema[idArgs]()},
		mcpserver.ToolSpec{Name: toolStartKafkaSRE, Description: "Start a multi-pattern Kafka SRE remediation workflow (parallel evidence, ksre ontology safety gate, HITL approval, Saga rollback, health polling).", InputSchema: schema[kafkaSREStartArgs]()},
		mcpserver.ToolSpec{Name: toolGetKafkaSRE, Description: "Query the live phase, safety verdict, proposal, poll count, and Saga rollback status of a kafka-sre workflow.", InputSchema: schema[idArgs]()},
		mcpserver.ToolSpec{Name: toolDecideKafkaSRE, Description: "Approve or reject a kafka-sre workflow awaiting human-in-the-loop approval.", InputSchema: schema[kafkaSREDecideArgs]()},
	)
}

// Call implements mcpserver.ToolRunner.
func (r leaderTools) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	str := func(k string) string { s, _ := args[k].(string); return s }
	flag := func(k string) bool { b, _ := args[k].(bool); return b }
	switch name {
	case toolStartRCA:
		id, err := r.l.StartRCA(ctx, RCARequest{Subject: str("subject"), Namespace: str("namespace"), Object: str("object"), Watch: flag("watch")})
		if err != nil {
			return nil, err
		}
		wctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		out := map[string]any{"id": id}
		if h, err := r.l.Hypothesis(wctx, id); err != nil {
			out["pending"] = err.Error()
		} else {
			out["hypothesis"] = h
		}
		return out, nil
	case toolGetRun:
		st, err := r.l.Status(ctx, str("id"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"state": st.State, "agent": st.Agent, "hypothesis": st.Hypothesis, "report": st.Report, "watch": st.Watch, "checks": st.Checks}, nil
	case toolWatch:
		minutes, _ := args["every_minutes"].(float64)
		if err := r.l.ControlWatch(ctx, str("id"), WatchControl{Stop: flag("stop"), Every: time.Duration(minutes) * time.Minute}); err != nil {
			return nil, err
		}
		return map[string]any{"state": "sent"}, nil
	case toolReasonNow:
		if err := r.l.Reason(ctx); err != nil {
			return nil, err
		}
		return map[string]any{"state": "triggered"}, nil
	case toolScheduleStatus:
		id, st, err := r.l.StartStatusIn(ctx, StatusInRequest{
			DelayText: str("delay"),
			Reason:    str("reason"),
			Namespace: str("namespace"),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "state": st.State, "due_at": st.DueAt, "remaining": st.Remaining}, nil
	case toolGetStatusSched:
		st, err := r.l.QueryStatusIn(ctx, str("id"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"state": st.State, "due_at": st.DueAt, "remaining": st.Remaining, "reschedule_count": st.RescheduleCount, "cancelled": st.Cancelled, "digest": st.Digest}, nil
	case toolRescheduleStatus:
		st, err := r.l.RescheduleStatusIn(ctx, str("id"), RescheduleRequest{DelayText: str("delay")})
		if err != nil {
			return nil, err
		}
		return map[string]any{"state": st.State, "due_at": st.DueAt, "remaining": st.Remaining, "reschedule_count": st.RescheduleCount}, nil
	case toolCancelStatus:
		if err := r.l.CancelStatusIn(ctx, str("id")); err != nil {
			return nil, err
		}
		return map[string]any{"state": "cancelled"}, nil
	case toolStartKafkaSRE:
		kcfg := map[string]string{}
		if raw, ok := args["kafka_config"].(map[string]any); ok {
			for k, v := range raw {
				kcfg[k] = fmt.Sprint(v)
			}
		}
		id, err := r.l.StartKafkaSRE(ctx, KafkaSRERequest{
			Subject:        str("subject"),
			Namespace:      str("namespace"),
			Object:         str("object"),
			Application:    str("application"),
			Container:      str("container"),
			TargetImage:    str("target_image"),
			ActionClass:    str("action_class"),
			AuthorityLevel: str("authority_level"),
			KafkaConfig:    kcfg,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "state": "started"}, nil
	case toolGetKafkaSRE:
		st, err := r.l.QueryKafkaSRE(ctx, str("id"))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"phase":             st.Phase,
			"object":            st.Object,
			"workload_status":   st.WorkloadStatus,
			"safety_verdict":    st.SafetyVerdict,
			"proposal":          st.Proposal,
			"decision":          st.Decision,
			"poll_attempts":     st.PollAttempts,
			"rolled_back":       st.RolledBack,
			"compensations_run": st.CompensationsRun,
			"report":            st.Report,
		}, nil
	case toolDecideKafkaSRE:
		st, err := r.l.DecideKafkaSRE(ctx, str("id"), KafkaSREDecision{
			Approved: flag("approved"),
			Actor:    str("actor"),
			Comment:  str("comment"),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"phase": st.Phase, "decision": st.Decision}, nil
	}
	if r.next == nil {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	return r.next.Call(ctx, name, args)
}
