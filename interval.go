package coldchain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
)

// MaxTime is the sentinel used for an unbounded latest handover time.
const MaxTime = math.MaxInt / 4

// Interval is a closed integer range [Min, Max]. All durations, capacities
// and deadlines in the model are intervals because the upstream data source
// only publishes ranges. Feasibility is evaluated robustly: the planner uses
// Min for guaranteed capacity and Max for travel/transfer durations and Min
// for the latest handover time. A plan that is feasible under those
// worst-case values is feasible for every value inside the intervals.
type Interval struct {
	Min int
	Max int
}

// Span returns a validated interval.
func Span(min, max int) (Interval, error) {
	if min > max {
		return Interval{}, fmt.Errorf("interval min %d > max %d", min, max)
	}
	return Interval{Min: min, Max: max}, nil
}

// Point returns the degenerate interval [v, v].
func Point(v int) Interval { return Interval{Min: v, Max: v} }

// Unbounded returns [MaxTime, MaxTime].
func Unbounded() Interval { return Interval{Min: MaxTime, Max: MaxTime} }

func (i Interval) valid() bool { return i.Min <= i.Max }

func (i Interval) String() string {
	if i.Min == i.Max {
		return fmt.Sprintf("%d", i.Min)
	}
	return fmt.Sprintf("[%d,%d]", i.Min, i.Max)
}

// UnmarshalJSON accepts either a scalar number or a two-element array.
func (i *Interval) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return fmt.Errorf("empty interval")
	}
	if b[0] == '[' {
		var arr []int
		if err := json.Unmarshal(b, &arr); err != nil {
			return err
		}
		if len(arr) != 2 {
			return fmt.Errorf("interval array must have exactly 2 entries, got %d", len(arr))
		}
		if arr[0] > arr[1] {
			return fmt.Errorf("interval min %d > max %d", arr[0], arr[1])
		}
		i.Min, i.Max = arr[0], arr[1]
		return nil
	}
	var v int
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	i.Min, i.Max = v, v
	return nil
}

// MarshalJSON emits a scalar for point intervals and an array otherwise.
func (i Interval) MarshalJSON() ([]byte, error) {
	if i.Min == i.Max {
		return json.Marshal(i.Min)
	}
	return json.Marshal([2]int{i.Min, i.Max})
}
