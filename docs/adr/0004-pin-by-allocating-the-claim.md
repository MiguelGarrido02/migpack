# ADR 0004 — Pin a placement by allocating the claim

- **Status:** Accepted
- **Date:** 2027-01-02

## Context

migpack chooses a MIG device: a profile at one start on one GPU. kube-scheduler must end up
with exactly that device. A claim's spec is immutable, and CEL selectors cannot see a
device's name or its placement, which NVIDIA's driver does not publish as an attribute.

## Decision

migpack allocates the claim itself, as kube-scheduler would: the delete-protection
finalizer, then `status.allocation` with the device and a node selector, and `reservedFor`
the pod. Then it lifts the pod's scheduling gate. Pods are gated at admission by a
`MutatingAdmissionPolicy`, so no webhook runs.

Verified on kind: kube-scheduler honours the allocation, accounts for its counters when it
allocates other claims, and deallocates the claim when the pod goes.

## Consequences

- No scheduler plugin or fork, and no selector on the placement.
- Writing an allocation needs `update` on `resourceclaims/binding` (Kubernetes 1.36).
- If the pod cannot run on that node, kube-scheduler drops the allocation and allocates the
  claim itself. migpack therefore plans only on nodes that the pod's node selector, required
  affinity and tolerations accept; other reasons, such as CPU the node lacks, still lead there.
- migpack does not evaluate device selectors, so a claim with one stays gated.
- Only one migpack may run: two would hand out the same slices. kube-scheduler is a second
  allocator for pods migpack does not manage, and the two can pick the same device at once.
