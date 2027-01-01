# ADR 0002 — Simulation first, hardware last

- **Status:** Accepted
- **Date:** 2027-01-02

## Context

MIG-capable GPUs cost thousands of euros to buy and several euros an hour to rent. The
project has a minimal budget, and most of its questions — which placement policy wastes
least, when defragmentation pays off — depend on workload patterns, not on hardware.

## Decision

Every decision that can be made in simulation is made there. Costs the simulator cannot know
are parameters, swept to produce break-even curves. Hardware is rented once, in Phase 4, for
a time-boxed session with a spending cap, after Gates A and B have passed, running
experiments that were written and dry-run beforehand.

## Consequences

- Phases 0–3 cost nothing beyond a laptop and free CI.
- The simulator's results are only as good as its model, so the model's assumptions are
  written down next to each experiment, and Phase 4 re-runs the reports with measured values.
- If a gate fails, the project re-scopes before any money is spent.
