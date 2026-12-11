package durable

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// Names for the KafkaSRERemediationWorkflow multi-pattern Temporal workflow.
const (
	KindKafkaSRE          = "kafka-sre"
	UpdateKafkaDecision   = "decide"
	SignalKafkaDecision   = "decide"
	ErrTypeKSREBlocked    = "KSREOntologyBlocked"
	defaultApprovalWait   = 15 * time.Minute
	defaultPollInterval   = 5 * time.Second
	defaultPollMaxAttempt = 12
)

// KafkaSRERequest describes a Kafka/Strimzi SRE investigation and gated remediation.
type KafkaSRERequest struct {
	Subject         string            `json:"subject"`
	Namespace       string            `json:"namespace,omitempty"`
	Object          string            `json:"object"`                      // e.g. "Deployment/kafka-connect-orders"
	Application     string            `json:"application,omitempty"`       // e.g. "Application/kafka-connect-orders"
	Container       string            `json:"container,omitempty"`         // container name to patch
	TargetImage     string            `json:"target_image,omitempty"`      // proposed container image
	ActionClass     string            `json:"action_class,omitempty"`      // ksre:action-class: read | write | destructive
	AuthorityLevel  string            `json:"authority_level,omitempty"`   // ksre:authority-level: observe | propose | act-with-approval
	KafkaConfig     map[string]string `json:"kafka_config,omitempty"`      // optional Kafka/Strimzi config invariants to verify
	ApprovalTimeout time.Duration     `json:"approval_timeout,omitempty"`  // default 15m
	PollInterval    time.Duration     `json:"poll_interval,omitempty"`     // default 5s
	PollAttempts    int               `json:"poll_attempts,omitempty"`     // default 12
}

// KafkaSREDecision is the operator's approval or rejection payload.
type KafkaSREDecision struct {
	Approved bool   `json:"approved"`
	Actor    string `json:"actor,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// KafkaSafetyVerdict is returned by the deterministic ksre ontology/invariant gate.
type KafkaSafetyVerdict struct {
	Verdict        string   `json:"verdict"` // allow | block
	ActionClass    string   `json:"action_class"`
	AuthorityLevel string   `json:"authority_level"`
	Violations     []string `json:"violations,omitempty"`
	Summary        string   `json:"summary"`
}

// WorkloadSnapshot captures pre-change workload state for Saga rollback.
type WorkloadSnapshot struct {
	Namespace        string `json:"namespace"`
	Object           string `json:"object"`
	Container        string `json:"container"`
	PreviousImage    string `json:"previous_image"`
	PreviousAnnotVal string `json:"previous_annotation,omitempty"`
}

// KafkaSREStatus is returned by Query("status").
type KafkaSREStatus struct {
	Phase            string              `json:"phase"`
	Subject          string              `json:"subject"`
	Namespace        string              `json:"namespace"`
	Object           string              `json:"object"`
	WorkloadStatus   string              `json:"workload_status,omitempty"`
	EventsAndLogs    string              `json:"events_and_logs,omitempty"`
	Runbooks         []string            `json:"runbooks,omitempty"`
	SafetyVerdict    *KafkaSafetyVerdict `json:"safety_verdict,omitempty"`
	Proposal         string              `json:"proposal,omitempty"`
	Decision         *KafkaSREDecision   `json:"decision,omitempty"`
	Snapshot         *WorkloadSnapshot   `json:"snapshot,omitempty"`
	AppliedImage     string              `json:"applied_image,omitempty"`
	PollAttempts     int                 `json:"poll_attempts,omitempty"`
	LastHealth       Health              `json:"last_health,omitempty"`
	RolledBack       bool                `json:"rolled_back,omitempty"`
	CompensationsRun []string            `json:"compensations_run,omitempty"`
	Report           string              `json:"report,omitempty"`
	Error            string              `json:"error,omitempty"`
}

// KafkaSREReport is the final workflow return value.
type KafkaSREReport struct {
	Phase            string   `json:"phase"`
	Verdict          string   `json:"verdict"`
	Approved         bool     `json:"approved,omitempty"`
	Recovered        bool     `json:"recovered,omitempty"`
	RolledBack       bool     `json:"rolled_back,omitempty"`
	CompensationsRun []string `json:"compensations_run,omitempty"`
	PollAttempts     int      `json:"poll_attempts,omitempty"`
	Summary          string   `json:"summary"`
}

// EvaluateKafkaSafetyInvariants is the deterministic ksre ontology and Kafka/Strimzi
// config-invariant verifier. It mirrors kafka-sre-ontology + kafka-sre-verifier-mcp:
//   - ksre:action-class (read | write | destructive)
//   - ksre:authority-level (observe | propose | act-with-approval)
//   - Kafka config invariants (min.insync.replicas <= replication.factor,
//     unclean.leader.election.enable != true, safe topic replication).
func EvaluateKafkaSafetyInvariants(req KafkaSRERequest) KafkaSafetyVerdict {
	actionClass := strings.ToLower(strings.TrimSpace(req.ActionClass))
	if actionClass == "" {
		actionClass = "write"
	}
	authority := strings.ToLower(strings.TrimSpace(req.AuthorityLevel))
	if authority == "" {
		authority = "act-with-approval"
	}

	var violations []string
	switch actionClass {
	case "read", "write":
	case "destructive":
		violations = append(violations, "ksre:action-class/destructive is blocked by deterministic safety policy (manual break-glass required)")
	default:
		violations = append(violations, fmt.Sprintf("unknown ksre:action-class %q (want read, write, or destructive)", actionClass))
	}

	switch authority {
	case "observe":
		if actionClass != "read" {
			violations = append(violations, fmt.Sprintf("ksre:authority-level/observe forbids ksre:action-class/%s mutations", actionClass))
		}
	case "propose", "act-with-approval":
	default:
		violations = append(violations, fmt.Sprintf("unknown ksre:authority-level %q (want observe, propose, or act-with-approval)", authority))
	}

	// Kafka / Strimzi config invariant checks.
	cfg := map[string]string{}
	for k, v := range req.KafkaConfig {
		cfg[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	if unclean, ok := cfg["unclean.leader.election.enable"]; ok && strings.EqualFold(unclean, "true") {
		violations = append(violations, "invariant violation: unclean.leader.election.enable=true risks committed data loss (ksre:verification-verdict/block)")
	}
	minISRStr, hasMinISR := cfg["min.insync.replicas"]
	rfStr, hasRF := cfg["replication.factor"]
	if !hasRF {
		rfStr, hasRF = cfg["default.replication.factor"]
	}
	if hasMinISR {
		minISR, err := strconv.Atoi(minISRStr)
		if err != nil || minISR < 1 {
			violations = append(violations, fmt.Sprintf("invariant violation: min.insync.replicas=%q must be integer >= 1", minISRStr))
		} else if hasRF {
			rf, err := strconv.Atoi(rfStr)
			if err != nil || rf < 1 {
				violations = append(violations, fmt.Sprintf("invariant violation: replication.factor=%q must be integer >= 1", rfStr))
			} else if minISR > rf {
				violations = append(violations, fmt.Sprintf("invariant violation: min.insync.replicas (%d) > replication.factor (%d) guarantees producer writes stall with NotEnoughReplicasException (ksre:verification-verdict/block)", minISR, rf))
			}
		}
	}
	if autoCreate, ok := cfg["auto.create.topics.enable"]; ok && strings.EqualFold(autoCreate, "true") {
		if hasRF {
			if rf, err := strconv.Atoi(rfStr); err == nil && rf < 2 {
				violations = append(violations, fmt.Sprintf("invariant violation: auto.create.topics.enable=true with replication.factor=%d risks single-replica silent data loss", rf))
			}
		}
	}

	if len(violations) > 0 {
		return KafkaSafetyVerdict{
			Verdict:        "block",
			ActionClass:    actionClass,
			AuthorityLevel: authority,
			Violations:     violations,
			Summary:        "ksre:verification-verdict/block — " + strings.Join(violations, "; "),
		}
	}
	return KafkaSafetyVerdict{
		Verdict:        "allow",
		ActionClass:    actionClass,
		AuthorityLevel: authority,
		Summary:        fmt.Sprintf("ksre:verification-verdict/allow (action=%s, authority=%s)", actionClass, authority),
	}
}

// KafkaSRERemediationWorkflow composes 5 Temporal patterns for Kafka/Strimzi SRE:
//   - Pattern #02 Parallel Execution: concurrently gather workload status, K8s events/logs, and x-ray runbooks
//   - Pattern #19 Non-Retryable Errors: deterministic ksre ontology & Kafka config-invariant safety gate (Attempt 1 block, 0 retries)
//   - Pattern #14 Human-in-the-Loop Approval: Matrix proposal + Query("status") + Update/Signal("decide") with timeout escalation
//   - Pattern #15 Saga Pattern: pre-change snapshot + reverse-order LIFO compensation rollback on apply or post-change health failure
//   - Pattern #10 Polling External Services: poll ObjectChecker (Deployment + Application) until recovered, then post report + Knowledge note
func KafkaSRERemediationWorkflow(ctx workflow.Context, req KafkaSRERequest) (KafkaSREReport, error) {
	if strings.TrimSpace(req.Namespace) == "" {
		req.Namespace = "default"
	}
	if strings.TrimSpace(req.ActionClass) == "" {
		req.ActionClass = "write"
	}
	if strings.TrimSpace(req.AuthorityLevel) == "" {
		req.AuthorityLevel = "act-with-approval"
	}
	if req.ApprovalTimeout <= 0 {
		req.ApprovalTimeout = defaultApprovalWait
	}
	if req.PollInterval <= 0 {
		req.PollInterval = defaultPollInterval
	}
	if req.PollAttempts <= 0 {
		req.PollAttempts = defaultPollMaxAttempt
	}

	wfID := workflow.GetInfo(ctx).WorkflowExecution.ID
	st := KafkaSREStatus{
		Phase:     "gathering_evidence",
		Subject:   req.Subject,
		Namespace: req.Namespace,
		Object:    req.Object,
	}

	awaitingApproval := false
	var decision *KafkaSREDecision

	if err := workflow.SetQueryHandler(ctx, QueryStatus, func() (KafkaSREStatus, error) {
		return st, nil
	}); err != nil {
		return KafkaSREReport{}, err
	}

	// Support Pattern #14 approval via both Update("decide") (request-response with validation)
	// and Signal("decide") (fire-and-forget CLI/Matrix convenience).
	if err := workflow.SetUpdateHandlerWithOptions(
		ctx,
		UpdateKafkaDecision,
		func(_ workflow.Context, d KafkaSREDecision) (KafkaSREStatus, error) {
			cp := d
			if strings.TrimSpace(cp.Actor) == "" {
				cp.Actor = "operator"
			}
			decision = &cp
			st.Decision = &cp
			awaitingApproval = false
			return st, nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(_ workflow.Context, _ KafkaSREDecision) error {
				if !awaitingApproval {
					return fmt.Errorf("workflow %s is not awaiting approval (phase=%s)", wfID, st.Phase)
				}
				return nil
			},
		},
	); err != nil {
		return KafkaSREReport{}, err
	}

	// -----------------------------------------------------------------------
	// Stage 1 — Pattern #02: Parallel Execution (gather 3 evidence sources)
	// -----------------------------------------------------------------------
	evCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           LeaderQueue,
		StartToCloseTimeout: 45 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2,
			MaximumAttempts:    3,
		},
	})
	fStatus := workflow.ExecuteActivity(evCtx, leaderActs.FetchKafkaWorkloadStatus, req.Namespace, req.Object, req.Application)
	fEvents := workflow.ExecuteActivity(evCtx, leaderActs.FetchKafkaEventsLogs, req.Namespace, req.Object)
	fRunbooks := workflow.ExecuteActivity(evCtx, leaderActs.RecallKafkaRunbooks, req.Subject+" "+req.Object)

	var workloadStatus, eventsLogs string
	var runbooks []string
	if err := fStatus.Get(ctx, &workloadStatus); err != nil {
		workloadStatus = "status unavailable: " + errText(err)
	}
	if err := fEvents.Get(ctx, &eventsLogs); err != nil {
		eventsLogs = "events/logs unavailable: " + errText(err)
	}
	if err := fRunbooks.Get(ctx, &runbooks); err != nil {
		runbooks = []string{"runbook recall unavailable: " + errText(err)}
	}
	st.WorkloadStatus = workloadStatus
	st.EventsAndLogs = eventsLogs
	st.Runbooks = runbooks

	// -----------------------------------------------------------------------
	// Stage 2 — Pattern #19: Non-Retryable Errors (ksre deterministic gate)
	// -----------------------------------------------------------------------
	st.Phase = "verifying_safety_gate"
	gateCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           LeaderQueue,
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        2 * time.Second,
			BackoffCoefficient:     2,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{ErrTypeKSREBlocked},
		},
	})
	var verdict KafkaSafetyVerdict
	if err := workflow.ExecuteActivity(gateCtx, leaderActs.EvaluateKafkaSafetyGate, req).Get(ctx, &verdict); err != nil {
		st.Phase = "blocked"
		st.Error = errText(err)
		st.SafetyVerdict = &KafkaSafetyVerdict{
			Verdict:        "block",
			ActionClass:    req.ActionClass,
			AuthorityLevel: req.AuthorityLevel,
			Summary:        errText(err),
		}
		blockMsg := fmt.Sprintf("Kafka SRE safety gate BLOCKED %s (%s/%s) on Attempt 1 (non-retryable): %s",
			wfID, req.Namespace, req.Object, errText(err))
		st.Report = blockMsg
		tellTeam(ctx, blockMsg)
		remember(ctx, KindKafkaSRE, "blocked "+req.Object, blockMsg)
		return KafkaSREReport{
			Phase:   "blocked",
			Verdict: "block",
			Summary: blockMsg,
		}, err
	}
	st.SafetyVerdict = &verdict

	// Read-only / observe or propose-only requests stop cleanly after evidence + proposal.
	if verdict.ActionClass == "read" || verdict.AuthorityLevel == "propose" {
		st.Phase = "proposed"
		summary := fmt.Sprintf("Kafka SRE diagnosis (%s) for %s/%s: %s. Status: %s",
			wfID, req.Namespace, req.Object, verdict.Summary, truncate(workloadStatus, 300))
		st.Report = summary
		tellTeam(ctx, summary)
		remember(ctx, KindKafkaSRE, req.Object, summary)
		return KafkaSREReport{Phase: "proposed", Verdict: "allow", Summary: summary}, nil
	}

	// -----------------------------------------------------------------------
	// Stage 3 — Pattern #14: Human-in-the-Loop Approval
	// -----------------------------------------------------------------------
	st.Phase = "awaiting_approval"
	st.Proposal = fmt.Sprintf(
		"Proposal [%s] for %s/%s (ksre:action-class/%s, %s):\n"+
			"- Subject: %s\n"+
			"- Proposed action: patch container %q image -> %q\n"+
			"- Evidence: %s\n"+
			"- Safety gate: %s\n"+
			"Approve via POST /api/durable/kafka-sre/%s/decide {\"approved\":true} or Signal 'decide'.",
		wfID, req.Namespace, req.Object, verdict.ActionClass, verdict.AuthorityLevel,
		req.Subject, req.Container, req.TargetImage, truncate(workloadStatus, 300), verdict.Summary, wfID,
	)
	tellTeam(ctx, st.Proposal)
	awaitingApproval = true

	decisionCh := workflow.GetSignalChannel(ctx, SignalKafkaDecision)
	ok, err := workflow.AwaitWithTimeout(ctx, req.ApprovalTimeout, func() bool {
		if decision != nil {
			return true
		}
		var sig KafkaSREDecision
		if decisionCh.ReceiveAsync(&sig) {
			if strings.TrimSpace(sig.Actor) == "" {
				sig.Actor = "operator"
			}
			decision = &sig
			st.Decision = &sig
			awaitingApproval = false
			return true
		}
		return false
	})
	awaitingApproval = false
	if err != nil {
		st.Phase = "failed"
		st.Error = err.Error()
		return KafkaSREReport{Phase: "failed", Verdict: "allow", Summary: err.Error()}, err
	}
	if !ok || decision == nil {
		st.Phase = "approval_timeout"
		msg := fmt.Sprintf("Kafka SRE remediation %s (%s/%s) timed out waiting for approval after %s; escalating to on-call.",
			wfID, req.Namespace, req.Object, req.ApprovalTimeout)
		st.Report = msg
		tellTeam(ctx, msg)
		return KafkaSREReport{Phase: "approval_timeout", Verdict: "allow", Summary: msg},
			temporal.NewApplicationError(msg, "ApprovalTimeout")
	}
	if !decision.Approved {
		st.Phase = "rejected"
		msg := fmt.Sprintf("Kafka SRE remediation %s (%s/%s) REJECTED by %s (%s). No cluster change made.",
			wfID, req.Namespace, req.Object, decision.Actor, decision.Comment)
		st.Report = msg
		tellTeam(ctx, msg)
		remember(ctx, KindKafkaSRE, "rejected "+req.Object, msg)
		return KafkaSREReport{Phase: "rejected", Verdict: "allow", Approved: false, Summary: msg}, nil
	}

	// -----------------------------------------------------------------------
	// Stage 4 — Pattern #15: Saga Pattern (snapshot + LIFO compensations)
	// -----------------------------------------------------------------------
	type sagaStep struct {
		name string
		run  func(workflow.Context) error
	}
	var compensations []sagaStep
	runCompensations := func(reason string) {
		dctx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		compCtx := workflow.WithActivityOptions(dctx, workflow.ActivityOptions{
			TaskQueue:           LeaderQueue,
			StartToCloseTimeout: time.Minute,
			RetryPolicy: &temporal.RetryPolicy{
				InitialInterval:    2 * time.Second,
				BackoffCoefficient: 2,
				MaximumAttempts:    5,
			},
		})
		for i := len(compensations) - 1; i >= 0; i-- {
			step := compensations[i]
			if err := step.run(compCtx); err != nil {
				st.CompensationsRun = append(st.CompensationsRun, step.name+" (failed: "+errText(err)+")")
			} else {
				st.CompensationsRun = append(st.CompensationsRun, step.name)
			}
		}
		st.RolledBack = true
		workflow.GetLogger(ctx).Info("saga compensations completed", "reason", reason, "steps", st.CompensationsRun)
	}

	st.Phase = "snapshotting"
	mutCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		TaskQueue:           LeaderQueue,
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    2 * time.Second,
			BackoffCoefficient: 2,
			MaximumAttempts:    3,
		},
	})
	var snap WorkloadSnapshot
	if err := workflow.ExecuteActivity(mutCtx, leaderActs.SnapshotWorkload, req.Namespace, req.Object, req.Container).Get(ctx, &snap); err != nil {
		st.Phase = "failed"
		st.Error = errText(err)
		return KafkaSREReport{Phase: "failed", Verdict: "allow", Approved: true, Summary: errText(err)}, err
	}
	st.Snapshot = &snap

	// Register reverse compensations BEFORE applying the mutation (Saga Pattern).
	// Compensation 1 (runs second in LIFO): clear remediation audit annotation.
	compensations = append(compensations, sagaStep{
		name: "restore-remediation-annotation",
		run: func(cctx workflow.Context) error {
			return workflow.ExecuteActivity(cctx, leaderActs.RollbackKafkaAnnotation, snap, wfID).Get(cctx, nil)
		},
	})
	// Compensation 2 (runs first in LIFO): restore previous container image.
	compensations = append(compensations, sagaStep{
		name: fmt.Sprintf("restore-image(%s=%s)", snap.Container, snap.PreviousImage),
		run: func(cctx workflow.Context) error {
			return workflow.ExecuteActivity(cctx, leaderActs.RollbackKafkaRemediation, snap, wfID).Get(cctx, nil)
		},
	})

	st.Phase = "applying_remediation"
	if err := workflow.ExecuteActivity(mutCtx, leaderActs.ApplyKafkaRemediation, snap, req.TargetImage, wfID).Get(ctx, nil); err != nil {
		st.Phase = "rolling_back"
		runCompensations("apply failed: " + errText(err))
		st.Phase = "rolled_back"
		st.Error = errText(err)
		msg := fmt.Sprintf("Kafka SRE remediation %s FAILED during apply (%s) and Saga rolled back (%s).",
			wfID, errText(err), strings.Join(st.CompensationsRun, " -> "))
		st.Report = msg
		tellTeam(ctx, msg)
		remember(ctx, KindKafkaSRE, "rollback "+req.Object, msg)
		return KafkaSREReport{
			Phase:            "rolled_back",
			Verdict:          "allow",
			Approved:         true,
			RolledBack:       true,
			CompensationsRun: st.CompensationsRun,
			Summary:          msg,
		}, nil
	}
	st.AppliedImage = req.TargetImage

	// -----------------------------------------------------------------------
	// Stage 5 — Pattern #10: Polling External Services (readiness verification)
	// -----------------------------------------------------------------------
	st.Phase = "polling_health"
	recovered := false
	for attempt := 1; attempt <= req.PollAttempts; attempt++ {
		if err := workflow.Sleep(ctx, req.PollInterval); err != nil {
			return KafkaSREReport{}, err
		}
		st.PollAttempts = attempt
		var h Health
		if err := workflow.ExecuteActivity(chatCtx(ctx), leaderActs.Check, req.Namespace, req.Object).Get(ctx, &h); err != nil {
			st.LastHealth = Health{Detail: "check error: " + errText(err)}
			continue
		}
		// If an Application object is also associated, require it to be Ready=True as well.
		if h.Known && h.Healthy && strings.TrimSpace(req.Application) != "" {
			var appH Health
			if err := workflow.ExecuteActivity(chatCtx(ctx), leaderActs.Check, req.Namespace, req.Application).Get(ctx, &appH); err == nil && appH.Known {
				if !appH.Healthy {
					h.Healthy = false
					h.Detail = h.Detail + "; " + appH.Detail
				} else {
					h.Detail = h.Detail + "; " + appH.Detail
				}
			}
		}
		st.LastHealth = h
		if h.Known && h.Healthy {
			recovered = true
			break
		}
	}

	if !recovered {
		st.Phase = "rolling_back"
		runCompensations("post-change health check did not become healthy")
		st.Phase = "rolled_back"
		msg := fmt.Sprintf(
			"Kafka SRE remediation %s (%s/%s -> %s) FAILED post-change health verification after %d polls (%s). "+
				"Saga executed compensations in reverse order: %s.",
			wfID, req.Namespace, req.Object, req.TargetImage, st.PollAttempts, st.LastHealth.Detail,
			strings.Join(st.CompensationsRun, " -> "),
		)
		st.Report = msg
		tellTeam(ctx, msg)
		remember(ctx, KindKafkaSRE, "rollback "+req.Object, msg)
		return KafkaSREReport{
			Phase:            "rolled_back",
			Verdict:          "allow",
			Approved:         true,
			Recovered:        false,
			RolledBack:       true,
			CompensationsRun: st.CompensationsRun,
			PollAttempts:     st.PollAttempts,
			Summary:          msg,
		}, nil
	}

	st.Phase = "recovered"
	knowledge := fmt.Sprintf(
		"Knowledge: Kafka SRE remediation %s recovered %s/%s by updating %s from %s to %s (approved by %s; verified healthy in %d polls: %s).",
		wfID, req.Namespace, req.Object, snap.Container, snap.PreviousImage, req.TargetImage,
		decision.Actor, st.PollAttempts, st.LastHealth.Detail,
	)
	st.Report = knowledge
	tellTeam(ctx, knowledge)
	remember(ctx, KindKafkaSRE, req.Object, knowledge)

	return KafkaSREReport{
		Phase:        "recovered",
		Verdict:      "allow",
		Approved:     true,
		Recovered:    true,
		PollAttempts: st.PollAttempts,
		Summary:      knowledge,
	}, nil
}

// --- LeaderActivities for KafkaSRERemediationWorkflow ---

// FetchKafkaWorkloadStatus inspects the target workload and optional Application health.
func (a *LeaderActivities) FetchKafkaWorkloadStatus(ctx context.Context, namespace, object, application string) (string, error) {
	if a.deps.Check == nil {
		return fmt.Sprintf("%s/%s: no ObjectChecker wired", namespace, object), nil
	}
	h, err := a.deps.Check(ctx, namespace, object)
	if err != nil {
		return "", err
	}
	out := h.Detail
	if strings.TrimSpace(application) != "" {
		if appH, err := a.deps.Check(ctx, namespace, application); err == nil && appH.Detail != "" {
			out += " | " + appH.Detail
		}
	}
	return out, nil
}

// FetchKafkaEventsLogs gathers recent Warning events and pod container states/logs for a workload.
func (a *LeaderActivities) FetchKafkaEventsLogs(ctx context.Context, namespace, object string) (string, error) {
	if a.deps.EventsLogs == nil {
		return "no event/log collector wired", nil
	}
	return a.deps.EventsLogs(ctx, namespace, object)
}

// RecallKafkaRunbooks queries x-ray memory for relevant Kafka/Strimzi runbooks and past notes.
func (a *LeaderActivities) RecallKafkaRunbooks(ctx context.Context, query string) ([]string, error) {
	if a.deps.Recall == nil {
		return nil, nil
	}
	return a.deps.Recall(ctx, query)
}

// EvaluateKafkaSafetyGate runs the deterministic ksre ontology + Kafka config-invariant verifier.
// Any policy or invariant violation returns a NonRetryableApplicationError (Pattern #19).
func (a *LeaderActivities) EvaluateKafkaSafetyGate(_ context.Context, req KafkaSRERequest) (KafkaSafetyVerdict, error) {
	v := EvaluateKafkaSafetyInvariants(req)
	if v.Verdict == "block" {
		return v, temporal.NewNonRetryableApplicationError(v.Summary, ErrTypeKSREBlocked, nil)
	}
	return v, nil
}

// SnapshotWorkload records the current workload image & annotation prior to remediation.
func (a *LeaderActivities) SnapshotWorkload(ctx context.Context, namespace, object, container string) (WorkloadSnapshot, error) {
	if a.deps.Snapshot == nil {
		return WorkloadSnapshot{}, temporal.NewNonRetryableApplicationError("workload snapshotter not configured", "NoSnapshotter", nil)
	}
	return a.deps.Snapshot(ctx, namespace, object, container)
}

// ApplyKafkaRemediation patches the workload with the approved target image.
func (a *LeaderActivities) ApplyKafkaRemediation(ctx context.Context, snap WorkloadSnapshot, targetImage, wfID string) error {
	if a.deps.ApplyImage == nil {
		return temporal.NewNonRetryableApplicationError("workload patcher not configured", "NoPatcher", nil)
	}
	if strings.TrimSpace(targetImage) == "" {
		return temporal.NewNonRetryableApplicationError("target_image is required for write remediation", "InvalidTargetImage", nil)
	}
	return a.deps.ApplyImage(ctx, snap, targetImage, wfID)
}

// RollbackKafkaRemediation restores the snapshotted container image (Saga compensation step).
func (a *LeaderActivities) RollbackKafkaRemediation(ctx context.Context, snap WorkloadSnapshot, wfID string) error {
	if a.deps.RollbackImage == nil {
		return nil
	}
	return a.deps.RollbackImage(ctx, snap, wfID)
}

// RollbackKafkaAnnotation restores the previous remediation annotation (Saga compensation step).
func (a *LeaderActivities) RollbackKafkaAnnotation(ctx context.Context, snap WorkloadSnapshot, wfID string) error {
	if a.deps.RollbackAnnotation == nil {
		return nil
	}
	return a.deps.RollbackAnnotation(ctx, snap, wfID)
}

// --- Leader client helpers for KafkaSRERemediationWorkflow ---

// StartKafkaSRE starts a KafkaSRERemediationWorkflow and returns its workflow ID.
func (l *Leader) StartKafkaSRE(ctx context.Context, req KafkaSRERequest) (string, error) {
	if strings.TrimSpace(req.Object) == "" {
		return "", errors.New("object (e.g. Deployment/kafka-connect-orders) is required")
	}
	if strings.TrimSpace(req.Subject) == "" {
		req.Subject = "Kafka SRE remediation for " + req.Object
	}
	if strings.TrimSpace(req.Namespace) == "" {
		req.Namespace = "default"
	}
	c, err := l.conn()
	if err != nil {
		return "", err
	}
	id := fmt.Sprintf("kafka-sre-%s-%s", slug(req.Namespace, req.Object), time.Now().UTC().Format("150405"))
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                LeaderQueue,
		WorkflowExecutionTimeout: time.Hour,
	}, KafkaSRERemediationWorkflow, req)
	if err != nil {
		return "", err
	}
	return run.GetID(), nil
}

// QueryKafkaSRE returns the live KafkaSREStatus via Temporal Query("status").
func (l *Leader) QueryKafkaSRE(ctx context.Context, id string) (KafkaSREStatus, error) {
	c, err := l.conn()
	if err != nil {
		return KafkaSREStatus{}, err
	}
	if strings.TrimSpace(id) == "" {
		return KafkaSREStatus{}, errors.New("workflow id is required")
	}
	v, err := c.QueryWorkflow(ctx, id, "", QueryStatus)
	if err != nil {
		return KafkaSREStatus{}, err
	}
	var st KafkaSREStatus
	if err := v.Get(&st); err != nil {
		return KafkaSREStatus{}, err
	}
	return st, nil
}

// DecideKafkaSRE sends an operator approval or rejection via Temporal Update("decide").
func (l *Leader) DecideKafkaSRE(ctx context.Context, id string, d KafkaSREDecision) (KafkaSREStatus, error) {
	c, err := l.conn()
	if err != nil {
		return KafkaSREStatus{}, err
	}
	if strings.TrimSpace(id) == "" {
		return KafkaSREStatus{}, errors.New("workflow id is required")
	}
	h, err := c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   id,
		UpdateName:   UpdateKafkaDecision,
		Args:         []any{d},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return KafkaSREStatus{}, err
	}
	var st KafkaSREStatus
	if err := h.Get(ctx, &st); err != nil {
		return KafkaSREStatus{}, err
	}
	return st, nil
}
