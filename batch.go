package coldchain

import (
	"fmt"
)

// OpKind names a bundled mutation. Bundles exist so that a multi-parcel
// re-plan is validated as a whole: either every operation lands, or none does.
type OpKind string

const (
	OpDispatch   OpKind = "dispatch"
	OpCancel     OpKind = "cancel"
	OpSetTrip    OpKind = "set_trip"
	OpRemoveTrip OpKind = "remove_trip"
)

// Operation is one mutation inside a Batch.
type Operation struct {
	Kind   OpKind `json:"kind"`
	Lane   string `json:"lane"`
	Parcel string `json:"parcel,omitempty"`
	Trip   *Trip  `json:"trip,omitempty"`
	TripID string `json:"tripId,omitempty"`
}

// Batch is a set of operations that must apply atomically and only against
// an exactly matching base version. This is how a batch re-plan keeps
// version consistency: a concurrent edit bumps the version and causes the
// whole batch to be rejected rather than partially applied.
type Batch struct {
	BaseVersion int64       `json:"baseVersion"`
	Ops         []Operation `json:"ops"`
}

// ErrVersionConflict signals that the batch's base version is stale.
type ErrVersionConflict struct {
	Have int64
	Want int64
}

func (e ErrVersionConflict) Error() string {
	return fmt.Sprintf("version conflict: batch based on version %d but planner is at %d", e.Want, e.Have)
}

// ApplyBatch validates and applies a batch atomically. If any operation
// fails, or the committed parcels would become infeasible, nothing is
// written and the version is unchanged. Only a fully successful batch bumps
// the version exactly once.
func (p *Planner) ApplyBatch(b Batch) error {
	if b.BaseVersion != p.version {
		return ErrVersionConflict{Have: p.version, Want: b.BaseVersion}
	}
	if len(b.Ops) == 0 {
		return fmt.Errorf("empty batch")
	}

	// Work on a complete clone so a failure cannot leak partial effects.
	nextSc := cloneScenario(p.sc)
	nextPin := clonePinned(p.pinned)

	// Validate the structural operations against the clone first. Dispatch and
	// cancel are order-sensitive, so apply them to the clone's pinned maps in
	// the batch's declared order, but only after the scenario operations.
	var scenarioOps, pinOps []Operation
	for _, op := range b.Ops {
		switch op.Kind {
		case OpSetTrip, OpRemoveTrip:
			scenarioOps = append(scenarioOps, op)
		case OpDispatch, OpCancel:
			pinOps = append(pinOps, op)
		default:
			return fmt.Errorf("unknown operation kind %q", op.Kind)
		}
	}

	for _, op := range scenarioOps {
		l, ok := nextSc.LaneByName(op.Lane)
		if !ok {
			return fmt.Errorf("lane %q does not exist", op.Lane)
		}
		switch op.Kind {
		case OpSetTrip:
			if op.Trip == nil {
				return fmt.Errorf("set_trip requires a trip")
			}
			cloned := op.Trip.clone()
			upsertTrip(l, cloned)
		case OpRemoveTrip:
			if op.TripID == "" {
				return fmt.Errorf("remove_trip requires a tripId")
			}
			trimmed := make([]Trip, 0, len(l.Trips))
			removed := false
			for _, t := range l.Trips {
				if t.ID == op.TripID {
					removed = true
					continue
				}
				trimmed = append(trimmed, t)
			}
			if !removed {
				return fmt.Errorf("lane %q has no trip %q", op.Lane, op.TripID)
			}
			l.Trips = trimmed
		}
	}

	// Normalize the whole scenario once. This validates trip shapes, delays,
	// parcel relations and uniqueness together.
	norm, err := nextSc.Normalize()
	if err != nil {
		return fmt.Errorf("batch rejected during normalization: %w", err)
	}

	// Apply dispatch/cancel to the clone's pinned maps. A dispatch must be
	// feasible against all pinned parcels of that lane as of this batch.
	for _, op := range pinOps {
		l, ok := norm.LaneByName(op.Lane)
		if !ok {
			return fmt.Errorf("lane %q does not exist", op.Lane)
		}
		pin := nextPin[op.Lane]
		if pin == nil {
			pin = map[string]Allocation{}
			nextPin[op.Lane] = pin
		}
		switch op.Kind {
		case OpDispatch:
			pa, ok := l.ParcelByID(op.Parcel)
			if !ok {
				return fmt.Errorf("lane %q has no parcel %q", op.Lane, op.Parcel)
			}
			if _, already := pin[op.Parcel]; already {
				return fmt.Errorf("parcel %q is already dispatched", op.Parcel)
			}
			m := newLaneModel(l)
			parcels := workingParcels(l, pin, []Parcel{*pa})
			out := solveLane(m, parcels, pin, solveMode{useCapacity: true, useTiming: true})
			if !out.feasible {
				if out.pinnedParcel != "" {
					return fmt.Errorf("batch rejected: committed parcel %q infeasible: %s",
						out.pinnedParcel, out.pinnedReason)
				}
				return fmt.Errorf("batch rejected: parcel %q has no feasible allocation", op.Parcel)
			}
			chosen, ok := out.chosen[op.Parcel]
			if !ok {
				return fmt.Errorf("batch rejected: parcel %q could not be placed", op.Parcel)
			}
			pin[op.Parcel] = Allocation{
				Parcel: op.Parcel, Handler: chosen.handler, Legs: cloneLegs(chosen.legs),
				ReadyAt: chosen.readyAt, ArriveAt: chosen.arrive, DueAt: pa.Due.Min, Hub: chosen.hub,
			}
		case OpCancel:
			if _, ok := pin[op.Parcel]; !ok {
				return fmt.Errorf("lane %q parcel %q is not dispatched", op.Lane, op.Parcel)
			}
			delete(pin, op.Parcel)
		}
	}

	// Final gate: every lane with committed parcels must be jointly feasible
	// under the new scenario. A batch that would strand a loaded parcel is
	// refused wholesale.
	for laneName, pin := range nextPin {
		l, ok := norm.LaneByName(laneName)
		if !ok {
			return fmt.Errorf("lane %q does not exist", laneName)
		}
		if err := checkPinnedFeasible(l, pin); err != nil {
			return fmt.Errorf("batch rejected: %w", err)
		}
	}

	p.sc = norm
	p.pinned = nextPin
	p.version++
	return nil
}

func (t Trip) clone() Trip {
	out := t
	if len(t.Delay) > 0 {
		out.Delay = append([]int(nil), t.Delay...)
	}
	return out
}

// BatchResult is the audit summary of an attempted batch.
type BatchResult struct {
	Applied    bool   `json:"applied"`
	Version    int64  `json:"version"`
	OpsApplied int    `json:"opsApplied"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

// ApplyBatchResult applies a batch and reports whether it was applied whole.
func (p *Planner) ApplyBatchResult(b Batch) BatchResult {
	err := p.ApplyBatch(b)
	if err != nil {
		return BatchResult{Applied: false, Version: p.version, OpsApplied: 0, Diagnostic: err.Error()}
	}
	return BatchResult{Applied: true, Version: p.version, OpsApplied: len(b.Ops)}
}
