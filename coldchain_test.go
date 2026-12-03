package coldchain

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// ---------- independent brute-force reference ----------

// refTrip computes worst-case arrivals for a trip, independent of solver.go.
func refArrivals(l Lane, tr Trip) []int {
	arr := make([]int, len(l.Route))
	for i := range arr {
		arr[i] = MaxTime
	}
	from, to := tr.FromIdx, tr.ToIdx
	arr[from] = tr.Depart.Min
	for i := from; i < to; i++ {
		d := 0
		if len(tr.Delay) > 0 {
			d = tr.Delay[i]
		}
		arr[i+1] = arr[i] + l.Segments[i].Travel.Max + d
	}
	return arr
}

type refOption struct {
	handler string
	hub     int
	trips   []string
	segs    map[segKey]bool
	// loadAt/arriveAt used only for timing checks.
	ok     bool
	reason string
}

// refOptions enumerates direct and single-transfer itineraries from scratch.
func refOptions(l Lane, p Parcel, useTiming bool) []refOption {
	fromIdx, _ := l.StopIndex(p.From)
	toIdx, _ := l.StopIndex(p.To)
	ready, due := 0, MaxTime
	if useTiming {
		ready = p.Release.Max
		due = p.Due.Min
	}
	var out []refOption
	for _, tr := range l.Trips {
		// Direct requires one trip covering the whole span.
		if !(tr.FromIdx <= fromIdx && toIdx <= tr.ToIdx) {
			continue
		}
		arr := refArrivals(l, tr)
		load, ar := arr[fromIdx], arr[toIdx]
		o := refOption{handler: HandlerDirect, trips: []string{tr.ID}, segs: map[segKey]bool{}}
		for s := fromIdx; s < toIdx; s++ {
			o.segs[segKey{tr.ID, s}] = true
		}
		o.ok = true
		if useTiming {
			if ready > load {
				o.ok, o.reason = false, ReasonReleaseMissed
			} else if ar > due {
				o.ok, o.reason = false, ReasonDueMissed
			}
		}
		out = append(out, o)
	}
	var hubs []int
	if p.TransferAllowed.Allowed {
		if !p.TransferAllowed.Explicit {
			for i := fromIdx + 1; i < toIdx; i++ {
				hubs = append(hubs, i)
			}
		} else {
			for _, name := range p.TransferAllowed.Hubs {
				if idx, ok := l.StopIndex(name); ok {
					hubs = append(hubs, idx)
				}
			}
		}
	}
	sort.Ints(hubs)
	for _, hub := range hubs {
		for _, t1 := range l.Trips {
			if !(t1.FromIdx <= fromIdx && hub <= t1.ToIdx) {
				continue
			}
			a1 := refArrivals(l, t1)
			handover := a1[hub] + l.Segments[hub-1].Changeover.Max
			latest := l.Segments[hub-1].LatestHandover.Min
			for _, t2 := range l.Trips {
				if t1.ID == t2.ID {
					continue
				}
				if !(t2.FromIdx <= hub && toIdx <= t2.ToIdx) {
					continue
				}
				a2 := refArrivals(l, t2)
				o := refOption{handler: HandlerTransfer, hub: hub,
					trips: []string{t1.ID, t2.ID}, segs: map[segKey]bool{}}
				for s := fromIdx; s < hub; s++ {
					o.segs[segKey{t1.ID, s}] = true
				}
				for s := hub; s < toIdx; s++ {
					o.segs[segKey{t2.ID, s}] = true
				}
				o.ok = true
				if useTiming {
					switch {
					case ready > a1[fromIdx]:
						o.ok, o.reason = false, ReasonReleaseMissed
					case handover > latest:
						o.ok, o.reason = false, ReasonLatestHandover
					case a2[hub] < handover:
						o.ok, o.reason = false, ReasonNoConnection
					case a2[toIdx] > due:
						o.ok, o.reason = false, ReasonDueMissed
					}
				}
				out = append(out, o)
			}
		}
	}
	return out
}

// refSolve fully enumerates assignments. Modes select the same relaxations
// the classifier is supposed to use.
func refSolve(l Lane, parcels []Parcel, pinned map[string]Allocation, useCap, useTiming bool) (bool, map[string]refOption) {
	free := []Parcel{}
	usage := map[segKey]int{}
	for _, p := range parcels {
		if a, ok := pinned[p.ID]; ok {
			// Book the pinned allocation exactly.
			for _, leg := range a.Legs {
				for s := leg.FromIdx; s < leg.ToIdx; s++ {
					usage[segKey{leg.Trip, s}] += unitsOf(p)
				}
			}
			continue
		}
		free = append(free, p)
	}
	if useCap {
		for k, v := range usage {
			if v > l.Segments[k.seg].Capacity.Min {
				return false, nil
			}
		}
	}
	var dfs func(idx int, chosen map[string]refOption) (bool, map[string]refOption)
	dfs = func(idx int, chosen map[string]refOption) (bool, map[string]refOption) {
		if idx == len(free) {
			return true, chosen
		}
		p := free[idx]
		for _, o := range refOptions(l, p, useTiming) {
			if !o.ok {
				continue
			}
			units := unitsOf(p)
			if useCap {
				fits := true
				for k := range o.segs {
					if usage[k]+units > l.Segments[k.seg].Capacity.Min {
						fits = false
						break
					}
				}
				if !fits {
					continue
				}
			}
			for k := range o.segs {
				usage[k] += units
			}
			next := map[string]refOption{}
			for k, v := range chosen {
				next[k] = v
			}
			next[p.ID] = o
			if ok, sol := dfs(idx+1, next); ok {
				return true, sol
			}
			for k := range o.segs {
				usage[k] -= units
			}
		}
		return false, nil
	}
	return dfs(0, map[string]refOption{})
}

// refKinds derives the expected conflict family set by relaxation.
func refKinds(l Lane, parcels []Parcel, pinned map[string]Allocation) map[ConflictKind]bool {
	combined, _ := refSolve(l, parcels, pinned, true, true)
	if combined {
		return nil
	}
	timingOnly, _ := refSolve(l, parcels, nil, false, true)
	capOnly, _ := refSolve(l, parcels, nil, true, false)
	out := map[ConflictKind]bool{}
	if !timingOnly {
		out[ConflictHandover] = true
	}
	if !capOnly {
		out[ConflictCapacity] = true
	}
	if timingOnly && capOnly {
		out[ConflictInteraction] = true
	}
	return out
}

func mkLane(t *testing.T, l Lane) *Lane {
	t.Helper()
	norm, err := (&Scenario{Lanes: []Lane{l}}).Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	return &norm.Lanes[0]
}

func planFor(t *testing.T, l *Lane) Plan {
	t.Helper()
	p, err := NewPlanner(Scenario{Lanes: []Lane{*l}})
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	pl, err := p.Feasibility(l.Name, nil)
	if err != nil {
		t.Fatalf("feasibility: %v", err)
	}
	return pl
}

func kindSet(cs []Conflict) map[ConflictKind]bool {
	out := map[ConflictKind]bool{}
	for _, c := range cs {
		out[c.Kind] = true
	}
	return out
}

// checkAgainstBrute compares the solver's decision and family set with the
// independent full enumeration.
func checkAgainstBrute(t *testing.T, l *Lane) Plan {
	t.Helper()
	pl := planFor(t, l)
	brute, _ := refSolve(*l, l.Parcels, nil, true, true)
	if pl.Feasible != brute {
		t.Fatalf("feasible mismatch: solver=%v brute=%v", pl.Feasible, brute)
	}
	if brute {
		return pl
	}
	want := refKinds(*l, l.Parcels, nil)
	got := kindSet(pl.Conflicts)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("family mismatch:\n solver kinds=%v\n brute  kinds=%v\n conflicts=%+v",
			got, want, pl.Conflicts)
	}
	return pl
}

// ---------- small exhaustive examples ----------

// TestSameHubMultipleHandovers exercises several parcels transferring at the
// same hub to the same connector. The connector is the bottleneck, so the
// failure must be blamed on capacity, not timing.
func TestSameHubMultipleHandovers(t *testing.T) {
	base := Lane{
		Name:  "same-hub",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(5), Travel: Point(2), Changeover: Point(1), LatestHandover: Point(50)},
			{Capacity: Point(1), Travel: Point(2)},
		},
		// Only the connector runs A->B and B->C in sequence through B; there is
		// a single connector vehicle so all three goods race for one unit on
		// the B->C hop.
		Trips: []Trip{
			{ID: "feed", From: "A", To: "B", Depart: Point(0)}, // B at 2
			{ID: "conn", From: "B", To: "C", Depart: Point(5)}, // B->C
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(40), TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
			{ID: "p2", From: "A", To: "C", Due: Point(40), TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
			{ID: "p3", From: "A", To: "C", Due: Point(40), TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
		},
	}
	l := mkLane(t, base)
	// First confirm that transfers really are the chosen handler for a
	// feasible subset, so this test exercises the transfer path.
	one := mkLane(t, Lane{
		Name: base.Name, Route: base.Route, Segments: base.Segments, Trips: base.Trips,
		Parcels: base.Parcels[:1],
	})
	pl1 := planFor(t, one)
	if !pl1.Feasible || pl1.Parcels[0].Handler != HandlerTransfer || pl1.Parcels[0].Hub != "B" {
		t.Fatalf("expected a single parcel to transfer at B, got feasible=%v %+v", pl1.Feasible, pl1.Parcels)
	}

	// All three together cannot fit the single-unit connector hop.
	pl := checkAgainstBrute(t, l)
	if pl.Feasible {
		t.Fatalf("expected infeasible")
	}
	if !kindSet(pl.Conflicts)[ConflictCapacity] {
		t.Fatalf("expected capacity_shortage, got %+v", pl.Conflicts)
	}
	if kindSet(pl.Conflicts)[ConflictHandover] || kindSet(pl.Conflicts)[ConflictInteraction] {
		t.Fatalf("same-hub contention misattributed: %+v", pl.Conflicts)
	}
}

// TestInteractionOnly verifies a batch that each family alone can carry but
// whose combination cannot: two parcels each fit timing only on the early
// trip, but that trip holds one unit per segment.
func TestInteractionOnly(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "interaction",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(3)},
			{Capacity: Point(1), Travel: Point(5)},
		},
		Trips: []Trip{
			{ID: "early", Depart: Point(0)}, // A0 B3 C8
			{ID: "late", Depart: Point(4)},  // A4 B7 C12
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(8)},
			{ID: "p2", From: "A", To: "C", Due: Point(8)},
		},
	})
	pl := checkAgainstBrute(t, l)
	if pl.Feasible {
		t.Fatalf("expected infeasible")
	}
	got := kindSet(pl.Conflicts)
	if got[ConflictCapacity] || got[ConflictHandover] {
		t.Fatalf("interaction misclassified as a single family: %+v", pl.Conflicts)
	}
	if !got[ConflictInteraction] {
		t.Fatalf("expected interaction, got %+v", pl.Conflicts)
	}
	for _, c := range pl.Conflicts {
		if c.Kind == ConflictInteraction {
			if c.Trip != "early" || len(c.Blockers) == 0 {
				t.Fatalf("interaction witness lacks trip/blockers: %+v", c)
			}
		}
	}
}

// TestCapacityOnly verifies pure overload is never blamed on timing.
func TestCapacityOnly(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "cap",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(2)},
		},
		Trips: []Trip{{ID: "t1", Depart: Point(0)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(100)},
			{ID: "p2", From: "A", To: "B", Due: Point(100)},
		},
	})
	pl := checkAgainstBrute(t, l)
	if !kindSet(pl.Conflicts)[ConflictCapacity] {
		t.Fatalf("expected capacity_shortage, got %+v", pl.Conflicts)
	}
	if kindSet(pl.Conflicts)[ConflictHandover] || kindSet(pl.Conflicts)[ConflictInteraction] {
		t.Fatalf("pure capacity misclassified: %+v", pl.Conflicts)
	}
}

// TestHandoverTooLate verifies pure timing is never blamed on capacity.
func TestHandoverTooLate(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "timing",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(5), Travel: Point(4), Changeover: Point(1), LatestHandover: Point(3)},
			{Capacity: Point(5), Travel: Point(8)},
		},
		Trips: []Trip{
			{ID: "slow", Depart: Point(0)}, // A0 B4 C12
			{ID: "fast", Depart: Point(0)}, // A0 B2 C6 (same as slow here on seg0)
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(5),
				TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
		},
	})
	pl := checkAgainstBrute(t, l)
	if !kindSet(pl.Conflicts)[ConflictHandover] {
		t.Fatalf("expected handover_shortage, got %+v", pl.Conflicts)
	}
	if kindSet(pl.Conflicts)[ConflictCapacity] || kindSet(pl.Conflicts)[ConflictInteraction] {
		t.Fatalf("pure timing misclassified: %+v", pl.Conflicts)
	}
}

// TestRearLaneDoesNotWidenScope adds a far-away unrelated lane and shows the
// local query's scope and constraint count are unchanged.
func TestRearLaneDoesNotWidenScope(t *testing.T) {
	main := Lane{
		Name:  "main",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(3)},
			{Capacity: Point(1), Travel: Point(5)},
		},
		Trips:   []Trip{{ID: "early", Depart: Point(0)}, {ID: "late", Depart: Point(4)}},
		Parcels: []Parcel{{ID: "p1", From: "A", To: "C", Due: Point(8)}},
	}
	single, err := NewPlanner(Scenario{Lanes: []Lane{main}})
	if err != nil {
		t.Fatal(err)
	}
	base, err := single.Feasibility("main", nil)
	if err != nil {
		t.Fatal(err)
	}

	rear := Lane{
		Name:  "rear",
		Route: []string{"X", "Y", "Z", "W"},
		Segments: []Segment{
			{Capacity: Point(10), Travel: Point(9)},
			{Capacity: Point(10), Travel: Point(9)},
			{Capacity: Point(10), Travel: Point(9)},
		},
		Trips:   []Trip{{ID: "r1", Depart: Point(0)}, {ID: "r2", Depart: Point(50)}},
		Parcels: []Parcel{{ID: "q1", From: "X", To: "W", Due: Point(100)}},
	}
	pair, err := NewPlanner(Scenario{Lanes: []Lane{main, rear}})
	if err != nil {
		t.Fatal(err)
	}
	withRear, err := pair.Feasibility("main", nil)
	if err != nil {
		t.Fatal(err)
	}

	if base.Scope.Constraints != withRear.Scope.Constraints {
		t.Fatalf("constraint count changed with rear lane: %d vs %d",
			base.Scope.Constraints, withRear.Scope.Constraints)
	}
	if !reflect.DeepEqual(base.Scope, withRear.Scope) {
		t.Fatalf("scope changed:\n without=%+v\n with   =%+v", base.Scope, withRear.Scope)
	}
	if !reflect.DeepEqual(base.Parcels, withRear.Parcels) {
		t.Fatalf("deterministic itinerary changed by rear lane")
	}
	if len(withRear.Scope.Trips) != 2 || len(withRear.Scope.Segments) != 2 {
		t.Fatalf("local scope leaked rear lane: %+v", withRear.Scope)
	}
}

// TestDeterministicItinerary asserts byte-identical output across runs and
// that the earliest arrival is chosen with a stable tie-break.
func TestDeterministicItinerary(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "det",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(3), Travel: Point(2), Changeover: Point(1), LatestHandover: Point(50)},
			{Capacity: Point(3), Travel: Point(2)},
		},
		Trips: []Trip{{ID: "z", Depart: Point(0)}, {ID: "a", Depart: Point(0)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(50)},
			{ID: "p2", From: "A", To: "C", Due: Point(50),
				TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
		},
	})
	first := planFor(t, l)
	second := planFor(t, l)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		t.Fatalf("non-deterministic plan:\n%s\n%s", a, b)
	}
	// Trip ids are equal length and "a" sorts before "z": direct must pick "a".
	for _, al := range first.Parcels {
		if al.Parcel == "p1" && al.Legs[0].Trip != "a" {
			t.Fatalf("expected deterministic trip a, got %q", al.Legs[0].Trip)
		}
	}
}

// ---------- planner: dispatch, cancel, delay, atomic batches ----------

func TestDispatchCancelAndDelayPropagation(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "d",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(2), Travel: Point(2), Changeover: Point(1), LatestHandover: Point(4)},
			{Capacity: Point(2), Travel: Point(2)},
		},
		// t1 only runs A->B; t2 only runs B->C. The parcel must transfer.
		Trips: []Trip{
			{ID: "t1", From: "A", To: "B", Depart: Point(0)}, // arrives B at 2
			{ID: "t2", From: "B", To: "C", Depart: Point(5)}, // boards B at 5
		},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "C", Due: Point(20),
				TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("d", "p1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Pinned("d", "p1"); !ok {
		t.Fatal("expected p1 pinned after dispatch")
	}
	// Dispatch is not repeatable and does not move a loaded parcel.
	if _, err := s.Dispatch("d", "p1"); err == nil {
		t.Fatal("expected duplicate dispatch to fail")
	}
	// Delay on t1 segment 0 by 3 pushes its B arrival from 2 to 5, so the
	// handover (5 + 1 = 6) misses the latest window 4. The committed parcel
	// is pinned, so this change must be refused wholesale.
	if err := s.SetTrip("d", Trip{ID: "t1", From: "A", To: "B", Depart: Point(0), Delay: []int{3, 0}}); err == nil {
		t.Fatal("expected delayed trip to be rejected against a pinned parcel")
	}
	// Version only moved for the successful dispatch.
	if s.Version() != 1 {
		t.Fatalf("expected version 1, got %d", s.Version())
	}
	if err := s.Cancel("d", "p1"); err != nil {
		t.Fatal(err)
	}
	if s.Version() != 2 {
		t.Fatalf("expected version 2, got %d", s.Version())
	}
	// With nothing pinned, the delayed timetable is now structurally
	// acceptable to write, but the feasibility query must report the missed
	// handover rather than silently "succeeding".
	if err := s.SetTrip("d", Trip{ID: "t1", From: "A", To: "B", Depart: Point(0), Delay: []int{3, 0}}); err != nil {
		t.Fatalf("expected delay accepted with nothing pinned: %v", err)
	}
	pl, err := s.Feasibility("d", nil)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Feasible || !kindSet(pl.Conflicts)[ConflictHandover] {
		t.Fatalf("expected handover conflict after delay, got feasible=%v %+v", pl.Feasible, pl.Conflicts)
	}
}

// TestConcurrentRepinVersioning covers concurrent re-dispatch: a batch based
// on a stale version is rejected whole, and a batch with one bad op applies
// none.
func TestConcurrentRepinVersioning(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "c",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(2), Travel: Point(2)},
		},
		Trips: []Trip{{ID: "t1", Depart: Point(0)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(20)},
			{ID: "p2", From: "A", To: "B", Due: Point(20)},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	// First batch dispatches both parcels from version 0.
	b1 := Batch{BaseVersion: 0, Ops: []Operation{
		{Kind: OpDispatch, Lane: "c", Parcel: "p1"},
		{Kind: OpDispatch, Lane: "c", Parcel: "p2"},
	}}
	if err := s.ApplyBatch(b1); err != nil {
		t.Fatalf("batch 1: %v", err)
	}
	if s.Version() != 1 {
		t.Fatalf("expected version 1, got %d", s.Version())
	}
	// Concurrent writer: a second batch also based on version 0 must be
	// rejected without applying anything.
	b2 := Batch{BaseVersion: 0, Ops: []Operation{
		{Kind: OpCancel, Lane: "c", Parcel: "p1"},
	}}
	if err := s.ApplyBatch(b2); err == nil {
		t.Fatal("expected stale-version batch rejection")
	} else if _, ok := err.(ErrVersionConflict); !ok {
		t.Fatalf("expected version conflict, got %v", err)
	}
	if _, ok := s.Pinned("c", "p1"); !ok {
		t.Fatal("stale batch must not have cancelled p1")
	}
	// A batch containing a good cancel and an impossible dispatch must apply
	// neither.
	b3 := Batch{BaseVersion: 1, Ops: []Operation{
		{Kind: OpCancel, Lane: "c", Parcel: "p2"},
		{Kind: OpDispatch, Lane: "c", Parcel: "missing"},
	}}
	if err := s.ApplyBatch(b3); err == nil {
		t.Fatal("expected batch rejection")
	}
	if s.Version() != 1 {
		t.Fatalf("rejected batch must not bump version, got %d", s.Version())
	}
	if _, ok := s.Pinned("c", "p2"); !ok {
		t.Fatal("rejected batch must not partially apply the cancel")
	}
	// A scenario-only batch bump cannot make a pinned parcel infeasible;
	// verify the version advanced exactly once for the successful batch.
	if s.Version() != 1 {
		t.Fatalf("expected version 1, got %d", s.Version())
	}
}

// TestDelayCascadesToDownstreamWindow checks that delaying the feeder leg
// pushes the handover past its window and that the full enumeration agrees.
func TestDelayCascadesToDownstreamWindow(t *testing.T) {
	base := Lane{
		Name:  "cascade",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(2), Travel: Point(2), Changeover: Point(2), LatestHandover: Point(5)},
			{Capacity: Point(2), Travel: Point(3)},
		},
		// Feeder works A->B only, connector works B->C only.
		Trips: []Trip{
			{ID: "feeder", From: "A", To: "B", Depart: Point(0)}, // B at 2
			{ID: "conn", From: "B", To: "C", Depart: Point(5)},   // board B at 5
		},
		Parcels: []Parcel{{ID: "p1", From: "A", To: "C", Due: Point(30),
			TransferAllowed: TransferPolicy{Allowed: true, Hubs: []string{"B"}, Explicit: true}}},
	}
	l := mkLane(t, base)
	checkAgainstBrute(t, l)

	// Delay the feeder by 1: B arrival 3, handover 3+2=5, exactly at the
	// latest window. Still feasible.
	plusOne := base
	plusOne.Trips = []Trip{
		{ID: "feeder", From: "A", To: "B", Depart: Point(0), Delay: []int{1, 0}},
		{ID: "conn", From: "B", To: "C", Depart: Point(5)},
	}
	one := mkLane(t, plusOne)
	if pl := planFor(t, one); !pl.Feasible {
		t.Fatalf("delay of 1 should stay inside latest handover: %+v", pl.Conflicts)
	}

	// Delay the feeder by 2: B arrival 4, handover 6 > latest 5. The single
	// connector trip cannot absorb it, so the batch cannot complete.
	plusTwo := base
	plusTwo.Trips = []Trip{
		{ID: "feeder", From: "A", To: "B", Depart: Point(0), Delay: []int{2, 0}},
		{ID: "conn", From: "B", To: "C", Depart: Point(5)},
	}
	two := mkLane(t, plusTwo)
	pl := checkAgainstBrute(t, two)
	if pl.Feasible || !kindSet(pl.Conflicts)[ConflictHandover] {
		t.Fatalf("expected handover conflict after delay, got feasible=%v %+v", pl.Feasible, pl.Conflicts)
	}
}

// TestBatchDispatchReplacement exercises a successful atomic cancel+dispatch
// that keeps capacity valid, plus a failure that would strand a pinned parcel.
func TestBatchDispatchReplacement(t *testing.T) {
	s, err := NewPlanner(Scenario{Lanes: []Lane{{
		Name:  "b",
		Route: []string{"A", "B"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(1)},
		},
		Trips: []Trip{{ID: "t1", Depart: Point(0)}},
		Parcels: []Parcel{
			{ID: "p1", From: "A", To: "B", Due: Point(10)},
			{ID: "p2", From: "A", To: "B", Due: Point(10)},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("b", "p1"); err != nil {
		t.Fatal(err)
	}
	// p2 alone would fit, but with p1 pinned capacity is full. A batch that
	// tries to cancel p1 and dispatch p2 in one unit of work must land both.
	b := Batch{BaseVersion: 1, Ops: []Operation{
		{Kind: OpCancel, Lane: "b", Parcel: "p1"},
		{Kind: OpDispatch, Lane: "b", Parcel: "p2"},
	}}
	if err := s.ApplyBatch(b); err != nil {
		t.Fatalf("atomic replacement failed: %v", err)
	}
	if _, ok := s.Pinned("b", "p1"); ok {
		t.Fatal("cancel should have landed")
	}
	if _, ok := s.Pinned("b", "p2"); !ok {
		t.Fatal("dispatch should have landed")
	}
	// Now attempt an atomic dispatch that overloads while p2 stays pinned:
	// p1 dispatch must be refused and the version must not move.
	bad := Batch{BaseVersion: 2, Ops: []Operation{
		{Kind: OpDispatch, Lane: "b", Parcel: "p1"},
	}}
	if err := s.ApplyBatch(bad); err == nil {
		t.Fatal("expected overload dispatch to be refused")
	}
	if s.Version() != 2 {
		t.Fatalf("rejected batch must not bump version, got %d", s.Version())
	}
}

// TestScopeReportsConstraints documents concrete checked counts.
func TestScopeReportsConstraints(t *testing.T) {
	l := mkLane(t, Lane{
		Name:  "scope",
		Route: []string{"A", "B", "C"},
		Segments: []Segment{
			{Capacity: Point(1), Travel: Point(3)},
			{Capacity: Point(1), Travel: Point(5)},
		},
		Trips:   []Trip{{ID: "early", Depart: Point(0)}, {ID: "late", Depart: Point(4)}},
		Parcels: []Parcel{{ID: "p1", From: "A", To: "C", Due: Point(8)}},
	})
	pl := planFor(t, l)
	if len(pl.Scope.Trips) != 2 {
		t.Fatalf("expected 2 local trips, got %+v", pl.Scope.Trips)
	}
	if v := pl.Scope.Constraints; v <= 0 {
		t.Fatalf("expected a positive constraint count, got %d", v)
	}
	fmt.Printf("scope: lane=%s trips=%v segments=%v parcels=%v constraints=%d feasible=%v\n",
		pl.Scope.Lane, pl.Scope.Trips, pl.Scope.Segments, pl.Scope.Parcels,
		pl.Scope.Constraints, pl.Feasible)
}
