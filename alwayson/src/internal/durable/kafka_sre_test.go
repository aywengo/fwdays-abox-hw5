package durable

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

func TestEvaluateKafkaSafetyInvariants(t *testing.T) {
	v := EvaluateKafkaSafetyInvariants(KafkaSRERequest{
		ActionClass:    "write",
		AuthorityLevel: "act-with-approval",
		KafkaConfig: map[string]string{
			"min.insync.replicas": "3",
			"replication.factor":  "2",
		},
	})
	require.Equal(t, "block", v.Verdict)
	require.NotEmpty(t, v.Violations)
	require.Contains(t, v.Summary, "min.insync.replicas (3) > replication.factor (2)")

	v2 := EvaluateKafkaSafetyInvariants(KafkaSRERequest{
		ActionClass:    "write",
		AuthorityLevel: "act-with-approval",
		KafkaConfig:    map[string]string{"unclean.leader.election.enable": "true"},
	})
	require.Equal(t, "block", v2.Verdict)
	require.Contains(t, v2.Summary, "unclean.leader.election.enable=true")

	v3 := EvaluateKafkaSafetyInvariants(KafkaSRERequest{
		ActionClass:    "destructive",
		AuthorityLevel: "act-with-approval",
	})
	require.Equal(t, "block", v3.Verdict)

	v4 := EvaluateKafkaSafetyInvariants(KafkaSRERequest{
		ActionClass:    "write",
		AuthorityLevel: "act-with-approval",
		KafkaConfig: map[string]string{
			"min.insync.replicas":            "2",
			"replication.factor":             "3",
			"unclean.leader.election.enable": "false",
		},
	})
	require.Equal(t, "allow", v4.Verdict)
}

func TestKafkaSREWorkflow_NonRetryableOntologyBlock(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(KafkaSRERemediationWorkflow)
	acts := &LeaderActivities{}
	e.RegisterActivity(acts)

	e.OnActivity(leaderActs.FetchKafkaWorkloadStatus, mock.Anything, "default", "Deployment/kafka-connect-orders", "Application/kafka-connect-orders").
		Return("Deployment/kafka-connect-orders: 0 of 1 ready", nil)
	e.OnActivity(leaderActs.FetchKafkaEventsLogs, mock.Anything, "default", "Deployment/kafka-connect-orders").
		Return("Event[Failed]: ImagePullBackOff", nil)
	e.OnActivity(leaderActs.RecallKafkaRunbooks, mock.Anything, mock.Anything).
		Return([]string{"Runbook: verify min.insync.replicas <= replication.factor"}, nil)
	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Return(nil)
	e.OnActivity(leaderActs.Remember, mock.Anything, KindKafkaSRE, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	gateAttempts := 0
	e.OnActivity(leaderActs.EvaluateKafkaSafetyGate, mock.Anything, mock.Anything).
		Run(func(mock.Arguments) { gateAttempts++ }).
		Return(func(ctx context.Context, req KafkaSRERequest) (KafkaSafetyVerdict, error) {
			return acts.EvaluateKafkaSafetyGate(ctx, req)
		})

	e.ExecuteWorkflow(KafkaSRERemediationWorkflow, KafkaSRERequest{
		Subject:        "Apply unsafe ISR config on kafka-connect-orders",
		Namespace:      "default",
		Object:         "Deployment/kafka-connect-orders",
		Application:    "Application/kafka-connect-orders",
		Container:      "kafka-connect",
		TargetImage:    "nginx:1.27",
		ActionClass:    "write",
		AuthorityLevel: "act-with-approval",
		KafkaConfig: map[string]string{
			"min.insync.replicas": "3",
			"replication.factor":  "2",
		},
	})

	require.True(t, e.IsWorkflowCompleted())
	err := e.GetWorkflowError()
	require.Error(t, err)
	var appErr *temporal.ApplicationError
	require.True(t, errors.As(err, &appErr))
	require.True(t, appErr.NonRetryable(), "ontology safety block must be non-retryable")
	require.Equal(t, ErrTypeKSREBlocked, appErr.Type())
	require.Equal(t, 1, gateAttempts, "Non-retryable safety gate must fail on Attempt 1 with zero retries")

	var st KafkaSREStatus
	v, qerr := e.QueryWorkflow(QueryStatus)
	require.NoError(t, qerr)
	require.NoError(t, v.Get(&st))
	require.Equal(t, "blocked", st.Phase)
}

func TestKafkaSREWorkflow_SagaCompensationRollback(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(KafkaSRERemediationWorkflow)
	acts := &LeaderActivities{}
	e.RegisterActivity(acts)

	snap := WorkloadSnapshot{
		Namespace:     "default",
		Object:        "Deployment/kafka-connect-orders",
		Container:     "kafka-connect",
		PreviousImage: "nginx:kafka-connect-bad-tag",
	}

	e.OnActivity(leaderActs.FetchKafkaWorkloadStatus, mock.Anything, "default", "Deployment/kafka-connect-orders", "Application/kafka-connect-orders").
		Return("Deployment/kafka-connect-orders: 0 of 1 ready", nil)
	e.OnActivity(leaderActs.FetchKafkaEventsLogs, mock.Anything, "default", "Deployment/kafka-connect-orders").
		Return("Event[Failed]: ImagePullBackOff", nil)
	e.OnActivity(leaderActs.RecallKafkaRunbooks, mock.Anything, mock.Anything).
		Return([]string{"Runbook: roll back image if readiness fails"}, nil)
	e.OnActivity(leaderActs.EvaluateKafkaSafetyGate, mock.Anything, mock.Anything).
		Return(KafkaSafetyVerdict{Verdict: "allow", ActionClass: "write", AuthorityLevel: "act-with-approval", Summary: "ksre:verification-verdict/allow"}, nil)
	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Return(nil)
	e.OnActivity(leaderActs.Remember, mock.Anything, KindKafkaSRE, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	e.OnActivity(leaderActs.SnapshotWorkload, mock.Anything, "default", "Deployment/kafka-connect-orders", "kafka-connect").Return(snap, nil)
	e.OnActivity(leaderActs.ApplyKafkaRemediation, mock.Anything, snap, "nginx:still-broken-tag", mock.Anything).Return(nil)

	// Health polling stays unhealthy for all 3 attempts.
	e.OnActivity(leaderActs.Check, mock.Anything, "default", "Deployment/kafka-connect-orders").
		Return(Health{Known: true, Healthy: false, Detail: "Deployment/kafka-connect-orders: 0 of 1 ready"}, nil)

	// Record compensation execution order to verify strict LIFO reverse order.
	var compOrder []string
	e.OnActivity(leaderActs.RollbackKafkaRemediation, mock.Anything, snap, mock.Anything).Run(func(mock.Arguments) {
		compOrder = append(compOrder, "rollback-image")
	}).Return(nil)
	e.OnActivity(leaderActs.RollbackKafkaAnnotation, mock.Anything, snap, mock.Anything).Run(func(mock.Arguments) {
		compOrder = append(compOrder, "rollback-annotation")
	}).Return(nil)

	var approveRes updateResult
	e.RegisterDelayedCallback(func() {
		e.UpdateWorkflow(UpdateKafkaDecision, "approve-1", &approveRes, KafkaSREDecision{
			Approved: true, Actor: "roman", Comment: "try candidate image",
		})
	}, 2*time.Second)

	e.ExecuteWorkflow(KafkaSRERemediationWorkflow, KafkaSRERequest{
		Subject:         "Try candidate fix on kafka-connect-orders",
		Namespace:       "default",
		Object:          "Deployment/kafka-connect-orders",
		Application:     "Application/kafka-connect-orders",
		Container:       "kafka-connect",
		TargetImage:     "nginx:still-broken-tag",
		ActionClass:     "write",
		AuthorityLevel:  "act-with-approval",
		ApprovalTimeout: 5 * time.Minute,
		PollInterval:    2 * time.Second,
		PollAttempts:    3,
	})

	require.True(t, e.IsWorkflowCompleted())
	require.NoError(t, e.GetWorkflowError())
	require.NoError(t, approveRes.err)

	var rep KafkaSREReport
	require.NoError(t, e.GetWorkflowResult(&rep))
	require.Equal(t, "rolled_back", rep.Phase)
	require.True(t, rep.Approved)
	require.False(t, rep.Recovered)
	require.True(t, rep.RolledBack)
	require.Equal(t, 3, rep.PollAttempts)
	require.Equal(t, []string{"rollback-image", "rollback-annotation"}, compOrder, "Saga compensations must run in LIFO reverse order")
}

func TestKafkaSREWorkflow_ApprovalAndRecovery(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(KafkaSRERemediationWorkflow)
	acts := &LeaderActivities{}
	e.RegisterActivity(acts)

	snap := WorkloadSnapshot{
		Namespace:     "default",
		Object:        "Deployment/kafka-connect-orders",
		Container:     "kafka-connect",
		PreviousImage: "nginx:kafka-connect-bad-tag",
	}

	e.OnActivity(leaderActs.FetchKafkaWorkloadStatus, mock.Anything, "default", "Deployment/kafka-connect-orders", "Application/kafka-connect-orders").
		Return("Deployment/kafka-connect-orders: 0 of 1 ready", nil)
	e.OnActivity(leaderActs.FetchKafkaEventsLogs, mock.Anything, "default", "Deployment/kafka-connect-orders").
		Return("Event[Failed]: ImagePullBackOff", nil)
	e.OnActivity(leaderActs.RecallKafkaRunbooks, mock.Anything, mock.Anything).
		Return([]string{"Runbook: patch to validated nginx:1.27"}, nil)
	e.OnActivity(leaderActs.EvaluateKafkaSafetyGate, mock.Anything, mock.Anything).
		Return(KafkaSafetyVerdict{Verdict: "allow", ActionClass: "write", AuthorityLevel: "act-with-approval", Summary: "ksre:verification-verdict/allow"}, nil)
	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Return(nil)
	var savedKnowledge string
	e.OnActivity(leaderActs.Remember, mock.Anything, KindKafkaSRE, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		savedKnowledge = args.String(4)
	}).Return(nil)
	e.OnActivity(leaderActs.SnapshotWorkload, mock.Anything, "default", "Deployment/kafka-connect-orders", "kafka-connect").Return(snap, nil)
	e.OnActivity(leaderActs.ApplyKafkaRemediation, mock.Anything, snap, "nginx:1.27", mock.Anything).Return(nil)

	// Poll 1: not ready yet; Poll 2: Deployment ready + Application Ready=True.
	pollCount := 0
	e.OnActivity(leaderActs.Check, mock.Anything, "default", "Deployment/kafka-connect-orders").Return(func(_ context.Context, _, _ string) (Health, error) {
		pollCount++
		if pollCount < 2 {
			return Health{Known: true, Healthy: false, Detail: "Deployment/kafka-connect-orders: 0 of 1 ready"}, nil
		}
		return Health{Known: true, Healthy: true, Detail: "Deployment/kafka-connect-orders: 1 of 1 ready, 1 up to date"}, nil
	})
	e.OnActivity(leaderActs.Check, mock.Anything, "default", "Application/kafka-connect-orders").
		Return(Health{Known: true, Healthy: true, Detail: "Application/kafka-connect-orders: Ready=True"}, nil)

	e.RegisterDelayedCallback(func() {
		e.SignalWorkflow(SignalKafkaDecision, KafkaSREDecision{
			Approved: true, Actor: "roman", Comment: "approved valid image",
		})
	}, 2*time.Second)

	e.ExecuteWorkflow(KafkaSRERemediationWorkflow, KafkaSRERequest{
		Subject:         "Recover kafka-connect-orders with valid image",
		Namespace:       "default",
		Object:          "Deployment/kafka-connect-orders",
		Application:     "Application/kafka-connect-orders",
		Container:       "kafka-connect",
		TargetImage:     "nginx:1.27",
		ActionClass:     "write",
		AuthorityLevel:  "act-with-approval",
		ApprovalTimeout: 5 * time.Minute,
		PollInterval:    2 * time.Second,
		PollAttempts:    5,
	})

	require.True(t, e.IsWorkflowCompleted())
	require.NoError(t, e.GetWorkflowError())

	var rep KafkaSREReport
	require.NoError(t, e.GetWorkflowResult(&rep))
	require.Equal(t, "recovered", rep.Phase)
	require.True(t, rep.Approved)
	require.True(t, rep.Recovered)
	require.False(t, rep.RolledBack)
	require.Equal(t, 2, rep.PollAttempts)
	require.Contains(t, savedKnowledge, "Knowledge:")
}
