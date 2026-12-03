package coldchain

import (
	"encoding/json"
	"fmt"
	"io"
)

// DumpPlan writes a plan as indented JSON.
func DumpPlan(w io.Writer, p Plan) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(p)
}

// Summary renders a one-line human summary for logs and demos.
func Summary(p Plan) string {
	if p.Feasible {
		return fmt.Sprintf("lane %s: feasible with %d parcel(s), %d constraint check(s)",
			p.Lane, len(p.Parcels), p.Scope.Constraints)
	}
	byKind := map[ConflictKind]int{}
	for _, c := range p.Conflicts {
		byKind[c.Kind]++
	}
	s := fmt.Sprintf("lane %s: infeasible", p.Lane)
	if byKind[ConflictCapacity] > 0 {
		s += fmt.Sprintf("; capacity=%d", byKind[ConflictCapacity])
	}
	if byKind[ConflictHandover] > 0 {
		s += fmt.Sprintf("; handover=%d", byKind[ConflictHandover])
	}
	if byKind[ConflictInteraction] > 0 {
		s += fmt.Sprintf("; interaction=%d", byKind[ConflictInteraction])
	}
	return s + fmt.Sprintf(" (%d constraint check(s))", p.Scope.Constraints)
}
