package main

import (
	"context"
	"encoding/json"
	"fmt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/triageagent-dev/alwayson/internal/chat"
	"github.com/triageagent-dev/alwayson/internal/durable"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// roomChat answers the team room with the same chat as the web UI.
func roomChat(engine *atomic.Pointer[chat.Engine]) func(context.Context, []durable.Turn) (string, error) {
	return func(ctx context.Context, turns []durable.Turn) (string, error) {
		e := engine.Load()
		if e == nil {
			return "", durable.ErrNotReady
		}
		history := make([]chat.Message, 0, len(turns))
		for _, t := range turns {
			history = append(history, chat.Message{Role: t.Role, Text: t.Text})
		}
		var answer, failed strings.Builder
		err := e.Run(ctx, history, func(ev chat.Event) {
			switch ev.Type {
			case "text":
				answer.WriteString(ev.Text)
			case "error":
				failed.WriteString(ev.Text)
			}
		})
		if answer.Len() > 0 {
			return answer.String(), nil
		}
		if failed.Len() > 0 {
			return failed.String(), nil
		}
		return "", err
	}
}

// webRoom is the team room as the web UI's chat sees it.
type webRoom struct{ leader *durable.Leader }

func (r webRoom) History(ctx context.Context) ([]chat.Message, error) {
	turns, err := r.leader.RoomHistory(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]chat.Message, 0, len(turns))
	for _, t := range turns {
		out = append(out, chat.Message{Role: t.Role, Text: t.Text})
	}
	return out, nil
}

func (r webRoom) Mirror(ctx context.Context, question, answer string) error {
	return r.leader.Mirror(ctx, question, answer)
}

// recentIssues is what the loops work on: the issues that changed within since.
// A line holds nothing that moves while a problem merely goes on (a count, the
// latest message): a loop starts a pass when a line is new.
func recentIssues(store *issue.Store) func(time.Duration) string {
	return func(since time.Duration) string {
		var lines []string
		for _, iss := range store.List() {
			if time.Since(iss.Updated) > since {
				continue
			}
			note := ""
			if len(iss.Events) > 0 {
				note = truncateLine(iss.Events[0].Note, 200)
			}
			lines = append(lines, fmt.Sprintf("%s %s %s %s/%s severity %s, %s: %s", iss.ID, issue.StatusOf(iss),
				iss.Key.Service, iss.Key.InvolvedNamespace, iss.Key.InvolvedName, iss.Severity, iss.Key.Reason, note))
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n")
	}
}

func truncateLine(s string, n int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) > n {
		return string(r[:n])
	}
	return string(r)
}

// recallNotes is x-ray memory as the leader reads it before a decision.
func recallNotes(xr *xray.Client) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, query string) ([]string, error) {
		notes, err := xr.Recall(ctx, query, 6)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(notes))
		for _, n := range notes {
			out = append(out, n.Title+": "+n.Text)
		}
		return out, nil
	}
}

// tokenKeeper writes the model access token into the Secret the spots' egress
// gateway reads (namespace/name, key ACCESS_TOKEN). The Secret exists already:
// the leader may only change it.
func tokenKeeper(cfg *rest.Config, ref string) (func(context.Context, string) error, error) {
	namespace, name, ok := strings.Cut(ref, "/")
	if !ok {
		return nil, fmt.Errorf("want namespace/name, got %q", ref)
	}
	clients, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, token string) error {
		patch, err := json.Marshal(map[string]any{"stringData": map[string]string{"ACCESS_TOKEN": token}})
		if err != nil {
			return err
		}
		_, err = clients.CoreV1().Secrets(namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
		return err
	}, nil
}

const kafkaRemediationAnnotation = "ksre.alwayson.dev/remediation-workflow"

// clusterStatusCollector summarizes live K8s nodes, pods, and Kafka/Strimzi workloads.
func clusterStatusCollector(clients kubernetes.Interface) func(context.Context, string) (string, error) {
	return func(ctx context.Context, namespace string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()

		var lines []string
		if nodes, err := clients.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
			ready := 0
			for _, n := range nodes.Items {
				for _, c := range n.Status.Conditions {
					if c.Type == "Ready" && c.Status == "True" {
						ready++
						break
					}
				}
			}
			lines = append(lines, fmt.Sprintf("Nodes: %d/%d Ready", ready, len(nodes.Items)))
		}
		pods, err := clients.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return "", fmt.Errorf("list pods: %w", err)
		}
		running, problemPods := 0, []string{}
		kafkaPods := []string{}
		for _, p := range pods.Items {
			isKafka := strings.Contains(strings.ToLower(p.Name), "kafka") ||
				strings.Contains(strings.ToLower(p.Name), "strimzi") ||
				strings.Contains(strings.ToLower(p.Namespace), "kafka")
			readyC := 0
			badReason := ""
			for _, cs := range p.Status.ContainerStatuses {
				if cs.Ready {
					readyC++
				} else if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
					badReason = cs.State.Waiting.Reason
				}
			}
			totalC := len(p.Spec.Containers)
			if p.Status.Phase == "Running" && readyC == totalC {
				running++
			} else if p.Status.Phase != "Succeeded" {
				reason := string(p.Status.Phase)
				if badReason != "" {
					reason = badReason
				}
				problemPods = append(problemPods, fmt.Sprintf("%s/%s (%s)", p.Namespace, p.Name, reason))
			}
			if isKafka {
				state := fmt.Sprintf("%s %d/%d", p.Status.Phase, readyC, totalC)
				if badReason != "" {
					state += " " + badReason
				}
				kafkaPods = append(kafkaPods, fmt.Sprintf("%s/%s=%s", p.Namespace, p.Name, state))
			}
		}
		scope := "all namespaces"
		if namespace != "" {
			scope = "namespace " + namespace
		}
		lines = append(lines, fmt.Sprintf("Pods (%s): %d/%d Running+Ready", scope, running, len(pods.Items)))
		if len(problemPods) > 0 {
			sort.Strings(problemPods)
			if len(problemPods) > 8 {
				problemPods = append(problemPods[:8], fmt.Sprintf("+%d more", len(problemPods)-8))
			}
			lines = append(lines, "Unhealthy pods: "+strings.Join(problemPods, ", "))
		} else {
			lines = append(lines, "Unhealthy pods: none")
		}
		if len(kafkaPods) > 0 {
			sort.Strings(kafkaPods)
			lines = append(lines, "Kafka/Strimzi workloads: "+strings.Join(kafkaPods, ", "))
		} else {
			lines = append(lines, "Kafka/Strimzi workloads: none deployed")
		}
		return strings.Join(lines, "\n"), nil
	}
}

// workloadEventsLogs collects recent Warning events and pod container states for an object.
func workloadEventsLogs(clients kubernetes.Interface) func(context.Context, string, string) (string, error) {
	return func(ctx context.Context, namespace, object string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_, name, ok := strings.Cut(object, "/")
		if !ok {
			name = object
		}
		var out []string
		if evs, err := clients.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for _, ev := range evs.Items {
				if ev.Type != "Warning" {
					continue
				}
				if strings.Contains(ev.InvolvedObject.Name, name) {
					out = append(out, fmt.Sprintf("Event[%s %s]: %s", ev.Reason, ev.InvolvedObject.Name, truncateLine(ev.Message, 160)))
				}
			}
		}
		if pods, err := clients.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for _, p := range pods.Items {
				if !strings.HasPrefix(p.Name, name) {
					continue
				}
				for _, cs := range p.Status.ContainerStatuses {
					if cs.State.Waiting != nil {
						out = append(out, fmt.Sprintf("Pod[%s/%s]: waiting=%s (%s)", p.Name, cs.Name, cs.State.Waiting.Reason, truncateLine(cs.State.Waiting.Message, 120)))
					}
				}
			}
		}
		if len(out) == 0 {
			return fmt.Sprintf("no Warning events or waiting containers for %s/%s", namespace, object), nil
		}
		if len(out) > 6 {
			out = out[:6]
		}
		return strings.Join(out, " | "), nil
	}
}

// deploymentSnapshotter captures the current container image and remediation annotation.
func deploymentSnapshotter(clients kubernetes.Interface) func(context.Context, string, string, string) (durable.WorkloadSnapshot, error) {
	return func(ctx context.Context, namespace, object, container string) (durable.WorkloadSnapshot, error) {
		kind, name, ok := strings.Cut(object, "/")
		if !ok || !strings.EqualFold(kind, "Deployment") {
			return durable.WorkloadSnapshot{}, fmt.Errorf("snapshot supports Deployment/<name>, got %q", object)
		}
		dep, err := clients.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return durable.WorkloadSnapshot{}, err
		}
		if len(dep.Spec.Template.Spec.Containers) == 0 {
			return durable.WorkloadSnapshot{}, fmt.Errorf("deployment %s/%s has no containers", namespace, name)
		}
		c := dep.Spec.Template.Spec.Containers[0]
		if container != "" {
			found := false
			for _, cand := range dep.Spec.Template.Spec.Containers {
				if cand.Name == container {
					c = cand
					found = true
					break
				}
			}
			if !found {
				return durable.WorkloadSnapshot{}, fmt.Errorf("container %q not found in deployment %s/%s", container, namespace, name)
			}
		}
		return durable.WorkloadSnapshot{
			Namespace:        namespace,
			Object:           "Deployment/" + name,
			Container:        c.Name,
			PreviousImage:    c.Image,
			PreviousAnnotVal: dep.Annotations[kafkaRemediationAnnotation],
		}, nil
	}
}

func deploymentImagePatcher(clients kubernetes.Interface) func(context.Context, durable.WorkloadSnapshot, string, string) error {
	return func(ctx context.Context, snap durable.WorkloadSnapshot, targetImage, wfID string) error {
		_, name, _ := strings.Cut(snap.Object, "/")
		patch, err := json.Marshal(map[string]any{
			"metadata": map[string]any{
				"annotations": map[string]any{kafkaRemediationAnnotation: wfID},
			},
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []map[string]any{
							{"name": snap.Container, "image": targetImage},
						},
					},
				},
			},
		})
		if err != nil {
			return err
		}
		_, err = clients.AppsV1().Deployments(snap.Namespace).Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
		return err
	}
}

func deploymentImageRollback(clients kubernetes.Interface) func(context.Context, durable.WorkloadSnapshot, string) error {
	return func(ctx context.Context, snap durable.WorkloadSnapshot, _ string) error {
		_, name, _ := strings.Cut(snap.Object, "/")
		patch, err := json.Marshal(map[string]any{
			"spec": map[string]any{
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []map[string]any{
							{"name": snap.Container, "image": snap.PreviousImage},
						},
					},
				},
			},
		})
		if err != nil {
			return err
		}
		_, err = clients.AppsV1().Deployments(snap.Namespace).Patch(ctx, name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
		return err
	}
}

func deploymentAnnotationRollback(clients kubernetes.Interface) func(context.Context, durable.WorkloadSnapshot, string) error {
	return func(ctx context.Context, snap durable.WorkloadSnapshot, _ string) error {
		_, name, _ := strings.Cut(snap.Object, "/")
		var val any = nil
		if snap.PreviousAnnotVal != "" {
			val = snap.PreviousAnnotVal
		}
		patch, err := json.Marshal(map[string]any{
			"metadata": map[string]any{
				"annotations": map[string]any{kafkaRemediationAnnotation: val},
			},
		})
		if err != nil {
			return err
		}
		_, err = clients.AppsV1().Deployments(snap.Namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
		return err
	}
}
