package kube

import (
	"os"
	"path/filepath"
	"testing"
)

const sampleKubeconfig = `
apiVersion: v1
kind: Config
current-context: alpha
contexts:
- name: alpha
  context:
    cluster: alpha
    user: tester
- name: beta
  context:
    cluster: beta
    user: tester
clusters:
- name: alpha
  cluster:
    server: https://alpha.example:6443
- name: beta
  cluster:
    server: https://beta.example:6443
users:
- name: tester
  user:
    token: fake
`

func TestLoadRESTConfigUsesContextOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(sampleKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, info, err := LoadRESTConfig(Options{
		Kubeconfig: path,
		Context:    "beta",
		QPS:        20,
		Burst:      40,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Context != "beta" {
		t.Fatalf("context = %q, want beta", info.Context)
	}
	if cfg.Host != "https://beta.example:6443" {
		t.Fatalf("host = %q", cfg.Host)
	}
	if info.Server != cfg.Host {
		t.Fatalf("info.Server = %q, host = %q", info.Server, cfg.Host)
	}
	if cfg.QPS != 20 || cfg.Burst != 40 {
		t.Fatalf("rate limits QPS=%v Burst=%d", cfg.QPS, cfg.Burst)
	}
	if info.InCluster {
		t.Fatal("expected kubeconfig, not in-cluster")
	}
}

func TestLoadRESTConfigDefaultContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(sampleKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	_, info, err := LoadRESTConfig(Options{Kubeconfig: path})
	if err != nil {
		t.Fatal(err)
	}
	if info.Context != "alpha" {
		t.Fatalf("context = %q, want alpha (current-context)", info.Context)
	}
}

func TestLoadRESTConfigMissingExplicitPath(t *testing.T) {
	_, _, err := LoadRESTConfig(Options{Kubeconfig: filepath.Join(t.TempDir(), "missing")})
	if err == nil {
		t.Fatal("expected error for missing explicit kubeconfig")
	}
}

func TestLoadRESTConfigMasterOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(sampleKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := LoadRESTConfig(Options{
		Kubeconfig: path,
		Master:     "https://override.example:6443",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://override.example:6443" {
		t.Fatalf("host = %q", cfg.Host)
	}
}
