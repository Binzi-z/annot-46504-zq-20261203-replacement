package coldchain

import (
	"encoding/json"
	"testing"
)

// TestSegmentCapacitySharedAcrossOverlappingTrips checks that capacity is per
// trip and two overlapping trips really do provide more room on one segment.
func TestSegmentCapacitySharedAcrossOverlappingTrips(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "overlap",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(3)},
		},
		Trips: []Trip{
			{ID: "t1", Depart: Point(0)},
			{ID: "t2", Depart: Point(0)},
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(10)},
			{ID: "p2", From: "A", To: "B", Due: Point(10)},
		},
	})
	pl := checkAgainstBrute(t, l)
	if !pl.Feasible {
		t.Fatalf("two trips should carry two parcels, got %+v", pl.Conflicts)
	}
	// Three parcels on two 1-unit trips cannot fit.
	l.Parcels = append(l.Parcels, Parcel{ID: "p3", From: "A", To: "B", Due: Point(10), Units: 1})
	pl = checkAgainstBrute(t, l)
	if pl.Feasible || !kindSet(pl.Conflicts)[ConflictCapacity] {
		t.Fatalf("expected capacity conflict, got feasible=%v %+v", pl.Feasible, pl.Conflicts)
	}
}

// TestConcurrentRedispatchBundle models two planners racing: one applies a
// re-dispatch bundle, the other's stale bundle is rejected whole.
func TestConcurrentRedispatchBundle(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "race",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(2), Changeover: Point(1), LatestHandover: Point(7)},
			{Capacity: Point(2), Travel: Point(2)},
		},
		Trips: []Trip{
			{ID: "feeder1", From: "A", To: "B", Depart: Point(0)}, // B at 2, handover 3
			{ID: "feeder2", From: "A", To: "B", Depart: Point(2)}, // B at 4, handover 5
			{ID: "conn", From: "B", To: "C", Depart: Point(5)},    // board 5
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(20),
				TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
			{ID: "p2", From: "A", To: "C", Due: Point(20),
				TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	v0 := s.Version()
	// Bundle A: dispatch p1 and p2 together (both fit: one feeder each).
	okBundle := Batch{BaseVersion: v0, Ops: []Operation{
		{Kind: OpDispatch, Lane: "race", Parcel: "p1"},
		{Kind: OpDispatch, Lane: "race", Parcel: "p2"},
	}}
	// Bundle B: a concurrent re-dispatch also based on v0.
	staleBundle := Batch{BaseVersion: v0, Ops: []Operation{
		{Kind: OpCancel, Lane: "race", Parcel: "p1"},
	}}
	if err := s.ApplyBatch(okBundle); err != nil {
		t.Fatalf("bundle A should apply: %v", err)
	}
	if err := s.ApplyBatch(staleBundle); err == nil {
		t.Fatal("stale concurrent bundle must be rejected")
	}
	if s.Version() != v0+1 {
		t.Fatalf("version should advance once, got %d -> %d", v0, s.Version())
	}
	if a, ok := s.Pinned("race", "p1"); !ok || a.Handler != HandlerTransfer {
		t.Fatalf("p1 should be pinned as a transfer, got %+v ok=%v", a, ok)
	}
}

// TestJSONRoundTrip ensures interval encoding and decoding are stable.
func TestJSONRoundTrip(t *testing.T) {
	in := []byte(`{
	  "lanes": [{
	    "name": "rt",
	    "route": ["A","B","C"],
	    "segments": [
	      {"capacity": [1,2], "travel": [2,4], "changeover": 1, "latestHandover": [5,9]},
	      {"capacity": 3, "travel": 1}
	    ],
	    "trips": [{"id":"t1","depart":[0,2]}],
	    "parcels": [{"id":"p1","from":"A","to":"C","due":[9,11],"transferAllowed":true}]
	  }]
	}`)
	sc, err := ParseScenario(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	sc2, err := ParseScenario(out)
	if err != nil {
		t.Fatalf("re-parse marshalled scenario: %v\n%s", err, out)
	}
	if !jsonEqual(t, sc, sc2) {
		t.Fatalf("round trip changed scenario:\n%s", out)
	}
}

func jsonEqual(t *testing.T, a, b Scenario) bool {
	t.Helper()
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}
