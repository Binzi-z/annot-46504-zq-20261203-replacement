package coldchain

import (
	"fmt"
	"sort"
)

// Feasibility checks the named parcels of a lane and returns either a
// deterministic itinerary or a reviewable conflict set. Pinned parcels are
// locked to their registered allocation and never moved. An empty parcel list
// means "all parcels of the lane".
//
// The result is deterministic: parcel order, option enumeration, and conflict
// ordering are canonical, so identical inputs yield byte-identical plans.
func (p *Planner) Feasibility(lane string, parcelIDs []string) (Plan, error) {
	l, ok := p.sc.LaneByName(lane)
	if !ok {
		return Plan{}, fmt.Errorf("unknown lane %q", lane)
	}
	parcels, err := selectParcels(l, parcelIDs)
	if err != nil {
		return Plan{}, err
	}
	pinned, err := p.pinnedFor(l.Name, parcels)
	if err != nil {
		return Plan{}, err
	}
	// Committed parcels outside the selected set still occupy capacity and
	// can constrain the selected ones, so they join the working set.
	parcels = workingParcels(l, pinned, parcels)
	m := newLaneModel(l)
	return p.evaluate(l, m, parcels, pinned, true), nil
}

func selectParcels(l *Lane, ids []string) ([]Parcel, error) {
	if len(ids) == 0 {
		return append([]Parcel(nil), l.Parcels...), nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		if want[id] {
			return nil, fmt.Errorf("parcel %q requested twice", id)
		}
		want[id] = true
		if _, ok := l.ParcelByID(id); !ok {
			return nil, fmt.Errorf("lane %q has no parcel %q", l.Name, id)
		}
	}
	// Preserve registration order for determinism regardless of request order.
	out := make([]Parcel, 0, len(ids))
	for _, p := range l.Parcels {
		if want[p.ID] {
			out = append(out, p)
		}
	}
	if len(out) != len(ids) {
		return nil, fmt.Errorf("internal: selected %d of %d parcels", len(out), len(ids))
	}
	return out, nil
}

// pinnedFor returns every committed allocation of the lane. All of them
// occupy capacity, and all of them are immovable; the working set is widened
// to include them even if the caller selected only a subset.
func (p *Planner) pinnedFor(laneName string, parcels []Parcel) (map[string]Allocation, error) {
	out := map[string]Allocation{}
	for id, a := range p.pinned[laneName] {
		out[id] = a
	}
	return out, nil
}

// evaluate runs the three-family classification for one lane.
func (p *Planner) evaluate(l *Lane, m *laneModel, parcels []Parcel, pinned map[string]Allocation, wantScope bool) Plan {
	plan := Plan{Lane: l.Name}
	if wantScope {
		plan.Scope = scopeFor(l, parcels, pinned)
	}

	// Scan every parcel once to collect per-parcel timing witnesses, then
	// derive the family relaxations. The full solve is still authoritative.
	full := solveLane(m, parcels, pinned, solveMode{useCapacity: true, useTiming: true})
	plan.Scope.Constraints += full.work

	if full.feasible {
		plan.Feasible = true
		plan.Parcels = allocationsFrom(l, parcels, pinned, full.chosen)
		plan.Usage = usageFrom(l, full.usage)
		return plan
	}
	if full.pinnedParcel != "" {
		plan.Conflicts = []Conflict{{
			Kind:   ConflictHandover,
			Parcel: full.pinnedParcel,
			Reason: full.pinnedReason,
			Detail: fmt.Sprintf("pinned parcel %q violates timing: %s", full.pinnedParcel, full.pinnedReason),
		}}
		return plan
	}

	// Relaxations keep the committed allocations fixed (they are facts) but
	// disable one constraint family at a time. This is what makes the labels
	// definitions: a timing-only failure means capacity was never the cause.
	timingOnly := solveLane(m, parcels, pinned, solveMode{useCapacity: false, useTiming: true})
	capacityOnly := solveLane(m, parcels, pinned, solveMode{useCapacity: true, useTiming: false})
	plan.Scope.Constraints += timingOnly.work + capacityOnly.work

	var conflicts []Conflict
	if !timingOnly.feasible {
		conflicts = append(conflicts, timingConflicts(m, parcels, pinned, timingOnly)...)
	}
	if !capacityOnly.feasible {
		w := capacityConflicts(l, m, parcels, pinned)
		if len(w) == 0 {
			w = capacityWitness(l, m, parcels, pinned, capacityOnly)
		}
		conflicts = append(conflicts, w...)
	}
	if capacityOnly.feasible && timingOnly.feasible {
		conflicts = append(conflicts, interactionConflicts(l, m, parcels, pinned, full)...)
	}
	plan.Feasible = false
	plan.Conflicts = dedupConflicts(conflicts)
	if len(plan.Conflicts) == 0 {
		// Defensive: the combined solve failed but no family produced a
		// conflict. Surface a single reviewable interaction so callers never
		// see an empty explanation.
		plan.Conflicts = []Conflict{{
			Kind:   ConflictInteraction,
			Detail: "combined constraints are infeasible but no per-family witness was isolated",
		}}
	}
	plan.Usage = usageFrom(l, full.usage)
	return plan
}

func allocationsFrom(l *Lane, parcels []Parcel, pinned map[string]Allocation, chosen map[string]option) []Allocation {
	out := make([]Allocation, 0, len(parcels))
	for _, p := range parcels {
		if a, ok := pinned[p.ID]; ok {
			out = append(out, a)
			continue
		}
		o, ok := chosen[p.ID]
		if !ok {
			continue
		}
		out = append(out, Allocation{
			Parcel: p.ID, Handler: o.handler, Legs: cloneLegs(o.legs),
			ReadyAt: o.readyAt, ArriveAt: o.arrive, DueAt: p.Due.Min, Hub: o.hub,
		})
	}
	return out
}

func cloneLegs(in []Leg) []Leg {
	out := make([]Leg, len(in))
	copy(out, in)
	return out
}

func usageFrom(l *Lane, usage map[segKey]int) []SegmentUse {
	out := make([]SegmentUse, 0, len(usage))
	for k, v := range usage {
		if v == 0 {
			continue
		}
		out = append(out, SegmentUse{
			Trip: k.trip, Segment: k.seg,
			FromStop: l.Route[k.seg], ToStop: l.Route[k.seg+1],
			Used: v, Capacity: l.Segments[k.seg].Capacity.Min,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Trip != out[j].Trip {
			return out[i].Trip < out[j].Trip
		}
		return out[i].Segment < out[j].Segment
	})
	return out
}

// timingConflicts enumerates per-parcel reasons from the capacity-relaxed
// solve. Because capacity is unlimited there, a failure here is purely a
// timing statement.
func timingConflicts(m *laneModel, parcels []Parcel, pinned map[string]Allocation, outcome solveOutcome) []Conflict {
	var out []Conflict
	// Report every free parcel whose options all failed timing, not just the
	// first, so the conflict set is complete and reviewable. Pinned parcels
	// are checked separately by the caller's pinned-feasibility gate.
	for _, p := range parcels {
		if _, isPinned := pinned[p.ID]; isPinned {
			continue
		}
		opts := m.optionsFor(p, true, nil)
		anyOK := false
		for _, o := range opts {
			if o.ok {
				anyOK = true
				break
			}
		}
		if anyOK {
			continue
		}
		reason := firstReason(opts)
		if reason == "" {
			reason = ReasonDueMissed
		}
		seg, stop, trip := locateReason(m, p, opts, reason)
		out = append(out, Conflict{
			Kind: ConflictHandover, Parcel: p.ID, Reason: reason,
			Segment: seg, Stop: stop, Trip: trip,
			Detail: fmt.Sprintf("parcel %q has no timing-feasible handling (%s)", p.ID, reason),
		})
	}
	return out
}

func firstReason(opts []option) string {
	for _, o := range opts {
		if !o.ok {
			return o.reason
		}
	}
	return ""
}

// locateReason maps a timing failure reason back to the stop/segment that
// caused it, using the first failing option as the witness.
func locateReason(m *laneModel, p Parcel, opts []option, reason string) (int, string, string) {
	fromIdx, _ := m.lane.StopIndex(p.From)
	toIdx, _ := m.lane.StopIndex(p.To)
	var witness *option
	for i := range opts {
		if !opts[i].ok {
			witness = &opts[i]
			break
		}
	}
	if witness == nil {
		return -1, "", ""
	}
	switch reason {
	case ReasonLatestHandover:
		return witness.hubIdx - 1, witness.hub, witness.legs[0].Trip
	case ReasonNoConnection:
		return witness.hubIdx - 1, witness.hub, witness.legs[1].Trip
	case ReasonReleaseMissed:
		if fromIdx > 0 {
			return fromIdx - 1, p.From, witness.legs[0].Trip
		}
		return -1, p.From, witness.legs[0].Trip
	case ReasonDueMissed:
		if toIdx > 0 {
			return toIdx - 1, p.To, witness.legs[len(witness.legs)-1].Trip
		}
		return -1, p.To, witness.legs[len(witness.legs)-1].Trip
	}
	return -1, "", ""
}

// capacityConflicts reports segments whose total demand exceeds the summed
// guaranteed capacity of every trip that serves the segment. Capacity is a
// per-trip-per-hop resource, so a segment can absorb units across several
// trips; only a demand above that combined ceiling is a pure capacity fault.
func capacityConflicts(l *Lane, m *laneModel, parcels []Parcel, pinned map[string]Allocation) []Conflict {
	var out []Conflict
	for seg := range l.Segments {
		demand := 0
		var users []string
		for _, p := range parcels {
			fromIdx, _ := l.StopIndex(p.From)
			toIdx, _ := l.StopIndex(p.To)
			if seg >= fromIdx && seg < toIdx {
				demand += unitsOf(p)
				users = append(users, p.ID)
			}
		}
		totalCap := 0
		for _, tr := range l.Trips {
			if tr.FromIdx <= seg && seg < tr.ToIdx {
				totalCap += m.capacityOf(seg)
			}
		}
		if demand > totalCap {
			// Name the parcels that occupy the segment, and flag which of
			// them are pinned so the report is reviewable.
			sort.Strings(users)
			var blockers []string
			for _, id := range users {
				if _, isPinned := pinned[id]; isPinned {
					blockers = append(blockers, id)
				}
			}
			out = append(out, Conflict{
				Kind: ConflictCapacity, Segment: seg,
				Stop:   l.Route[seg] + "->" + l.Route[seg+1],
				Demand: demand, Capacity: totalCap, Blockers: blockers,
				Detail: fmt.Sprintf("segment %s needs %d units but only %d fit across all trips",
					l.Route[seg]+"->"+l.Route[seg+1], demand, totalCap),
			})
		}
	}
	return out
}

// capacityWitness builds a per-parcel conflict when the aggregate demand fits
// the summed segment capacity but the backtracking still fails. The failure
// snapshot names the parcel that could not be booked and the trips whose
// segments blocked it.
func capacityWitness(l *Lane, m *laneModel, parcels []Parcel, pinned map[string]Allocation, outcome solveOutcome) []Conflict {
	if outcome.failParcel == "" {
		return []Conflict{{
			Kind:   ConflictCapacity,
			Detail: "capacity alone is infeasible but no per-parcel witness was isolated",
		}}
	}
	p, ok := findParcel(parcels, outcome.failParcel)
	if !ok {
		return nil
	}
	opts := m.optionsFor(p, false, nil)
	var keys []segKey
	seen := map[segKey]bool{}
	units := unitsOf(p)
	for _, o := range opts {
		for _, k := range o.legKeys() {
			if outcome.failUsage[k]+units > m.capacityOf(k.seg) && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return []Conflict{{
			Kind:   ConflictCapacity,
			Parcel: p.ID,
			Detail: fmt.Sprintf("parcel %q fits no capacity profile", p.ID),
		}}
	}
	sortKeys(keys)
	var out []Conflict
	for _, k := range keys {
		blockers := blockersOn(k, outcome.failChosen, pinned)
		out = append(out, Conflict{
			Kind: ConflictCapacity, Parcel: p.ID, Trip: k.trip,
			Segment: k.seg, Stop: l.Route[k.seg] + "->" + l.Route[k.seg+1],
			Demand: outcome.failUsage[k] + p.Units, Capacity: m.capacityOf(k.seg),
			Blockers: blockers,
			Detail: fmt.Sprintf("trip %q segment %s is full (%d/%d) with %s, blocking parcel %q",
				k.trip, l.Route[k.seg]+"->"+l.Route[k.seg+1],
				outcome.failUsage[k], m.capacityOf(k.seg), joinIDs(blockers), p.ID),
		})
	}
	return out
}

// blockersOn lists the parcels consuming a (trip, segment), including pinned
// parcels whose allocation is fixed rather than chosen by this solve.
func blockersOn(k segKey, chosen map[string]option, pinned map[string]Allocation) []string {
	var blockers []string
	for pid, o := range chosen {
		for _, lk := range o.legKeys() {
			if lk == k {
				blockers = append(blockers, pid)
				break
			}
		}
	}
	for pid, a := range pinned {
		for _, leg := range a.Legs {
			if leg.Trip == k.trip && k.seg >= leg.FromIdx && k.seg < leg.ToIdx {
				blockers = append(blockers, pid)
				break
			}
		}
	}
	sort.Strings(blockers)
	return blockers
}

// interactionConflicts builds witnesses for the combined-only failure. It
// uses the deepest failure snapshot of the full solve: the parcel that could
// not be placed and the booked segments that blocked its feasible options.
func interactionConflicts(l *Lane, m *laneModel, parcels []Parcel, pinned map[string]Allocation, full solveOutcome) []Conflict {
	if full.failParcel == "" {
		return []Conflict{{
			Kind:   ConflictInteraction,
			Detail: "capacity and timing are jointly infeasible",
		}}
	}
	p, ok := findParcel(parcels, full.failParcel)
	if !ok {
		return nil
	}
	opts := m.optionsFor(p, true, nil)
	bAreas := map[segKey]bool{}
	units := unitsOf(p)
	for _, o := range opts {
		if !o.ok {
			continue
		}
		for _, k := range o.legKeys() {
			if full.failUsage[k]+units > m.capacityOf(k.seg) {
				bAreas[k] = true
			}
		}
	}
	if len(bAreas) == 0 {
		return []Conflict{{
			Kind:   ConflictInteraction,
			Parcel: p.ID,
			Detail: fmt.Sprintf("parcel %q has timing-feasible options but none could be booked", p.ID),
		}}
	}
	// Group conflicts per (trip, segment) with the parcels that block it.
	keys := make([]segKey, 0, len(bAreas))
	for k := range bAreas {
		keys = append(keys, k)
	}
	sortKeys(keys)
	var out []Conflict
	for _, k := range keys {
		blockers := blockersOn(k, full.failChosen, pinned)
		demand := full.failUsage[k] + p.Units
		out = append(out, Conflict{
			Kind: ConflictInteraction, Parcel: p.ID, Trip: k.trip,
			Segment: k.seg, Stop: l.Route[k.seg] + "->" + l.Route[k.seg+1],
			Demand: demand, Capacity: m.capacityOf(k.seg), Blockers: blockers,
			Detail: fmt.Sprintf(
				"parcel %q fits timing but trip %q segment %s is full (%d/%d) with %s",
				p.ID, k.trip, l.Route[k.seg]+"->"+l.Route[k.seg+1],
				full.failUsage[k], m.capacityOf(k.seg), joinIDs(blockers)),
		})
	}
	return out
}

func sortKeys(keys []segKey) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].trip != keys[j].trip {
			return keys[i].trip < keys[j].trip
		}
		return keys[i].seg < keys[j].seg
	})
}

func joinIDs(ids []string) string {
	if len(ids) == 0 {
		return "no other parcels"
	}
	s := ""
	for i, id := range ids {
		if i > 0 {
			s += ","
		}
		s += id
	}
	return s
}

func dedupConflicts(cs []Conflict) []Conflict {
	seen := map[string]bool{}
	out := make([]Conflict, 0, len(cs))
	for _, c := range cs {
		k := c.key()
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := conflictRank(out[i].Kind), conflictRank(out[j].Kind)
		if ri != rj {
			return ri < rj
		}
		if out[i].Parcel != out[j].Parcel {
			return out[i].Parcel < out[j].Parcel
		}
		if out[i].Segment != out[j].Segment {
			return out[i].Segment < out[j].Segment
		}
		if out[i].Trip != out[j].Trip {
			return out[i].Trip < out[j].Trip
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

// scopeFor records the lane region touched by a query.
func scopeFor(l *Lane, parcels []Parcel, pinned map[string]Allocation) Scope {
	segSet := map[int]bool{}
	tripSet := map[string]bool{}
	for _, p := range parcels {
		fromIdx, _ := l.StopIndex(p.From)
		toIdx, _ := l.StopIndex(p.To)
		for i := fromIdx; i < toIdx; i++ {
			segSet[i] = true
		}
		for _, tr := range l.Trips {
			tripSet[tr.ID] = true
		}
	}
	parcelIDs := make([]string, 0, len(parcels))
	for _, p := range parcels {
		parcelIDs = append(parcelIDs, p.ID)
	}
	segs := make([]int, 0, len(segSet))
	for s := range segSet {
		segs = append(segs, s)
	}
	sort.Ints(segs)
	trips := make([]string, 0, len(tripSet))
	for t := range tripSet {
		trips = append(trips, t)
	}
	sort.Strings(trips)
	return Scope{Lane: l.Name, Trips: trips, Segments: segs, Parcels: parcelIDs}
}
