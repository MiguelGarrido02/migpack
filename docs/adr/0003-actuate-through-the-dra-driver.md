# ADR 0003 — Decide in migpack, actuate through the NVIDIA DRA driver

- **Status:** Accepted
- **Date:** 2027-01-02

## Context

Something has to create and destroy MIG instances on each node. migpack could drive NVML
itself, as nebuly-ai/nos did, or leave that to the NVIDIA DRA driver, whose `DynamicMIG`
feature already advertises every valid profile and placement to the scheduler, creates
instances when pods are prepared, destroys them on release and recovers orphaned partitions
after a crash. That feature is alpha.

## Decision

migpack decides; the DRA driver actuates. migpack does not run a node agent and does not call
NVML in production.

## Consequences

- migpack stays a control-plane component: a planner, a controller and a webhook.
- It follows the DRA driver's API as `DynamicMIG` matures, and pins its decisions in a form
  the Kubernetes scheduler accepts (an open question, see PLAN §12).
- The DRA driver destroys partitions it did not create, so migpack and any other MIG manager
  cannot share a node.
- Fallback, if `DynamicMIG` stalls or changes beyond use: a node agent driving NVML directly.
  `pkg/planner` does not depend on either, so only the actuation layer would change.
