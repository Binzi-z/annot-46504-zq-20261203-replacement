package coldchain

import (
	"fmt"
	"sort"
)

// ConflictKind separates the three required failure classes. Classification
// is done by relaxing one constraint family at a time, so the labels are
// definitions rather than heuristics:
//
//   - CapacityShortage  : capacity alone (timing ignored) is infeasible.
//   - HandoverShortage  : timing alone (capacity made unlimited) is infeasible.
//   - Interaction       : each family alone is feasible, only the combination
//     is infeasible.
//
// A query can therefore never label a pure capacity or pure timing failure as
// an interaction, and a genuine interaction is never attributed to a single
// family.
type ConflictKind string

const (
	ConflictCapacity    ConflictKind = "capacity_shortage"
	ConflictHandover    ConflictKind = "handover_shortage"
	ConflictInteraction ConflictKind = "interaction"
)

// Reasons carried on HandoverShortage conflicts.
const (
	ReasonReleaseMissed  = "release_missed"
	ReasonLatestHandover = "latest_handover_missed"
	ReasonNoConnection   = "no_connection"
	ReasonDueMissed      = "due_missed"
)

// Conflict is one reviewable reason the batch is infeasible.
type Conflict struct {
	Kind    ConflictKind `json:"kind"`
	Parcel  string       `json:"parcel,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Segment int          `json:"segment"`
	Stop    string       `json:"stop,omitempty"`
	Trip    string       `json:"trip,omitempty"`
	Demand  int          `json:"demand,omitempty"`
	// Capacity is the guaranteed capacity on the named segment/trip.
	Capacity int `json:"capacity,omitempty"`
	// Blockers lists the already-placed parcels that consume the segment
	// named by an interaction conflict.
	Blockers []string `json:"blockers,omitempty"`
	Detail   string   `json:"detail"`
}

func (c Conflict) key() string {
	return fmt.Sprintf("%d|%s|%s|%03d|%s|%s", conflictRank(c.Kind),
		c.Parcel, c.Reason, c.Segment, c.Stop, c.Trip)
}

func conflictRank(k ConflictKind) int {
	switch k {
	case ConflictCapacity:
		return 0
	case ConflictHandover:
		return 1
	case ConflictInteraction:
		return 2
	}
	return 3
}

// Leg is one loaded piece of a parcel's journey.
type Leg struct {
	Trip     string `json:"trip"`
	FromStop string `json:"from"`
	ToStop   string `json:"to"`
	FromIdx  int    `json:"fromIdx"`
	ToIdx    int    `json:"toIdx"`
	LoadAt   int    `json:"loadAt"`
	ArriveAt int    `json:"arriveAt"`
}

// Allocation is the concrete, deterministic itinerary of one parcel.
type Allocation struct {
	Parcel   string `json:"parcel"`
	Handler  string `json:"handler"`
	Legs     []Leg  `json:"legs"`
	ReadyAt  int    `json:"readyAt"`
	ArriveAt int    `json:"arriveAt"`
	DueAt    int    `json:"dueAt"`
	Hub      string `json:"hub,omitempty"`
}

// signature identifies the structural choice (handler, hub, trip sequence).
func (a Allocation) signature() string {
	s := a.Handler + "|" + a.Hub + "|"
	for _, l := range a.Legs {
		s += l.Trip + ","
	}
	return s
}

// SegmentUse records capacity booking on one hop of one trip.
type SegmentUse struct {
	Trip     string `json:"trip"`
	Segment  int    `json:"segment"`
	FromStop string `json:"from"`
	ToStop   string `json:"to"`
	Used     int    `json:"used"`
	Capacity int    `json:"capacity"`
}

// Scope reports exactly what a query re-checked.
type Scope struct {
	Lane        string   `json:"lane"`
	Trips       []string `json:"trips"`
	Segments    []int    `json:"segments"`
	Parcels     []string `json:"parcels"`
	Constraints int      `json:"constraints"`
}

// Plan is either a deterministic itinerary or a reviewable conflict set.
type Plan struct {
	Lane      string       `json:"lane"`
	Feasible  bool         `json:"feasible"`
	Parcels   []Allocation `json:"parcels,omitempty"`
	Conflicts []Conflict   `json:"conflicts,omitempty"`
	Usage     []SegmentUse `json:"usage,omitempty"`
	Scope     Scope        `json:"scope"`
}

type segKey struct {
	trip string
	seg  int
}

type option struct {
	handler string
	hub     string
	hubIdx  int
	legs    []Leg
	readyAt int
	arrive  int
	ok      bool
	reason  string
	fromIdx int
	toIdx   int
}

func (o option) signature() string {
	s := o.handler + "|" + o.hub + "|"
	for _, l := range o.legs {
		s += l.Trip + ","
	}
	return s
}

func (o option) legKeys() []segKey {
	keys := make([]segKey, 0, len(o.legs))
	for _, l := range o.legs {
		for s := l.FromIdx; s < l.ToIdx; s++ {
			keys = append(keys, segKey{trip: l.Trip, seg: s})
		}
	}
	return keys
}

// laneModel precomputes trip schedules for one lane.
type laneModel struct {
	lane  *Lane
	sched map[string]tripSchedule
}

type tripSchedule struct {
	trip     Trip
	arrivals []int
}

func newLaneModel(l *Lane) *laneModel {
	m := &laneModel{lane: l, sched: make(map[string]tripSchedule, len(l.Trips))}
	for _, tr := range l.Trips {
		m.sched[tr.ID] = buildSchedule(*l, tr)
	}
	return m
}

func buildSchedule(l Lane, tr Trip) tripSchedule {
	arr := make([]int, len(l.Route))
	// Stops outside the service range are unreachable (MaxTime).
	for i := range arr {
		arr[i] = MaxTime
	}
	arr[tr.FromIdx] = tr.Depart.Min
	for i := tr.FromIdx; i < tr.ToIdx; i++ {
		delay := 0
		if len(tr.Delay) > 0 {
			delay = tr.Delay[i]
		}
		arr[i+1] = arr[i] + l.Segments[i].Travel.Max + delay
	}
	return tripSchedule{trip: tr, arrivals: arr}
}

// serves reports whether the trip carries parcels over segment seg.
func (ts tripSchedule) serves(seg int) bool {
	return seg >= ts.trip.FromIdx && seg < ts.trip.ToIdx
}

func (m *laneModel) changeoverAt(idx int) int {
	if idx <= 0 {
		return 0
	}
	return m.lane.Segments[idx-1].Changeover.Max
}

func (m *laneModel) latestHandoverAt(idx int) int {
	if idx <= 0 {
		return MaxTime
	}
	return m.lane.Segments[idx-1].LatestHandover.Min
}

func (m *laneModel) capacityOf(seg int) int { return m.lane.Segments[seg].Capacity.Min }

func (m *laneModel) hubsFor(p Parcel) []int {
	fromIdx, _ := m.lane.StopIndex(p.From)
	toIdx, _ := m.lane.StopIndex(p.To)
	if !p.TransferAllowed.Allowed {
		return nil
	}
	if !p.TransferAllowed.Explicit {
		out := make([]int, 0, toIdx-fromIdx-1)
		for i := fromIdx + 1; i < toIdx; i++ {
			out = append(out, i)
		}
		return out
	}
	out := make([]int, 0, len(p.TransferAllowed.Hubs))
	for _, name := range p.TransferAllowed.Hubs {
		idx, ok := m.lane.StopIndex(name)
		if ok && idx > fromIdx && idx < toIdx {
			out = append(out, idx)
		}
	}
	sort.Ints(out)
	return out
}

// optionsFor enumerates every legal handling choice for p. With useTiming the
// worst-case timing checks are applied; without it, capacity-only relaxation
// ignores deadlines and every structurally legal option is ok.
func (m *laneModel) optionsFor(p Parcel, useTiming bool, work *int) []option {
	fromIdx, _ := m.lane.StopIndex(p.From)
	toIdx, _ := m.lane.StopIndex(p.To)
	ready, due := 0, MaxTime
	if useTiming {
		ready = p.Release.Max
		due = p.Due.Min
	}
	opts := make([]option, 0, len(m.lane.Trips))

	for _, tr := range m.lane.Trips {
		ts := m.sched[tr.ID]
		// A direct ride needs one trip covering the parcel's whole span.
		if !(ts.trip.FromIdx <= fromIdx && toIdx <= ts.trip.ToIdx) {
			continue
		}
		load := ts.arrivals[fromIdx]
		ar := ts.arrivals[toIdx]
		if work != nil {
			*work++
		}
		o := option{
			handler: HandlerDirect, readyAt: load, arrive: ar,
			fromIdx: fromIdx, toIdx: toIdx, ok: true,
			legs: []Leg{{
				Trip: tr.ID, FromStop: p.From, ToStop: p.To,
				FromIdx: fromIdx, ToIdx: toIdx, LoadAt: load, ArriveAt: ar,
			}},
		}
		if useTiming {
			switch {
			case ready > load:
				o.ok, o.reason = false, ReasonReleaseMissed
			case ar > due:
				o.ok, o.reason = false, ReasonDueMissed
			}
		} else {
			// Capacity-only relaxation: deadlines and handover windows are
			// ignored, but both trips must still physically run the needed
			// spans (already enforced by the service-range filters above).
			o.ok = true
			o.reason = ""
		}
		opts = append(opts, o)
	}

	hubs := m.hubsFor(p)
	for _, hub := range hubs {
		co := m.changeoverAt(hub)
		latest := m.latestHandoverAt(hub)
		for _, t1 := range m.lane.Trips {
			if !(t1.FromIdx <= fromIdx && hub <= t1.ToIdx) {
				continue
			}
			s1 := m.sched[t1.ID]
			arrHub := s1.arrivals[hub]
			handover := arrHub + co
			for _, t2 := range m.lane.Trips {
				if t2.ID == t1.ID {
					continue
				}
				if !(t2.FromIdx <= hub && toIdx <= t2.ToIdx) {
					continue
				}
				s2 := m.sched[t2.ID]
				board := s2.arrivals[hub]
				ar := s2.arrivals[toIdx]
				if work != nil {
					*work++
				}
				o := option{
					handler: HandlerTransfer, hub: m.lane.Route[hub], hubIdx: hub,
					readyAt: s1.arrivals[fromIdx], arrive: ar,
					fromIdx: fromIdx, toIdx: toIdx, ok: true,
					legs: []Leg{
						{Trip: t1.ID, FromStop: p.From, ToStop: m.lane.Route[hub],
							FromIdx: fromIdx, ToIdx: hub,
							LoadAt: s1.arrivals[fromIdx], ArriveAt: arrHub},
						{Trip: t2.ID, FromStop: m.lane.Route[hub], ToStop: p.To,
							FromIdx: hub, ToIdx: toIdx,
							LoadAt: board, ArriveAt: ar},
					},
				}
				if useTiming {
					switch {
					case ready > o.readyAt:
						o.ok, o.reason = false, ReasonReleaseMissed
					case handover > latest:
						o.ok, o.reason = false, ReasonLatestHandover
					case board < handover:
						o.ok, o.reason = false, ReasonNoConnection
					case ar > due:
						o.ok, o.reason = false, ReasonDueMissed
					}
				}
				opts = append(opts, o)
			}
		}
	}
	sortOptions(opts)
	return opts
}

func handlerRank(h string) int {
	if h == HandlerDirect {
		return 0
	}
	return 1
}

func sortOptions(opts []option) {
	sort.SliceStable(opts, func(i, j int) bool {
		a, b := opts[i], opts[j]
		if a.arrive != b.arrive {
			return a.arrive < b.arrive
		}
		if handlerRank(a.handler) != handlerRank(b.handler) {
			return handlerRank(a.handler) < handlerRank(b.handler)
		}
		if a.hubIdx != b.hubIdx {
			return a.hubIdx < b.hubIdx
		}
		for k := 0; k < len(a.legs) && k < len(b.legs); k++ {
			if a.legs[k].Trip != b.legs[k].Trip {
				return a.legs[k].Trip < b.legs[k].Trip
			}
		}
		return len(a.legs) < len(b.legs)
	})
}

// solveMode selects which constraint families are enforced.
type solveMode struct {
	useCapacity bool
	useTiming   bool
}

// solveOutcome is the result of one exact assignment attempt.
type solveOutcome struct {
	feasible bool
	chosen   map[string]option
	usage    map[segKey]int
	work     int

	pinnedParcel string
	pinnedReason string

	// Deepest failure snapshot, used to build interaction witnesses.
	failIdx    int
	failParcel string
	failUsage  map[segKey]int
	failChosen map[string]option
}

type solver struct {
	m       *laneModel
	parcels []Parcel
	pinned  map[string]Allocation
	mode    solveMode

	opts   map[string][]option
	usage  map[segKey]int
	chosen map[string]option
	work   int
	order  []string

	deepest    int
	failUsage  map[segKey]int
	failChosen map[string]option
}

func solveLane(m *laneModel, parcels []Parcel, pinned map[string]Allocation, mode solveMode) solveOutcome {
	sv := &solver{
		m: m, parcels: parcels, pinned: pinned, mode: mode,
		opts: map[string][]option{}, usage: map[segKey]int{},
		chosen: map[string]option{}, deepest: -1,
	}
	out := solveOutcome{chosen: sv.chosen, usage: sv.usage}

	for _, p := range parcels {
		a, ok := pinned[p.ID]
		if !ok {
			sv.order = append(sv.order, p.ID)
			continue
		}
		sv.work++
		if mode.useTiming {
			if why := sv.validatePinned(p, a); why != "" {
				out.work = sv.work
				out.pinnedParcel, out.pinnedReason = p.ID, why
				return out
			}
		}
		if mode.useCapacity {
			sv.addAllocationUsage(p, a)
		}
	}

	if len(sv.order) == 0 {
		out.work = sv.work
		out.feasible = true
		return out
	}

	for _, id := range sv.order {
		p, _ := findParcel(parcels, id)
		sv.opts[id] = m.optionsFor(p, mode.useTiming, &sv.work)
	}

	if sv.assign(0) {
		out.work = sv.work
		out.feasible = true
		out.usage = sv.usage
		return out
	}

	out.work = sv.work
	out.failIdx = sv.deepest
	if sv.deepest >= 0 && sv.deepest < len(sv.order) {
		out.failParcel = sv.order[sv.deepest]
	}
	out.failUsage = sv.failUsage
	out.failChosen = sv.failChosen
	out.chosen = nil
	out.usage = sv.usage
	return out
}

func findParcel(ps []Parcel, id string) (Parcel, bool) {
	for _, p := range ps {
		if p.ID == id {
			return p, true
		}
	}
	return Parcel{}, false
}

func (sv *solver) validatePinned(p Parcel, a Allocation) string {
	if cached, ok := sv.opts[p.ID]; ok {
		for _, o := range cached {
			if o.signature() == a.signature() {
				if o.ok {
					return ""
				}
				return o.reason
			}
		}
		return "allocation does not match any legal option"
	}
	opts := sv.m.optionsFor(p, true, &sv.work)
	sv.opts[p.ID] = opts
	for _, o := range opts {
		if o.signature() == a.signature() {
			if o.ok {
				return ""
			}
			return o.reason
		}
	}
	return "allocation does not match any legal option"
}

func (sv *solver) addAllocationUsage(p Parcel, a Allocation) {
	if !sv.mode.useCapacity {
		return
	}
	units := unitsOf(p)
	for _, l := range a.Legs {
		for s := l.FromIdx; s < l.ToIdx; s++ {
			sv.usage[segKey{trip: l.Trip, seg: s}] += units
		}
	}
}

func (sv *solver) canPlace(o option, units int) bool {
	if !sv.mode.useCapacity {
		return true
	}
	for _, k := range o.legKeys() {
		sv.work++
		if sv.usage[k]+units > sv.m.capacityOf(k.seg) {
			return false
		}
	}
	return true
}

func (sv *solver) place(o option, units int) {
	if !sv.mode.useCapacity {
		return
	}
	for _, k := range o.legKeys() {
		sv.usage[k] += units
	}
}

func (sv *solver) unplace(o option, units int) {
	if !sv.mode.useCapacity {
		return
	}
	for _, k := range o.legKeys() {
		sv.usage[k] -= units
	}
}

func (sv *solver) assign(idx int) bool {
	if idx >= len(sv.order) {
		return true
	}
	id := sv.order[idx]
	p, _ := findParcel(sv.parcels, id)
	units := unitsOf(p)
	for _, o := range sv.opts[id] {
		if !o.ok {
			continue
		}
		sv.work++
		if !sv.canPlace(o, units) {
			continue
		}
		sv.place(o, units)
		sv.chosen[id] = o
		if sv.assign(idx + 1) {
			return true
		}
		delete(sv.chosen, id)
		sv.unplace(o, units)
	}
	sv.recordFailure(idx)
	return false
}

// unitsOf treats a missing/zero unit count as one unit, matching Normalize's
// default even for callers that built parcels programmatically.
func unitsOf(p Parcel) int {
	if p.Units <= 0 {
		return 1
	}
	return p.Units
}

// recordFailure snapshots the state when a node exhausts its options. Keeping
// the deepest such node gives a concrete, reproducible interaction witness.
func (sv *solver) recordFailure(idx int) {
	if idx <= sv.deepest {
		return
	}
	sv.deepest = idx
	sv.failUsage = make(map[segKey]int, len(sv.usage))
	for k, v := range sv.usage {
		sv.failUsage[k] = v
	}
	sv.failChosen = make(map[string]option, len(sv.chosen))
	for k, v := range sv.chosen {
		sv.failChosen[k] = v
	}
}
