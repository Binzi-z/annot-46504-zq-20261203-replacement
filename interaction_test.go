package coldchain

import "testing"

// TestInteractionWithPinnedBlocker pins a parcel that fills the only
// time-feasible trip for a second parcel. Timing alone works (the second
// parcel could ride that trip), capacity alone works (it could ride the
// slower trip), but together they fail: an interaction.
func TestInteractionWithPinnedBlocker(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "pin-int",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(2)},
		},
		Trips: []Trip{
			{ID: "early", Depart: Point(0)}, // arrives B at 2, meets due 3
			{ID: "late", Depart: Point(10)}, // arrives B at 12, misses due 3
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(20)},
			{ID: "p2", From: "A", To: "B", Due: Point(3)},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	// Dispatch p1: it will take "early" (earliest arrival), consuming the
	// only unit on that trip.
	a, err := s.Dispatch("pin-int", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if a.Legs[0].Trip != "early" {
		t.Fatalf("expected p1 on early trip, got %+v", a.Legs)
	}
	// Now p2 only fits timing on "early" (due 3), which is full because p1 is
	// pinned. Capacity-only allows p2 on "late"; timing-only allows p2 on
	// "early". Combined: infeasible => interaction.
	pl, err := s.Feasibility("pin-int", nil)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Feasible {
		t.Fatalf("expected infeasibility")
	}
	got := kindSet(pl.Conflicts)
	if got[ConflictCapacity] || got[ConflictHandover] {
		t.Fatalf("expected interaction only, got %+v", pl.Conflicts)
	}
	if !got[ConflictInteraction] {
		t.Fatalf("expected interaction, got %+v", pl.Conflicts)
	}
	foundBlocker := false
	for _, c := range pl.Conflicts {
		if c.Kind != ConflictInteraction {
			continue
		}
		for _, b := range c.Blockers {
			if b == "p1" {
				foundBlocker = true
			}
		}
		if c.Trip != "early" {
			t.Fatalf("interaction should name early trip, got %+v", c)
		}
	}
	if !foundBlocker {
		t.Fatalf("interaction witness should name pinned blocker p1: %+v", pl.Conflicts)
	}
}
