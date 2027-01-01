// Package geometry models how a MIG-capable GPU can be cut: its profiles, the memory and
// compute slices each one takes, and the placements where each may start.
//
// It knows nothing about jobs or time. Given what is allocated on a GPU, it answers what
// still fits and where — the arithmetic every planner and every fragmentation metric is built
// on. Placement tables record their provenance, because NVIDIA publishes them as text for
// some models only; see docs/PLAN.md, Phase 0.
package geometry
