package coldchain

import (
	"encoding/json"
	"math/rand"
	"testing"
)

func jsonBytes(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// randomLane builds a small lane whose geometry is deliberately tight so a
// meaningful fraction of instances are infeasible. Deterministic seed keeps
// the test reproducible.
func randomLane(r *rand.Rand, id int) Lane {
	stops := 3 + r.Intn(2) // 3..4 stops
	route := []string{"A", "B", "C", "D"}[:stops]
	segs := make([]Segment, stops-1)
	for i := range segs {
		capMin := 1 + r.Intn(2)
		segs[i] = Segment{
			Capacity:       Interval{Min: capMin, Max: capMin + 1},
			Travel:         Interval{Min: 1, Max: 1 + r.Intn(3)},
			Changeover:     Interval{Min: 0, Max: r.Intn(3)},
			LatestHandover: Interval{Min: r.Intn(12), Max: 12},
		}
	}
	numTrips := 1 + r.Intn(2)
	trips := make([]Trip, numTrips)
	for i := range trips {
		// Half the trips are full-route; the rest are a single sub-span so
		// transfers are forced sometimes.
		if stops > 3 && r.Intn(2) == 0 {
			f := r.Intn(stops - 1)
			t := f + 1 + r.Intn(stops-f-1)
			trips[i] = Trip{ID: string(rune('a' + i)), From: route[f], To: route[t], Depart: Point(r.Intn(8))}
		} else {
			trips[i] = Trip{ID: string(rune('a' + i)), Depart: Point(r.Intn(8))}
		}
	}
	n := 1 + r.Intn(3)
	parcels := make([]Parcel, n)
	for i := range parcels {
		from := r.Intn(stops - 1)
		to := from + 1 + r.Intn(stops-from-1)
		policy := TransferPolicy{Allowed: r.Intn(2) == 0}
		if policy.Allowed && to-from > 1 && r.Intn(2) == 0 {
			// Restrict to one named intermediate hub.
			hub := from + 1 + r.Intn(to-from-1)
			policy.Hubs = []string{route[hub]}
			policy.Explicit = true
		}
		parcels[i] = Parcel{
			ID:              string(rune('p' + i)),
			From:            route[from],
			To:              route[to],
			Due:             Point(5 + r.Intn(25)),
			Release:         Interval{Min: 0, Max: r.Intn(3)},
			TransferAllowed: policy,
			Units:           1,
		}
	}
	return Lane{Name: "rand", Route: route, Segments: segs, Trips: trips, Parcels: parcels}
}

// TestRandomizedCrossCheck compares the solver and the independent enumerator
// over many small instances, including the conflict-family classification.
func TestRandomizedCrossCheck(t *testing.T) {
	r := rand.New(rand.NewSource(12345))
	for i := 0; i < 400; i++ {
		l := randomLane(r, i)
		norm, err := (&Scenario{Lanes: []Lane{l}}).Normalize()
		if err != nil {
			continue // skip invalid random instances
		}
		ln := norm.Lanes[0]
		pl := planFor(t, &ln)
		brute, _ := refSolve(ln, ln.Parcels, nil, true, true)
		if pl.Feasible != brute {
			t.Fatalf("iter %d feasible mismatch solver=%v brute=%v lanes=%+v",
				i, pl.Feasible, brute, ln)
		}
		if brute {
			continue
		}
		want := refKinds(ln, ln.Parcels, nil)
		got := kindSet(pl.Conflicts)
		if !sameKinds(want, got) {
			t.Fatalf("iter %d family mismatch want=%v got=%v conflicts=%+v lane=%+v",
				i, want, got, pl.Conflicts, ln)
		}
	}
}

func sameKinds(a, b map[ConflictKind]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	for k := range b {
		if !a[k] {
			return false
		}
	}
	return true
}

// TestRandomizedDeterminism asserts repeated plans are byte-identical.
func TestRandomizedDeterminism(t *testing.T) {
	r := rand.New(rand.NewSource(999))
	checked := 0
	for i := 0; i < 200 && checked < 20; i++ {
		l := randomLane(r, i)
		norm, err := (&Scenario{Lanes: []Lane{l}}).Normalize()
		if err != nil {
			continue
		}
		ln := norm.Lanes[0]
		a := planFor(t, &ln)
		b := planFor(t, &ln)
		ab, _ := jsonBytes(a)
		bb, _ := jsonBytes(b)
		if ab != bb {
			t.Fatalf("non-deterministic plan on iter %d:\n%s\n%s", i, ab, bb)
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no valid random lanes")
	}
}
