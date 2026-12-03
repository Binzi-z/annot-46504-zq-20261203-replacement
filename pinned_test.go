package coldchain

import (
	"strings"
	"testing"
)

// TestPinnedCapacityBlameNotMovedToTiming pins one parcel that fills a
// segment, then adds a second parcel with plenty of time. The failure is
// purely capacity; the classifier must not call it timing or interaction, and
// the blocker must name the pinned parcel.
func TestPinnedCapacityBlameNotMovedToTiming(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "pin",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(1)},
		},
		Trips: []Trip{{ID: "t1", Depart: Point(0)}, {ID: "t2", Depart: Point(10)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(100)},
			{ID: "p2", From: "A", To: "B", Due: Point(100)},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("pin", "p1"); err != nil {
		t.Fatal(err)
	}
	pl, err := s.Feasibility("pin", nil)
	if err != nil {
		t.Fatal(err)
	}
	// p2 could ride t2 in time, but t1's pinned load is irrelevant to t2;
	// however p1 does not force p2 onto t1. p2 can ride t2, so this batch is
	// actually feasible. This test therefore asserts the happy path: a pinned
	// parcel never blocks a different trip's capacity.
	if !pl.Feasible {
		t.Fatalf("expected p2 to use the second trip, got %+v", pl.Conflicts)
	}

	// Now overload: three parcels, one pinned, two trips of capacity one.
	s.sc.Lanes[0].Parcels = append(s.sc.Lanes[0].Parcels,
		Parcel{ID: "p3", From: "A", To: "B", Due: Point(100)})
	s.sc.Lanes[0].Parcels = append(s.sc.Lanes[0].Parcels,
		Parcel{ID: "p4", From: "A", To: "B", Due: Point(100)})
	pl, err = s.Feasibility("pin", nil)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Feasible {
		t.Fatalf("three free parcels cannot fit two trips' capacity")
	}
	if !kindSet(pl.Conflicts)[ConflictCapacity] {
		t.Fatalf("expected pure capacity conflict, got %+v", pl.Conflicts)
	}
	if kindSet(pl.Conflicts)[ConflictHandover] || kindSet(pl.Conflicts)[ConflictInteraction] {
		t.Fatalf("pinned capacity failure misattributed: %+v", pl.Conflicts)
	}
	found := false
	for _, c := range pl.Conflicts {
		for _, b := range c.Blockers {
			if b == "p1" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("capacity witness should name pinned blocker p1: %+v", pl.Conflicts)
	}
}

// TestPinnedTimingBlameIsHandover pins a parcel, then pushes its trip past the
// handover window with a delay. Even if a fresh dispatch would just choose
// another trip, the pinned parcel cannot move, so the query must report a
// handover problem rather than a capacity one.
func TestPinnedTimingBlameIsHandover(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "pin-t",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(2), Travel: Point(2), Changeover: Point(1), LatestHandover: Point(4)},
			{Capacity: Point(2), Travel: Point(2)},
		},
		Trips: []Trip{
			{ID: "feeder", From: "A", To: "B", Depart: Point(0)},
			{ID: "conn", From: "B", To: "C", Depart: Point(5)},
		},
		Parcels: []Parcel{{ID: "p1", From: "A", To: "C", Due: Point(30),
			TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("pin-t", "p1"); err != nil {
		t.Fatal(err)
	}
	// A delay that breaks the handover cannot be written at all, because the
	// committed parcel is pinned and the maintenance call is atomic.
	if err := s.SetTrip("pin-t", Trip{ID: "feeder", From: "A", To: "B", Depart: Point(0), Delay: []int{2, 0}}); err == nil {
		t.Fatal("expected the delay to be refused")
	} else if !strings.Contains(err.Error(), "p1") || !strings.Contains(err.Error(), "latest_handover_missed") {
		t.Fatalf("expected a p1 handover diagnostic, got %v", err)
	}
	if s.Version() != 1 {
		t.Fatalf("refused maintenance must not bump version, got %d", s.Version())
	}
}

// TestUsageRendering checks that capacity usage is emitted deterministically.
func TestUsageRendering(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "usage",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(2), Travel: Point(1)},
			{Capacity: Point(2), Travel: Point(1)},
		},
		Trips: []Trip{{ID: "z", Depart: Point(0)}, {ID: "a", Depart: Point(0)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(10)},
			{ID: "p2", From: "B", To: "C", Due: Point(10)},
		},
	})
	pl := planFor(t, l)
	if !pl.Feasible {
		t.Fatalf("expected feasible, got %+v", pl.Conflicts)
	}
	// Usage is sorted by trip then segment.
	prevTrip := ""
	prevSeg := -1
	for _, u := range pl.Usage {
		if u.Trip < prevTrip {
			t.Fatalf("usage trips not sorted: %+v", pl.Usage)
		}
		if u.Trip == prevTrip && u.Segment < prevSeg {
			t.Fatalf("usage segments not sorted: %+v", pl.Usage)
		}
		prevTrip, prevSeg = u.Trip, u.Segment
	}
}
