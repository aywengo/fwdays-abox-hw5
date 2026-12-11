package reflection

import (
	"testing"

	"github.com/triageagent-dev/alwayson/internal/issue"
)

func TestClaimsHealthyDespiteIssues(t *testing.T) {
	snap := Snapshot{OpenIssues: []issue.Issue{{ID: "iss-1", Severity: issue.Critical, Status: issue.StatusOpen}}}
	if !claimsHealthyDespiteIssues("The workspace is currently healthy with no open issues or warning events reported.", snap) {
		t.Fatal("should reject healthy claim")
	}
	if claimsHealthyDespiteIssues("Degraded: 1 open critical issue on ate-api-server (iss-1).", snap) {
		t.Fatal("should accept factual summary")
	}
	if claimsHealthyDespiteIssues("The workspace is currently healthy.", Snapshot{}) {
		t.Fatal("no open highs: not a contradiction")
	}
}
