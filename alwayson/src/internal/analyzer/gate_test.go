package analyzer

import (
	"testing"

	"github.com/triageagent-dev/alwayson/internal/controller"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

type fakeGate struct{ action string }

func (g fakeGate) Gate(string, controller.Summary, string) (string, string, bool) {
	if g.action == "" {
		return "", "", false
	}
	return g.action, "rule-1", true
}

func TestGateSuppressSkipsIngest(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Blast: 0.9, BlastKnown: true, QN: "map//api"},
	}}
	a, _, _ := testAnalyzer(t, mem, &fakeDecider{}, Options{Gate: fakeGate{action: "suppress"}})
	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	if len(mem.types()) != 0 {
		t.Fatalf("suppressed event must not be remembered: %v", mem.types())
	}
	if len(a.Store().List()) != 0 {
		t.Fatal("suppressed event must not open an issue")
	}
}

func TestGateDowngradeRemembersOnly(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Blast: 0.9, BlastKnown: true, QN: "map//api"},
	}}
	a, ann, _ := testAnalyzer(t, mem, &fakeDecider{}, Options{Gate: fakeGate{action: "downgrade"}})
	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	if mem.countType("event") != 1 || mem.countType("issue") != 0 {
		t.Fatalf("downgrade must remember the event only: %v", mem.types())
	}
	if len(a.Store().List()) != 0 || len(ann.ids) != 0 {
		t.Fatal("downgraded event must not open or announce an issue")
	}
}

func TestNoGateHandlesNormally(t *testing.T) {
	mem := &fakeMemory{services: map[string]*xray.Service{
		"api": {Name: "api", Blast: 0.9, BlastKnown: true, QN: "map//api"},
	}}
	a, _, _ := testAnalyzer(t, mem, &fakeDecider{}, Options{})
	run(a, warning("Failed", "Pod", "ns", "api-656b49548f-fjbn6", "ErrImagePull"))
	if len(a.Store().List()) != 1 {
		t.Fatal("without rules a high-blast event opens an issue")
	}
}
