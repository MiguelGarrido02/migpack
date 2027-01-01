# ADR 0001 — Go for all runtime code

- **Status:** Accepted
- **Date:** 2027-01-02

## Context

migpack has four pieces that run: a planner, a discrete-event simulator, a Kubernetes
controller and a hardware probe. The planner must be the same code in all three harnesses
(simulator, simulated cluster, real GPU), so the pieces cannot be split across languages
without duplicating it.

## Decision

All runtime code is Go. Python is allowed only under `analysis/`, for plots over results that
Go code has already written.

## Consequences

- The controller uses client-go, controller-runtime and the DRA API types directly, the same
  libraries the NVIDIA DRA driver, Kueue and KAI Scheduler use.
- The probe uses go-nvml and its mocks, so it is tested without a GPU.
- The geometry model can be shared with gpu-sim, which is also Go.
- Plotting stays in Python, where the tools are better, without any result depending on it.
- Rejected: Python for the simulator (a second implementation of the planner, and slower
  sweeps); Rust (sound, but every system migpack integrates with is Go).
