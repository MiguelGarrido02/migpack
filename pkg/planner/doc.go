// Package planner decides where MIG partitions go and when rearranging them pays off.
//
// It works at three levels, from cheapest to most expensive: Place a new request (L1),
// Replan the queue after a release (L2) and Defragment by moving jobs when a request is
// blocked (L3). See docs/PLAN.md, section 5.
//
// The package is pure: no I/O, no Kubernetes, no clocks. The simulator, the controller and
// the tests all drive the same code by passing state in.
package planner
