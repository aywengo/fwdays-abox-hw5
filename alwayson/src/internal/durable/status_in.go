package durable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// Names for the StatusInWorkflow ("status in 5 minutes") Temporal workflow.
const (
	KindStatusIn     = "status-in"
	UpdateReschedule = "reschedule"
	SignalCancel     = "cancel"

	defaultStatusInDelay = 5 * time.Minute
	maxStatusInDelay     = 24 * time.Hour
)

// StatusInRequest schedules a delayed cluster status digest.
type StatusInRequest struct {
	Delay     time.Duration `json:"delay,omitempty"`
	DelayText string        `json:"delay_text,omitempty"`
	Reason    string        `json:"reason,omitempty"`
	Namespace string        `json:"namespace,omitempty"`
	Requested string        `json:"requested,omitempty"`
}

// RescheduleRequest updates the remaining countdown of a waiting StatusInWorkflow.
// Delay of 0 triggers the status report immediately.
type RescheduleRequest struct {
	Delay     time.Duration `json:"delay,omitempty"`
	DelayText string        `json:"delay_text,omitempty"`
}

// StatusInState is returned by Query("status") and Update("reschedule").
type StatusInState struct {
	State           string    `json:"state"`
	Namespace       string    `json:"namespace,omitempty"`
	Reason          string    `json:"reason,omitempty"`
	DueAt           time.Time `json:"due_at"`
	Remaining       string    `json:"remaining"`
	RescheduleCount int       `json:"reschedule_count"`
	Cancelled       bool      `json:"cancelled,omitempty"`
	Digest          string    `json:"digest,omitempty"`
	Error           string    `json:"error,omitempty"`
}

// StatusInResult is the workflow output.
type StatusInResult struct {
	State           string    `json:"state"`
	FiredAt         time.Time `json:"fired_at"`
	RescheduleCount int       `json:"reschedule_count"`
	Cancelled       bool      `json:"cancelled,omitempty"`
	Digest          string    `json:"digest,omitempty"`
}

func parseDelay(d time.Duration, text string, def time.Duration) (time.Duration, error) {
	if s := strings.TrimSpace(text); s != "" {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid delay %q: %w", s, err)
		}
		return parsed, nil
	}
	if d != 0 {
		return d, nil
	}
	return def, nil
}

// StatusInWorkflow implements Temporal Pattern #09 (Updatable Timer) +
// Pattern #05 (Request-Response via Updates) + Query("status") + Signal("cancel").
//
// It durably waits until dueAt (default 5m). While waiting, an operator or agent
// can extend, shorten, or immediately trigger ("0s") the timer via Update("reschedule"),
// inspect the live countdown via Query("status"), or cancel it via Signal("cancel").
// When due, it gathers live cluster health, posts a concise digest to Matrix #alwayson,
// and saves a snapshot note to x-ray.
func StatusInWorkflow(ctx workflow.Context, req StatusInRequest) (StatusInResult, error) {
	delay, err := parseDelay(req.Delay, req.DelayText, defaultStatusInDelay)
	if err != nil {
		return StatusInResult{}, temporal.NewNonRetryableApplicationError(err.Error(), "InvalidDelay", err)
	}
	if delay < 0 || delay > maxStatusInDelay {
		return StatusInResult{}, temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("delay %s out of allowed range [0s, %s]", delay, maxStatusInDelay), "InvalidDelay", nil)
	}

	now := workflow.Now(ctx)
	dueAt := now.Add(delay)
	st := StatusInState{
		State:     "waiting",
		Namespace: req.Namespace,
		Reason:    req.Reason,
		DueAt:     dueAt,
		Remaining: delay.Round(time.Second).String(),
	}
	rescheduled := false
	cancelled := false
	waiting := true

	snapshot := func() StatusInState {
		s := st
		if waiting {
			rem := dueAt.Sub(workflow.Now(ctx))
			if rem < 0 {
				rem = 0
			}
			s.DueAt = dueAt
			s.Remaining = rem.Round(time.Second).String()
		} else {
			s.Remaining = "0s"
		}
		return s
	}

	if err := workflow.SetQueryHandler(ctx, QueryStatus, func() (StatusInState, error) {
		return snapshot(), nil
	}); err != nil {
		return StatusInResult{}, err
	}

	if err := workflow.SetUpdateHandlerWithOptions(
		ctx,
		UpdateReschedule,
		func(uctx workflow.Context, upd RescheduleRequest) (StatusInState, error) {
			nextDelay, err := parseDelay(upd.Delay, upd.DelayText, 0)
			if err != nil {
				return StatusInState{}, temporal.NewNonRetryableApplicationError(err.Error(), "InvalidDelay", err)
			}
			dueAt = workflow.Now(uctx).Add(nextDelay)
			st.DueAt = dueAt
			st.RescheduleCount++
			rescheduled = true
			return snapshot(), nil
		},
		workflow.UpdateHandlerOptions{
			Validator: func(uctx workflow.Context, upd RescheduleRequest) error {
				if !waiting {
					return fmt.Errorf("cannot reschedule workflow in state %q", st.State)
				}
				nextDelay, err := parseDelay(upd.Delay, upd.DelayText, 0)
				if err != nil {
					return err
				}
				if nextDelay < 0 {
					return fmt.Errorf("delay must be >= 0s, got %s", nextDelay)
				}
				if nextDelay > maxStatusInDelay {
					return fmt.Errorf("delay %s exceeds maximum %s", nextDelay, maxStatusInDelay)
				}
				return nil
			},
		},
	); err != nil {
		return StatusInResult{}, err
	}

	cancelCh := workflow.GetSignalChannel(ctx, SignalCancel)

	// Pattern #09 Updatable Timer loop using AwaitWithTimeout + Signal("cancel").
	for {
		// Drain any pending cancel signal immediately.
		var sig any
		if cancelCh.ReceiveAsync(&sig) {
			cancelled = true
			break
		}

		wait := dueAt.Sub(workflow.Now(ctx))
		if wait <= 0 {
			break
		}

		rescheduled = false
		// Wake on either cancel signal, reschedule update, or timer expiration.
		ok, err := workflow.AwaitWithTimeout(ctx, wait, func() bool {
			if cancelCh.ReceiveAsync(&sig) {
				cancelled = true
				return true
			}
			return rescheduled
		})
		if err != nil {
			waiting = false
			st.State = "failed"
			st.Error = err.Error()
			return StatusInResult{}, err
		}
		if cancelled {
			break
		}
		if !ok {
			// Timer expired cleanly.
			break
		}
		// Rescheduled: loop again with the new dueAt.
	}

	waiting = false
	if cancelled {
		st.State = "cancelled"
		st.Cancelled = true
		msg := fmt.Sprintf("Scheduled cluster status (%s) cancelled before firing.", workflow.GetInfo(ctx).WorkflowExecution.ID)
		tellTeam(ctx, msg)
		return StatusInResult{
			State:           "cancelled",
			FiredAt:         workflow.Now(ctx),
			RescheduleCount: st.RescheduleCount,
			Cancelled:       true,
		}, nil
	}

	st.State = "collecting"
	var digest string
	actCtx := workflow.WithScheduleToCloseTimeout(leaderCtx(ctx), 2*time.Minute)
	if err := workflow.ExecuteActivity(actCtx, leaderActs.CollectClusterStatus, req.Namespace, req.Reason).Get(ctx, &digest); err != nil {
		st.State = "failed"
		st.Error = errText(err)
		return StatusInResult{}, err
	}

	st.Digest = digest
	st.State = "completed"

	wfID := workflow.GetInfo(ctx).WorkflowExecution.ID
	header := fmt.Sprintf("Scheduled cluster status (%s)", wfID)
	if strings.TrimSpace(req.Reason) != "" {
		header += " [" + truncate(strings.TrimSpace(req.Reason), 80) + "]"
	}
	tellTeam(ctx, header+":\n"+digest)
	remember(ctx, KindStatusIn, "cluster-status "+orAll(req.Namespace), header+"\n"+digest)

	return StatusInResult{
		State:           "completed",
		FiredAt:         workflow.Now(ctx),
		RescheduleCount: st.RescheduleCount,
		Digest:          digest,
	}, nil
}

// CollectClusterStatus gathers live Kubernetes node/pod health, open alwayson
// issues, active AX spots, and Strimzi/Kafka workload health.
func (a *LeaderActivities) CollectClusterStatus(ctx context.Context, namespace, reason string) (string, error) {
	var parts []string
	if a.deps.ClusterStatus != nil {
		summary, err := a.deps.ClusterStatus(ctx, namespace)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(summary) != "" {
			parts = append(parts, strings.TrimSpace(summary))
		}
	}
	if a.deps.Issues != nil {
		issues := strings.TrimSpace(a.deps.Issues(24 * time.Hour))
		if issues == "" {
			parts = append(parts, "Open/recent alwayson issues (24h): none")
		} else {
			parts = append(parts, "Recent alwayson issues (24h):\n"+truncate(issues, 1200))
		}
	}
	if a.deps.Tasks != nil {
		busy, err := a.deps.Tasks.Busy(ctx, spotPrefix)
		if err == nil {
			finished, _ := a.deps.Tasks.Finished(ctx, spotPrefix)
			parts = append(parts, fmt.Sprintf("AX spots: %d active, %d suspended/finished", busy, len(finished)))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "Cluster status collector: no live data sources wired")
	}
	return strings.Join(parts, "\n"), nil
}

// StartStatusIn starts a StatusInWorkflow ("status in 5 minutes" by default).
func (l *Leader) StartStatusIn(ctx context.Context, req StatusInRequest) (string, StatusInState, error) {
	c, err := l.conn()
	if err != nil {
		return "", StatusInState{}, err
	}
	delay, err := parseDelay(req.Delay, req.DelayText, defaultStatusInDelay)
	if err != nil {
		return "", StatusInState{}, err
	}
	if delay < 0 || delay > maxStatusInDelay {
		return "", StatusInState{}, fmt.Errorf("delay %s out of allowed range [0s, %s]", delay, maxStatusInDelay)
	}
	req.Delay = delay
	req.DelayText = delay.String()
	id := fmt.Sprintf("status-in-%s", time.Now().UTC().Format("0102-150405"))
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       id,
		TaskQueue:                LeaderQueue,
		WorkflowExecutionTimeout: maxStatusInDelay + 15*time.Minute,
	}, StatusInWorkflow, req)
	if err != nil {
		return "", StatusInState{}, err
	}
	dueAt := time.Now().UTC().Add(delay)
	st := StatusInState{
		State:     "waiting",
		Namespace: req.Namespace,
		Reason:    req.Reason,
		DueAt:     dueAt,
		Remaining: delay.Round(time.Second).String(),
	}
	return run.GetID(), st, nil
}

// QueryStatusIn returns the live countdown and state of a StatusInWorkflow.
func (l *Leader) QueryStatusIn(ctx context.Context, id string) (StatusInState, error) {
	c, err := l.conn()
	if err != nil {
		return StatusInState{}, err
	}
	if strings.TrimSpace(id) == "" {
		return StatusInState{}, errors.New("workflow id is required")
	}
	v, err := c.QueryWorkflow(ctx, id, "", QueryStatus)
	if err != nil {
		return StatusInState{}, err
	}
	var st StatusInState
	if err := v.Get(&st); err != nil {
		return StatusInState{}, err
	}
	return st, nil
}

// RescheduleStatusIn sends a validated Temporal Update("reschedule") to a waiting StatusInWorkflow.
func (l *Leader) RescheduleStatusIn(ctx context.Context, id string, upd RescheduleRequest) (StatusInState, error) {
	c, err := l.conn()
	if err != nil {
		return StatusInState{}, err
	}
	if strings.TrimSpace(id) == "" {
		return StatusInState{}, errors.New("workflow id is required")
	}
	h, err := c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   id,
		UpdateName:   UpdateReschedule,
		Args:         []any{upd},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return StatusInState{}, err
	}
	var st StatusInState
	if err := h.Get(ctx, &st); err != nil {
		return StatusInState{}, err
	}
	return st, nil
}

// CancelStatusIn sends Signal("cancel") to a pending StatusInWorkflow.
func (l *Leader) CancelStatusIn(ctx context.Context, id string) error {
	c, err := l.conn()
	if err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" {
		return errors.New("workflow id is required")
	}
	return c.SignalWorkflow(ctx, id, "", SignalCancel, true)
}
