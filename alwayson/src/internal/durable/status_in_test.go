package durable

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
)

func TestStatusInWorkflow_Default5mTimer(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(StatusInWorkflow)
	e.RegisterActivity(&LeaderActivities{})

	var posted string
	var remembered string
	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Run(func(args mock.Arguments) {
		posted = args.String(3)
	}).Return(nil)
	e.OnActivity(leaderActs.Remember, mock.Anything, KindStatusIn, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		remembered = args.String(4)
	}).Return(nil)
	e.OnActivity(leaderActs.CollectClusterStatus, mock.Anything, "default", "check cluster").
		Return("Nodes: 3/3 Ready\nPods: 25/25 Running+Ready\nKafka/Strimzi workloads: kafka-connect-orders=Running 1/1", nil)

	var midState StatusInState
	e.RegisterDelayedCallback(func() {
		v, err := e.QueryWorkflow(QueryStatus)
		require.NoError(t, err)
		require.NoError(t, v.Get(&midState))
	}, 2*time.Minute)

	start := e.Now()
	e.ExecuteWorkflow(StatusInWorkflow, StatusInRequest{Namespace: "default", Reason: "check cluster"})
	require.True(t, e.IsWorkflowCompleted())
	require.NoError(t, e.GetWorkflowError())

	var res StatusInResult
	require.NoError(t, e.GetWorkflowResult(&res))
	require.Equal(t, "completed", res.State)
	require.False(t, res.Cancelled)
	require.Equal(t, 0, res.RescheduleCount)
	require.Equal(t, "waiting", midState.State)
	require.Equal(t, "3m0s", midState.Remaining)
	require.GreaterOrEqual(t, res.FiredAt.Sub(start), 5*time.Minute)
	require.Contains(t, posted, "Nodes: 3/3 Ready")
	require.Contains(t, remembered, "kafka-connect-orders")
}

func TestStatusInWorkflow_UpdatableTimerRescheduleShortenAndExtend(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(StatusInWorkflow)
	e.RegisterActivity(&LeaderActivities{})

	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Return(nil)
	e.OnActivity(leaderActs.Remember, mock.Anything, KindStatusIn, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	e.OnActivity(leaderActs.CollectClusterStatus, mock.Anything, "", "5m check").
		Return("Nodes: 3/3 Ready\nOpen issues: 0", nil)

	var extendRes, badRes, nowRes updateResult
	// At t=1m: extend timer to 10m from now (due at t=11m).
	e.RegisterDelayedCallback(func() {
		e.UpdateWorkflow(UpdateReschedule, "upd-extend", &extendRes, RescheduleRequest{DelayText: "10m"})
	}, 1*time.Minute)
	// At t=1m30s: negative delay must be rejected by validator.
	e.RegisterDelayedCallback(func() {
		e.UpdateWorkflow(UpdateReschedule, "upd-bad", &badRes, RescheduleRequest{DelayText: "-5s"})
	}, 90*time.Second)
	// At t=2m: shorten to "0s" to trigger immediately instead of waiting until t=11m.
	e.RegisterDelayedCallback(func() {
		e.UpdateWorkflow(UpdateReschedule, "upd-now", &nowRes, RescheduleRequest{DelayText: "0s"})
	}, 2*time.Minute)

	start := e.Now()
	e.ExecuteWorkflow(StatusInWorkflow, StatusInRequest{DelayText: "5m", Reason: "5m check"})
	require.True(t, e.IsWorkflowCompleted())
	require.NoError(t, e.GetWorkflowError())

	require.NoError(t, extendRes.err)
	require.Error(t, badRes.err)
	require.Contains(t, badRes.err.Error(), "delay must be >= 0s")
	require.NoError(t, nowRes.err)

	var res StatusInResult
	require.NoError(t, e.GetWorkflowResult(&res))
	require.Equal(t, "completed", res.State)
	require.Equal(t, 2, res.RescheduleCount)
	// Fired at t=2m (well before the original 5m or extended 11m deadline).
	elapsed := res.FiredAt.Sub(start)
	require.GreaterOrEqual(t, elapsed, 2*time.Minute)
	require.Less(t, elapsed, 3*time.Minute)
}

func TestStatusInWorkflow_CancelSignal(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	e := s.NewTestWorkflowEnvironment()
	e.RegisterWorkflow(StatusInWorkflow)
	e.RegisterActivity(&LeaderActivities{})

	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, mock.Anything).Return("!team:abox.local", nil)
	e.OnActivity(leaderActs.Post, mock.Anything, "!team:abox.local", leaderUser, mock.Anything).Return(nil)

	called := false
	e.OnActivity(leaderActs.CollectClusterStatus, mock.Anything, mock.Anything, mock.Anything).Run(func(mock.Arguments) {
		called = true
	}).Return("", nil).Maybe()

	e.RegisterDelayedCallback(func() {
		e.SignalWorkflow(SignalCancel, true)
	}, 1*time.Minute)

	e.ExecuteWorkflow(StatusInWorkflow, StatusInRequest{DelayText: "5m"})
	require.True(t, e.IsWorkflowCompleted())
	require.NoError(t, e.GetWorkflowError())

	var res StatusInResult
	require.NoError(t, e.GetWorkflowResult(&res))
	require.True(t, res.Cancelled)
	require.Equal(t, "cancelled", res.State)
	require.False(t, called, "CollectClusterStatus must not run when cancelled")
}

func TestCollectClusterStatusActivity(t *testing.T) {
	acts := &LeaderActivities{
		deps: LeaderDeps{
			ClusterStatus: func(context.Context, string) (string, error) {
				return "Nodes: 3/3 Ready", nil
			},
			Issues: func(time.Duration) string {
				return "iss-1 open demo-web default/demo-web severity critical"
			},
		},
	}
	out, err := acts.CollectClusterStatus(context.Background(), "default", "smoke")
	require.NoError(t, err)
	require.Contains(t, out, "Nodes: 3/3 Ready")
	require.Contains(t, out, "iss-1 open demo-web")
}
