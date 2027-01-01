// Package sim is a discrete-event simulator of a MIG cluster: requests arrive, partitions
// become ready after a creation latency, jobs end, partitions are released and jobs are
// moved, with every cost drawn from a parameterised cost model.
//
// It exists so that placement and defragmentation policies can be compared, and their
// break-even costs found, without hardware. See docs/PLAN.md, section 9.
package sim
