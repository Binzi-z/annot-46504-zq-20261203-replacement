package coldchain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

// Lane is one independent fixed route (a corridor). Lanes never share
// vehicles or capacity, so planning and re-checking can be scoped to the
// lanes touched by a query.
type Lane struct {
	Name     string    `json:"name"`
	Route    []string  `json:"route"`
	Segments []Segment `json:"segments"`
	Trips    []Trip    `json:"trips,omitempty"`
	Parcels  []Parcel  `json:"parcels"`
}

// Scenario is the full batch: one or more lanes. The sample file uses the
// single-lane shorthand (route/segments/parcels directly at top level); that
// shorthand is normalized into a single lane named "lane-0". Multi-lane
// input uses the "lanes" array.
type Scenario struct {
	// Single-lane shorthand.
	Name     string    `json:"name,omitempty"`
	Route    []string  `json:"route,omitempty"`
	Segments []Segment `json:"segments,omitempty"`
	Trips    []Trip    `json:"trips,omitempty"`
	Parcels  []Parcel  `json:"parcels,omitempty"`

	// Multi-lane form.
	Lanes []Lane `json:"lanes,omitempty"`
}

// Segment holds the physical constraints of one hop of a fixed route. All
// fields are intervals. The solver plans against the safe envelope:
//
//   - Capacity:       units guaranteed to fit (Capacity.Min).
//   - Travel:         worst-case travel (Travel.Max).
//   - Changeover:     worst-case unload-and-ready time (Changeover.Max).
//   - LatestHandover: earliest permitted handover deadline (LatestHandover.Min).
//
// A plan feasible under that envelope is feasible for every point inside the
// published intervals.
type Segment struct {
	Capacity       Interval `json:"capacity"`
	Travel         Interval `json:"travel"`
	Changeover     Interval `json:"changeover,omitempty"`
	LatestHandover Interval `json:"latestHandover,omitempty"`
}

// Trip is one shared vehicle run. A trip serves a contiguous stop range
// [From, To] on the lane's route: it departs From at Depart and only travels,
// loads and unloads between those stops. The range is optional and defaults
// to the whole route. A parcel goes direct when one trip covers its whole
// origin→destination span, and transfers when a trip covering [From,Hub]
// meets a different trip covering [Hub,To].
type Trip struct {
	ID string `json:"id"`
	// From and To name the service range. Empty means the route endpoints.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Depart is the interval of legal departure times from the first stop of
	// the service range. The planner uses Depart.Min (earliest departure
	// maximises head-room for deadlines and downstream handovers).
	Depart Interval `json:"depart"`
	// Delay is extra travel time (>= 0) applied per route segment index.
	// Delaying segment i pushes every later arrival back and is the mechanism
	// used to test cascading downstream window effects. When present it must
	// have one entry per lane segment.
	Delay []int `json:"delay,omitempty"`

	// FromIdx and ToIdx are resolved during normalization.
	FromIdx int `json:"-"`
	ToIdx   int `json:"-"`
}

// Handler names the two and only two processing options a parcel may pick.
const (
	HandlerDirect   = "direct"
	HandlerTransfer = "transfer"
)

// HandlerList is the closed, ordered set of legal processing options.
var HandlerList = []string{HandlerDirect, HandlerTransfer}

// TransferPolicy accepts true/false, an explicit array of hub names, or an
// object. The zero value forbids transfers, so direct is always available.
type TransferPolicy struct {
	Allowed  bool     `json:"allowed"`
	Hubs     []string `json:"hubs,omitempty"`
	Explicit bool     `json:"explicit"`
}

// UnmarshalJSON accepts a bool, an array of hub names, or an object.
func (t *TransferPolicy) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return fmt.Errorf("empty transferAllowed")
	}
	switch b[0] {
	case 't', 'f':
		var v bool
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*t = TransferPolicy{Allowed: v}
		return nil
	case '[':
		var hubs []string
		if err := json.Unmarshal(b, &hubs); err != nil {
			return err
		}
		*t = TransferPolicy{Allowed: true, Hubs: hubs, Explicit: true}
		return nil
	case '{':
		type alias TransferPolicy
		var v alias
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*t = TransferPolicy(v)
		return nil
	default:
		return fmt.Errorf("transferAllowed must be bool, array, or object")
	}
}

// Parcel is a registered shipment. Release is the earliest availability at
// From (omitted means 0); Due is the latest arrival at To (inclusive).
type Parcel struct {
	ID              string         `json:"id"`
	From            string         `json:"from"`
	To              string         `json:"to"`
	Due             Interval       `json:"due"`
	Release         Interval       `json:"release,omitempty"`
	TransferAllowed TransferPolicy `json:"transferAllowed,omitempty"`
	Units           int            `json:"units,omitempty"`
}

// Normalize validates the scenario, fills defaults, and returns a deep copy.
func (s *Scenario) Normalize() (Scenario, error) {
	var lanes []Lane
	if len(s.Lanes) > 0 {
		// Lanes are authoritative. The top-level fields may be an echo of the
		// single-lane shorthand, so they are ignored here. This keeps
		// Normalize idempotent (a normalized Scenario re-normalizes cleanly).
		lanes = append([]Lane(nil), s.Lanes...)
	} else {
		lanes = []Lane{{
			Name:     s.Name,
			Route:    append([]string(nil), s.Route...),
			Segments: append([]Segment(nil), s.Segments...),
			Trips:    append([]Trip(nil), s.Trips...),
			Parcels:  append([]Parcel(nil), s.Parcels...),
		}}
	}
	if len(lanes) == 0 {
		return Scenario{}, fmt.Errorf("scenario has no lanes")
	}
	if len(lanes) == 1 && lanes[0].Name == "" {
		lanes[0].Name = "lane-0"
	}
	names := map[string]bool{}
	for i := range lanes {
		l := &lanes[i]
		if l.Name == "" {
			return Scenario{}, fmt.Errorf("lanes[%d] has empty name", i)
		}
		if names[l.Name] {
			return Scenario{}, fmt.Errorf("duplicate lane name %q", l.Name)
		}
		names[l.Name] = true
		if err := l.normalize(); err != nil {
			return Scenario{}, fmt.Errorf("lane %q: %w", l.Name, err)
		}
	}
	out := Scenario{Lanes: lanes}
	if len(s.Lanes) == 0 && len(lanes) == 1 {
		// Only populate the shorthand echo for genuinely single-lane input.
		out.Name = lanes[0].Name
		out.Route = append([]string(nil), lanes[0].Route...)
		out.Segments = append([]Segment(nil), lanes[0].Segments...)
		out.Trips = append([]Trip(nil), lanes[0].Trips...)
		out.Parcels = append([]Parcel(nil), lanes[0].Parcels...)
	} else {
		out.Name = s.Name
	}
	return out, nil
}

func (l *Lane) normalize() error {
	if len(l.Route) < 2 {
		return fmt.Errorf("route must have at least 2 stops")
	}
	if len(l.Segments) != len(l.Route)-1 {
		return fmt.Errorf("route has %d stops but %d segments; want %d",
			len(l.Route), len(l.Segments), len(l.Route)-1)
	}
	stopIdx := map[string]int{}
	for i, name := range l.Route {
		if name == "" {
			return fmt.Errorf("route[%d] is empty", i)
		}
		if _, dup := stopIdx[name]; dup {
			return fmt.Errorf("duplicate stop %q", name)
		}
		stopIdx[name] = i
	}
	l.Segments = append([]Segment(nil), l.Segments...)
	for i := range l.Segments {
		seg := &l.Segments[i]
		if !seg.Capacity.valid() || seg.Capacity.Min < 0 {
			return fmt.Errorf("segment %d: invalid capacity %v", i, seg.Capacity)
		}
		if !seg.Travel.valid() || seg.Travel.Min < 0 {
			return fmt.Errorf("segment %d: invalid travel %v", i, seg.Travel)
		}
		if !seg.Changeover.valid() || seg.Changeover.Min < 0 {
			return fmt.Errorf("segment %d: invalid changeover %v", i, seg.Changeover)
		}
		if seg.LatestHandover.Min == 0 && seg.LatestHandover.Max == 0 {
			seg.LatestHandover = Unbounded()
		}
		if !seg.LatestHandover.valid() {
			return fmt.Errorf("segment %d: invalid latestHandover %v", i, seg.LatestHandover)
		}
	}

	l.Trips = append([]Trip(nil), l.Trips...)
	tripIDs := map[string]bool{}
	for i := range l.Trips {
		tr := &l.Trips[i]
		if tr.ID == "" {
			return fmt.Errorf("trip %d has empty id", i)
		}
		if tripIDs[tr.ID] {
			return fmt.Errorf("duplicate trip id %q", tr.ID)
		}
		tripIDs[tr.ID] = true
		if !tr.Depart.valid() || tr.Depart.Min < 0 {
			return fmt.Errorf("trip %q: invalid depart %v", tr.ID, tr.Depart)
		}
		if tr.From == "" && tr.To == "" {
			tr.FromIdx, tr.ToIdx = 0, len(l.Route)-1
		} else {
			if tr.From == "" || tr.To == "" {
				return fmt.Errorf("trip %q: from and to must be set together", tr.ID)
			}
			fi, ok := stopIdx[tr.From]
			if !ok {
				return fmt.Errorf("trip %q: unknown from %q", tr.ID, tr.From)
			}
			ti, ok := stopIdx[tr.To]
			if !ok {
				return fmt.Errorf("trip %q: unknown to %q", tr.ID, tr.To)
			}
			if fi >= ti {
				return fmt.Errorf("trip %q: from %q must precede to %q", tr.ID, tr.From, tr.To)
			}
			tr.FromIdx, tr.ToIdx = fi, ti
		}
		if len(tr.Delay) > 0 {
			if len(tr.Delay) != len(l.Segments) {
				return fmt.Errorf("trip %q: delay has %d entries, want %d",
					tr.ID, len(tr.Delay), len(l.Segments))
			}
			for j, d := range tr.Delay {
				if d < 0 {
					return fmt.Errorf("trip %q: negative delay %d on segment %d", tr.ID, d, j)
				}
			}
			tr.Delay = append([]int(nil), tr.Delay...)
		}
	}
	if len(l.Trips) == 0 {
		l.Trips = []Trip{{ID: "trip-0", Depart: Point(0)}}
	}

	l.Parcels = append([]Parcel(nil), l.Parcels...)
	parcelIDs := map[string]bool{}
	for i := range l.Parcels {
		p := &l.Parcels[i]
		if p.ID == "" {
			return fmt.Errorf("parcel %d has empty id", i)
		}
		if parcelIDs[p.ID] {
			return fmt.Errorf("duplicate parcel id %q", p.ID)
		}
		parcelIDs[p.ID] = true
		fromIdx, ok := stopIdx[p.From]
		if !ok {
			return fmt.Errorf("parcel %q: unknown From %q", p.ID, p.From)
		}
		toIdx, ok := stopIdx[p.To]
		if !ok {
			return fmt.Errorf("parcel %q: unknown To %q", p.ID, p.To)
		}
		if fromIdx >= toIdx {
			return fmt.Errorf("parcel %q: From %q must precede To %q", p.ID, p.From, p.To)
		}
		if !p.Due.valid() {
			return fmt.Errorf("parcel %q: invalid due %v", p.ID, p.Due)
		}
		if !p.Release.valid() || p.Release.Min < 0 {
			return fmt.Errorf("parcel %q: invalid release %v", p.ID, p.Release)
		}
		if p.Units == 0 {
			p.Units = 1
		}
		if p.Units < 1 {
			return fmt.Errorf("parcel %q: units must be >= 1", p.ID)
		}
		if p.TransferAllowed.Hubs != nil {
			seen := map[string]bool{}
			for _, h := range p.TransferAllowed.Hubs {
				if seen[h] {
					return fmt.Errorf("parcel %q: duplicate hub %q", p.ID, h)
				}
				seen[h] = true
				idx, ok := stopIdx[h]
				if !ok {
					return fmt.Errorf("parcel %q: transfer hub %q not on route", p.ID, h)
				}
				if idx <= fromIdx || idx >= toIdx {
					return fmt.Errorf(
						"parcel %q: hub %q must lie strictly between %q and %q",
						p.ID, h, p.From, p.To)
				}
			}
			// Canonical route order keeps option enumeration deterministic.
			if len(p.TransferAllowed.Hubs) > 1 {
				hs := append([]string(nil), p.TransferAllowed.Hubs...)
				sort.SliceStable(hs, func(a, b int) bool { return stopIdx[hs[a]] < stopIdx[hs[b]] })
				p.TransferAllowed.Hubs = hs
			}
		}
	}
	return nil
}

// LaneByName returns the lane with the given name.
func (s *Scenario) LaneByName(name string) (*Lane, bool) {
	for i := range s.Lanes {
		if s.Lanes[i].Name == name {
			return &s.Lanes[i], true
		}
	}
	return nil, false
}

// StopIndex returns the route index of a stop in a lane.
func (l *Lane) StopIndex(name string) (int, bool) {
	for i, n := range l.Route {
		if n == name {
			return i, true
		}
	}
	return -1, false
}

// TripByID returns the trip with the given id.
func (l *Lane) TripByID(id string) (*Trip, bool) {
	for i := range l.Trips {
		if l.Trips[i].ID == id {
			return &l.Trips[i], true
		}
	}
	return nil, false
}

// ParcelByID returns the registered parcel with the given id.
func (l *Lane) ParcelByID(id string) (*Parcel, bool) {
	for i := range l.Parcels {
		if l.Parcels[i].ID == id {
			return &l.Parcels[i], true
		}
	}
	return nil, false
}

// LoadScenario reads, parses and normalizes a scenario JSON file.
func LoadScenario(path string) (Scenario, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Scenario{}, err
	}
	return ParseScenario(raw)
}

// ParseScenario parses and normalizes scenario JSON bytes.
func ParseScenario(raw []byte) (Scenario, error) {
	var s Scenario
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Scenario{}, fmt.Errorf("decode scenario: %w", err)
	}
	return s.Normalize()
}
