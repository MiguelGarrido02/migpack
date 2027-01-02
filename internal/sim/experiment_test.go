package sim

import (
	"strings"
	"testing"
)

const exp = `
base:
  cluster: [{model: h100, count: 2}]
  workload:
    synthetic: {jobs: 10, load: 0.5, medianDuration: 60, memoryGB: [{value: 10, weight: 1}]}
sweep:
  placement: [firstfit, minfrag]
  workload.synthetic.load: [0.5, 0.9]
seeds: [1, 2]
`

func TestCasesExpandSweepAndSeeds(t *testing.T) {
	x, err := ParseExperiment([]byte(exp))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := x.Cases()
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 8 {
		t.Fatalf("%d cases", len(cases))
	}
	c := cases[7]
	if c.Config.Placement != "minfrag" || c.Config.Workload.Synthetic.Load != 0.9 || c.Config.Seed != 2 {
		t.Errorf("last case %+v", c.Config)
	}
	if cases[0].Config.Hash() == cases[1].Config.Hash() {
		t.Error("seed does not change the hash")
	}
	if x.Base["cluster"] == nil || cases[0].Config.Workload.Synthetic.Load != 0.5 {
		t.Error("sweep leaked into the base")
	}
}

func TestExperimentErrors(t *testing.T) {
	bad := map[string]string{
		"typo in config":  strings.Replace(exp, "medianDuration", "median", 1),
		"typo at the top": exp + "seed: [1]\n",
		"empty sweep":     strings.Replace(exp, "[firstfit, minfrag]", "[]", 1),
		"scalar parent":   strings.Replace(exp, "workload.synthetic.load", "placement.x", 1),
		"bad value":       strings.Replace(exp, "minfrag", "worstfit", 1),
		"seed in base":    strings.Replace(exp, "base:\n", "base:\n  seed: 7\n", 1),
		"seed swept":      strings.Replace(exp, "sweep:\n", "sweep:\n  seed: [7, 8]\n", 1),
		"duplicate key":   strings.Replace(exp, "base:\n", "base:\n  placement: minfrag\n  placement: firstfit\n", 1),
		"key case":        strings.Replace(exp, "  placement: [", "  Placement: [", 1),
	}
	for name, src := range bad {
		x, err := ParseExperiment([]byte(src))
		if err == nil {
			_, err = x.Cases()
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Sweeping a value and a path inside it must not let one run's value leak into another's record.
func TestOverlappingSweepKeysKeepTheirValues(t *testing.T) {
	x, err := ParseExperiment([]byte(`
base:
  cluster: [{model: h100, count: 1}]
sweep:
  workload: [{synthetic: {jobs: 10, load: 0.5, medianDuration: 60, memoryGB: [{value: 10, weight: 1}]}}]
  workload.synthetic.load: [0.2, 0.9]
`))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := x.Cases()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := c.Params[0].Value.(map[string]any)["synthetic"].(map[string]any)["load"]; got != 0.5 {
			t.Errorf("case with load %v records a workload with load %v", c.Config.Workload.Synthetic.Load, got)
		}
	}
}
