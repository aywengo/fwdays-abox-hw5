package analyzer

import (
	"testing"

	"github.com/triageagent-dev/alwayson/internal/controller"
)

func TestHeuristicResolver(t *testing.T) {
	r := HeuristicResolver{}
	cases := []struct {
		kind, name, want string
	}{
		{"Pod", "ate-api-server-656b49548f-fjbn6", "ate-api-server"},
		{"Pod", "nginx-6799fc88d8-abcde", "nginx"},
		{"Pod", "mysql-0", "mysql"},
		{"ReplicaSet", "ate-api-server-656b49548f", "ate-api-server"},
		{"Service", "ate-api-server", "ate-api-server"},
		{"Deployment", "ate-api-server", "ate-api-server"},
		{"Job", "backup-28086821", "backup"},
		{"Pod", "simple", "simple"},
	}
	for _, tc := range cases {
		got := r.Resolve(controller.Summary{
			InvolvedKind:      tc.kind,
			InvolvedName:      tc.name,
			InvolvedNamespace: "ate-system",
		})
		if got.Name != tc.want {
			t.Errorf("%s/%s: got %q, want %q", tc.kind, tc.name, got.Name, tc.want)
		}
		if got.Namespace != "ate-system" {
			t.Errorf("namespace = %q", got.Namespace)
		}
		if len(got.Candidates) == 0 {
			t.Errorf("%s/%s: no candidates", tc.kind, tc.name)
		}
	}
}
