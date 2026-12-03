package coldchain

import (
	"fmt"
	"sort"
)

// Planner owns a scenario, a monotonically increasing version, and the
// committed (already-loaded) allocations that later planning must not move.
//
// All exported mutations go through atomic checks:
//   - a single operation is applied only if it validates against current
//     state, and a failed operation changes nothing;
//   - a bundle carries a base version, is fully validated against a clone,
//     and is either applied completely or not at all.
//
// Mutations are not safe for concurrent use; callers must serialize them.
type Planner struct {
	sc      Scenario
	version int64
	// pinned[lane][parcelID] is the immutable loaded allocation.
	pinned map[string]map[string]Allocation
}

// NewPlanner normalizes and stores a scenario at version 0.
func NewPlanner(s Scenario) (*Planner, error) {
	norm, err := s.Normalize()
	if err != nil {
		return nil, err
	}
	return &Planner{sc: norm, version: 0, pinned: map[string]map[string]Allocation{}}, nil
}

// Version returns the current state version.
func (p *Planner) Version() int64 { return p.version }

// Scenario returns a deep copy of the current scenario.
func (p *Planner) Scenario() Scenario { return cloneScenario(p.sc) }

func cloneScenario(s Scenario) Scenario {
	out := s
	out.Lanes = make([]Lane, len(s.Lanes))
	for i, l := range s.Lanes {
		out.Lanes[i] = cloneLane(l)
	}
	if len(s.Route) > 0 {
		out.Route = append([]string(nil), s.Route...)
		out.Segments = append([]Segment(nil), s.Segments...)
		out.Trips = cloneTrips(s.Trips)
		out.Parcels = cloneParcels(s.Parcels)
	}
	return out
}

func cloneLane(l Lane) Lane {
	out := l
	out.Route = append([]string(nil), l.Route...)
	out.Segments = append([]Segment(nil), l.Segments...)
	out.Trips = cloneTrips(l.Trips)
	out.Parcels = cloneParcels(l.Parcels)
	return out
}

func cloneTrips(tr []Trip) []Trip {
	if len(tr) == 0 {
		return nil
	}
	out := make([]Trip, len(tr))
	for i, t := range tr {
		out[i] = t
		if len(t.Delay) > 0 {
			out[i].Delay = append([]int(nil), t.Delay...)
		}
	}
	return out
}

func cloneParcels(ps []Parcel) []Parcel {
	if len(ps) == 0 {
		return nil
	}
	out := make([]Parcel, len(ps))
	for i, p := range ps {
		out[i] = p
		if p.TransferAllowed.Hubs != nil {
			out[i].TransferAllowed.Hubs = append([]string(nil), p.TransferAllowed.Hubs...)
		}
	}
	return out
}

func clonePinned(pi map[string]map[string]Allocation) map[string]map[string]Allocation {
	out := make(map[string]map[string]Allocation, len(pi))
	for lane, m := range pi {
		lm := make(map[string]Allocation, len(m))
		for id, a := range m {
			lm[id] = Allocation{
				Parcel: a.Parcel, Handler: a.Handler, Legs: cloneLegs(a.Legs),
				ReadyAt: a.ReadyAt, ArriveAt: a.ArriveAt, DueAt: a.DueAt, Hub: a.Hub,
			}
		}
		out[lane] = lm
	}
	return out
}

// lanePin returns the pinned map for a lane, creating it if needed.
func (p *Planner) lanePin(lane string) map[string]Allocation {
	m := p.pinned[lane]
	if m == nil {
		m = map[string]Allocation{}
		p.pinned[lane] = m
	}
	return m
}

// Pinned returns the committed allocation of a parcel, if any.
func (p *Planner) Pinned(lane, parcelID string) (Allocation, bool) {
	a, ok := p.pinned[lane][parcelID]
	return a, ok
}

// Dispatch registers a parcel as loaded on its earliest-arrival optimal
// allocation, considering committed parcels and the current scenario. If no
// feasible allocation exists the dispatch is refused and state is unchanged.
//
// Registered parcels are pinned: later changes (trip delays, other
// dispatches, cancels) can invalidate the batch but can never move a loaded
// parcel.
func (p *Planner) Dispatch(lane, parcelID string) (Allocation, error) {
	l, ok := p.sc.LaneByName(lane)
	if !ok {
		return Allocation{}, fmt.Errorf("unknown lane %q", lane)
	}
	pa, ok := l.ParcelByID(parcelID)
	if !ok {
		return Allocation{}, fmt.Errorf("lane %q has no parcel %q", lane, parcelID)
	}
	pin := p.lanePin(lane)
	if _, already := pin[parcelID]; already {
		return Allocation{}, fmt.Errorf("parcel %q is already dispatched", parcelID)
	}

	m := newLaneModel(l)
	parcels := workingParcels(l, pin, []Parcel{*pa})
	out := solveLane(m, parcels, pin, solveMode{useCapacity: true, useTiming: true})
	if !out.feasible {
		if out.pinnedParcel != "" {
			return Allocation{}, fmt.Errorf("dispatch refused: committed parcel %q is no longer feasible: %s",
				out.pinnedParcel, out.pinnedReason)
		}
		return Allocation{}, fmt.Errorf("dispatch refused: parcel %q has no feasible allocation under current committed load", parcelID)
	}
	chosen, ok := out.chosen[parcelID]
	if !ok {
		return Allocation{}, fmt.Errorf("dispatch refused: parcel %q could not be placed", parcelID)
	}
	a := Allocation{
		Parcel: parcelID, Handler: chosen.handler, Legs: cloneLegs(chosen.legs),
		ReadyAt: chosen.readyAt, ArriveAt: chosen.arrive, DueAt: pa.Due.Min, Hub: chosen.hub,
	}
	pin[parcelID] = a
	p.version++
	return a, nil
}

// Cancel removes a dispatch registration. It is idempotent only in the sense
// that cancelling an unregistered parcel is an error rather than a silent
// no-op. Cancelling never moves other loaded parcels.
func (p *Planner) Cancel(lane, parcelID string) error {
	if _, ok := p.sc.LaneByName(lane); !ok {
		return fmt.Errorf("unknown lane %q", lane)
	}
	pin := p.pinned[lane]
	if _, ok := pin[parcelID]; !ok {
		return fmt.Errorf("lane %q parcel %q is not dispatched", lane, parcelID)
	}
	delete(pin, parcelID)
	p.version++
	return nil
}

// SetTrip upserts a trip on a lane. An existing trip is replaced only if the
// committed parcels remain feasible under the new timetable; otherwise the
// change is rejected and state is unchanged.
func (p *Planner) SetTrip(lane string, trip Trip) error {
	next := cloneScenario(p.sc)
	l, ok := next.LaneByName(lane)
	if !ok {
		return fmt.Errorf("unknown lane %q", lane)
	}
	upsertTrip(l, trip)
	norm, err := next.Normalize()
	if err != nil {
		return err
	}
	if err := checkPinnedFeasible(norm.LaneByNameMust(lane), p.pinned[lane]); err != nil {
		return err
	}
	p.sc = norm
	p.version++
	return nil
}

// RemoveTrip removes a trip, refusing if any committed parcel uses it.
func (p *Planner) RemoveTrip(lane, tripID string) error {
	l, ok := p.sc.LaneByName(lane)
	if !ok {
		return fmt.Errorf("unknown lane %q", lane)
	}
	if _, ok := l.TripByID(tripID); !ok {
		return fmt.Errorf("lane %q has no trip %q", lane, tripID)
	}
	for id, a := range p.pinned[lane] {
		for _, leg := range a.Legs {
			if leg.Trip == tripID {
				return fmt.Errorf("cannot remove trip %q: committed parcel %q is loaded on it", tripID, id)
			}
		}
	}
	next := cloneScenario(p.sc)
	nl := next.LaneByNameMust(lane)
	trimmed := nl.Trips[:0]
	for _, t := range nl.Trips {
		if t.ID != tripID {
			trimmed = append(trimmed, t)
		}
	}
	nl.Trips = trimmed
	norm, err := next.Normalize()
	if err != nil {
		return err
	}
	p.sc = norm
	p.version++
	return nil
}

func upsertTrip(l *Lane, trip Trip) {
	for i := range l.Trips {
		if l.Trips[i].ID == trip.ID {
			l.Trips[i] = trip
			return
		}
	}
	l.Trips = append(l.Trips, trip)
}

// LaneByNameMust is used only after a successful existence lookup.
func (s *Scenario) LaneByNameMust(name string) *Lane {
	l, ok := s.LaneByName(name)
	if !ok {
		panic("lane unexpectedly missing: " + name)
	}
	return l
}

// checkPinnedFeasible re-validates every pinned allocation against the current
// lane without moving anything.
func checkPinnedFeasible(l *Lane, pin map[string]Allocation) error {
	if len(pin) == 0 {
		return nil
	}
	m := newLaneModel(l)
	var parcels []Parcel
	for id := range pin {
		pa, ok := l.ParcelByID(id)
		if !ok {
			return fmt.Errorf("committed parcel %q is no longer registered", id)
		}
		parcels = append(parcels, *pa)
	}
	sortParcelsByID(parcels)
	out := solveLane(m, parcels, pin, solveMode{useCapacity: true, useTiming: true})
	if !out.feasible {
		if out.pinnedParcel != "" {
			return fmt.Errorf("committed parcel %q is no longer feasible: %s", out.pinnedParcel, out.pinnedReason)
		}
		return fmt.Errorf("committed parcels are no longer jointly feasible")
	}
	return nil
}

func sortParcelsByID(ps []Parcel) {
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID < ps[j].ID })
}

// workingParcels returns selected parcels plus every pinned parcel of the
// lane that is not already selected. Pinned parcels must be visible to
// capacity accounting even when the caller only asks about one parcel.
func workingParcels(l *Lane, pin map[string]Allocation, selected []Parcel) []Parcel {
	have := map[string]bool{}
	for _, p := range selected {
		have[p.ID] = true
	}
	// Registration order first, then any pinned parcel not registered
	// (impossible by construction, but kept deterministic if it happens).
	out := append([]Parcel(nil), selected...)
	for _, p := range l.Parcels {
		if _, isPin := pin[p.ID]; isPin && !have[p.ID] {
			out = append(out, p)
			have[p.ID] = true
		}
	}
	return out
}
