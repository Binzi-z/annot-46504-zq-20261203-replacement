package coldchain

import (
	"os"
	"testing"
)

func TestSampleScenario(t *testing.T) {
	raw, err := os.ReadFile("task/sample.json")
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	sc, err := ParseScenario(raw)
	if err != nil {
		t.Fatalf("parse sample: %v", err)
	}
	if len(sc.Lanes) != 1 {
		t.Fatalf("expected 1 lane, got %d", len(sc.Lanes))
	}
	p, err := NewPlanner(sc)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := p.Feasibility(sc.Lanes[0].Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Sample: A->B travel 5, B->C travel 7, due 14, one parcel.
	// Direct arrives C at 12, within due 14, so it must be feasible.
	if !plan.Feasible {
		t.Fatalf("sample should be feasible, got %+v", plan.Conflicts)
	}
	if len(plan.Parcels) != 1 || plan.Parcels[0].ArriveAt != 12 {
		t.Fatalf("expected p1 arrival 12, got %+v", plan.Parcels)
	}
	if plan.Parcels[0].Handler != HandlerDirect {
		t.Fatalf("expected direct handling, got %q", plan.Parcels[0].Handler)
	}
}
