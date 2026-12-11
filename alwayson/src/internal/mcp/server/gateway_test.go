package server

import (
	"testing"
)

func TestToolAllowed(t *testing.T) {
	if !ToolAllowed(nil, "anything") || !ToolAllowed([]string{}, "remember") {
		t.Fatal("empty allow list must allow every tool")
	}
	list := []string{"recall", "remember", "pods_*"}
	for _, n := range []string{"recall", "remember", "pods_list", "pods_exec"} {
		if !ToolAllowed(list, n) {
			t.Errorf("ToolAllowed(%q) = false, want true", n)
		}
	}
	for _, n := range []string{"forget", "update_code_graph", "resources_list", "recall2"} {
		if ToolAllowed(list, n) {
			t.Errorf("ToolAllowed(%q) = true, want false", n)
		}
	}
	if !ToolAllowed([]string{"*"}, "forget") {
		t.Error("bare * must allow everything")
	}
}

func TestGatewayToolAllowedPerServer(t *testing.T) {
	g := &Gateway{opts: GatewayOptions{AllowTools: map[string][]string{"xray": {"recall", "remember"}}}}
	if !g.toolAllowed("xray", "remember") || !g.toolAllowed("XRay", "recall") {
		t.Fatal("listed xray tools must pass, server name is case-insensitive")
	}
	if g.toolAllowed("xray", "forget") {
		t.Fatal("unlisted xray tool must be rejected")
	}
	if !g.toolAllowed("k8s", "pods_exec") {
		t.Fatal("a server with no entry must expose all its tools")
	}
}

func TestCheckGitHubOwner(t *testing.T) {
	allow := []string{"triageagent-dev"}
	if err := CheckGitHubOwner(map[string]any{"owner": "triageagent-dev", "repo": "alwayson"}, allow); err != nil {
		t.Fatalf("allowed owner: %v", err)
	}
	if err := CheckGitHubOwner(map[string]any{"repo": "triageagent-dev/alwayson"}, allow); err != nil {
		t.Fatalf("allowed repo: %v", err)
	}
	if err := CheckGitHubOwner(map[string]any{"url": "https://github.com/triageagent-dev/alwayson"}, allow); err != nil {
		t.Fatalf("allowed url: %v", err)
	}
	if err := CheckGitHubOwner(map[string]any{"q": "foo"}, allow); err != nil {
		t.Fatalf("no owner should pass: %v", err)
	}
	if err := CheckGitHubOwner(map[string]any{"owner": "someone-else"}, allow); err == nil {
		t.Fatal("other owner must be rejected")
	}
	if err := CheckGitHubOwner(map[string]any{"url": "https://github.com/someone-else/repo"}, allow); err == nil {
		t.Fatal("other url must be rejected")
	}
}

func TestPinKubeContext(t *testing.T) {
	want := "gke_triage-agent-dev_europe-west3-a_trial"
	out, err := PinKubeContext(map[string]any{"name": "pods"}, want)
	if err != nil || out["context"] != want {
		t.Fatalf("missing context should be filled: %v %v", out, err)
	}
	out, err = PinKubeContext(map[string]any{"context": want}, want)
	if err != nil {
		t.Fatalf("same context: %v", err)
	}
	if _, err = PinKubeContext(map[string]any{"context": "gke_gfk-eco-ops-black-9258_europe-west3_panda"}, want); err == nil {
		t.Fatal("other context must be rejected")
	}
}

func TestPinKubeContextForSchema(t *testing.T) {
	want := "alwayson"
	schemaWithoutContext := map[string]any{
		"type":       "object",
		"properties": map[string]any{"namespace": map[string]any{"type": "string"}},
	}
	out, err := PinKubeContextForSchema(map[string]any{"namespace": "default"}, want, schemaWithoutContext)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, exists := out["context"]; exists {
		t.Fatalf("context must not be injected when omitted from schema: %v", out)
	}
	if _, err := PinKubeContextForSchema(map[string]any{"context": "other"}, want, schemaWithoutContext); err == nil {
		t.Fatal("mismatched context must still be rejected")
	}
	schemaWithContext := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"context":   map[string]any{"type": "string"},
			"namespace": map[string]any{"type": "string"},
		},
	}
	out, err = PinKubeContextForSchema(map[string]any{"namespace": "default"}, want, schemaWithContext)
	if err != nil || out["context"] != want {
		t.Fatalf("context must be pinned when declared in schema: %v %v", out, err)
	}
}

func TestUpstreamToolNameRoundTrip(t *testing.T) {
	if got := UpstreamToolName("k8s", "pods_list"); got != "k8s_pods_list" {
		t.Fatalf("name = %q", got)
	}
}
