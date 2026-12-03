// Command demo runs the feasibility engine on the shipped sample and prints a
// local-scope comparison with an unrelated distant lane.
package main

import (
	"fmt"
	"os"

	coldchain "example.com/feedback/task-46504"
)

func main() {
	sc, err := coldchain.LoadScenario("task/sample.json")
	if err != nil {
		fmt.Fprintln(os.Stderr, "load sample:", err)
		os.Exit(1)
	}
	p, err := coldchain.NewPlanner(sc)
	if err != nil {
		fmt.Fprintln(os.Stderr, "planner:", err)
		os.Exit(1)
	}
	plan, err := p.Feasibility(sc.Lanes[0].Name, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "query:", err)
		os.Exit(1)
	}
	fmt.Println(coldchain.Summary(plan))

	// Add a far-away unrelated lane and show the local scope is unchanged.
	distant := coldchain.Lane{
		Name:  "distant",
		Route: []string{"X", "Y", "Z"},
		Segments: []coldchain.Segment{
			{Capacity: coldchain.Point(100), Travel: coldchain.Point(90)},
			{Capacity: coldchain.Point(100), Travel: coldchain.Point(90)},
		},
		Trips:   []coldchain.Trip{{ID: "far", Depart: coldchain.Point(0)}},
		Parcels: []coldchain.Parcel{{ID: "far-1", From: "X", To: "Z", Due: coldchain.Point(500)}},
	}
	// Build a planner that contains both lanes.
	withDistant, err := coldchain.NewPlanner(coldchain.Scenario{Lanes: append(sc.Lanes, distant)})
	if err != nil {
		fmt.Fprintln(os.Stderr, "combined planner:", err)
		os.Exit(1)
	}
	plan2, err := withDistant.Feasibility(sc.Lanes[0].Name, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "query:", err)
		os.Exit(1)
	}
	fmt.Printf("without distant lane: constraints=%d trips=%v parcels=%v\n",
		plan.Scope.Constraints, plan.Scope.Trips, plan.Scope.Parcels)
	fmt.Printf("with    distant lane: constraints=%d trips=%v parcels=%v\n",
		plan2.Scope.Constraints, plan2.Scope.Trips, plan2.Scope.Parcels)
	if plan.Scope.Constraints == plan2.Scope.Constraints {
		fmt.Println("scope unchanged: local re-check ignores the distant lane")
	}
}
