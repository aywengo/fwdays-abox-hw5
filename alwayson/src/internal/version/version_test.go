package version

import (
	"runtime"
	"testing"
)

func TestCurrentDefaults(t *testing.T) {
	info := Current("trial", "https://k8s.example")
	if info.Version != "dev" || info.Commit != "unknown" {
		t.Fatalf("defaults: %+v", info)
	}
	if info.GoVersion != runtime.Version() {
		t.Fatalf("goVersion = %s", info.GoVersion)
	}
	if info.KubeContext != "trial" || info.APIServer != "https://k8s.example" {
		t.Fatalf("cluster: %+v", info)
	}
}
