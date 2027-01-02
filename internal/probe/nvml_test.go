package probe

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxa100"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxh100"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/server"
)

func noName(nvml.Device, int) string { return "" }

// NVIDIA's A100 mock carries the placements of the MIG user guide, which migpack's geometry
// follows; the +me profile is the one migpack does not model.
func a100(t *testing.T, mig bool) (*server.Server, *server.Device) {
	t.Helper()
	s := dgxa100.New()
	d := s.Devices[0].(*server.Device)
	if mig {
		d.MigMode = nvml.DEVICE_MIG_ENABLE
	}
	return s, d
}

func TestPlacementsMatchTheA100Geometry(t *testing.T) {
	s, _ := a100(t, true)
	r, err := Placements(s, 0, noName)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "a100" || len(r.Diffs) > 0 || !slices.Equal(r.Extra, []string{"1g.5gb+me"}) || !r.MIG {
		t.Fatalf("%+v", r)
	}
}

// The placements two H100s print for nvidia-smi mig -lgipp, where NVIDIA's mock has three wrong
// (NVIDIA/go-nvml#229): github.com/lasyard/docs devel/nvidia_smi.md and
// github.com/AlizeeChen11/mig-and-mps mig/README.md.
var h100Placements = map[int][]nvml.GpuInstancePlacement{
	nvml.GPU_INSTANCE_PROFILE_1_SLICE_REV2: {{Start: 0, Size: 2}, {Start: 2, Size: 2}, {Start: 4, Size: 2}, {Start: 6, Size: 2}},
	nvml.GPU_INSTANCE_PROFILE_3_SLICE:      {{Start: 0, Size: 4}, {Start: 4, Size: 4}},
	nvml.GPU_INSTANCE_PROFILE_7_SLICE:      {{Start: 0, Size: 8}},
}

func TestPlacementsMatchTheH100Geometry(t *testing.T) {
	s := dgxh100.New()
	d := s.Devices[0].(*server.Device)
	d.MigMode = nvml.DEVICE_MIG_ENABLE
	orig := d.GetGpuInstancePossiblePlacementsFunc
	d.GetGpuInstancePossiblePlacementsFunc = func(info *nvml.GpuInstanceProfileInfo) ([]nvml.GpuInstancePlacement, nvml.Return) {
		if pls, ok := h100Placements[int(info.Id)]; ok {
			return pls, nvml.SUCCESS
		}
		return orig(info)
	}
	r, err := Placements(s, 0, noName)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "h100" || len(r.Diffs) > 0 || !slices.Equal(r.Extra, []string{"1g.10gb+me"}) {
		t.Fatalf("%+v", r)
	}
}

func TestPlacementsReportWhereNVMLDisagrees(t *testing.T) {
	s, d := a100(t, true)
	orig := d.GetGpuInstancePossiblePlacementsFunc
	d.GetGpuInstancePossiblePlacementsFunc = func(info *nvml.GpuInstanceProfileInfo) ([]nvml.GpuInstancePlacement, nvml.Return) {
		if info.Id == nvml.GPU_INSTANCE_PROFILE_4_SLICE {
			return []nvml.GpuInstancePlacement{{Start: 0, Size: 4}, {Start: 4, Size: 4}}, nvml.SUCCESS
		}
		return orig(info)
	}
	r, err := Placements(s, 0, noName)
	if err != nil {
		t.Fatal(err)
	}
	if want := "4g.20gb starts at [0 4], migpack assumes [0]"; !slices.Contains(r.Diffs, want) {
		t.Fatalf("diffs %q, want %q", r.Diffs, want)
	}
}

func TestReconfigCyclesEveryProfileAndCleansUp(t *testing.T) {
	s, d := a100(t, true)
	var steps []Step
	if err := Reconfig(context.Background(), s, 0, nil, 3, noName, func(st Step) { steps = append(steps, st) }); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 7*3 {
		t.Fatalf("%d steps", len(steps))
	}
	for _, st := range steps {
		if st.Err != "" {
			t.Errorf("%+v", st)
		}
	}
	if len(d.GpuInstances) != 0 {
		t.Errorf("%d GPU instances left", len(d.GpuInstances))
	}
}

func TestReconfigAtChosenPlacements(t *testing.T) {
	s, _ := a100(t, true)
	targets, err := ParseTargets("3g.20gb@4, 1g.5gb@6")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := Reconfig(context.Background(), s, 0, targets, 1, noName, func(st Step) { got = append(got, st.Profile) }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"3g.20gb", "1g.5gb"}) {
		t.Errorf("%v", got)
	}
	for _, bad := range []string{"3g.20gb@2", "9g.1gb@0"} {
		ts, _ := ParseTargets(bad)
		if err := Reconfig(context.Background(), s, 0, ts, 1, noName, func(Step) {}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := ParseTargets("3g.20gb"); err == nil {
		t.Error("target without a start accepted")
	}
}

func TestReconfigRefusesWithoutMIG(t *testing.T) {
	s, _ := a100(t, false)
	err := Reconfig(context.Background(), s, 0, nil, 1, noName, func(Step) {})
	if err == nil || !strings.Contains(err.Error(), "-mig 1") {
		t.Fatalf("%v", err)
	}
}

// A failed compute instance still leaves no GPU instance behind.
func TestReconfigDestroysWhatItCreatedOnFailure(t *testing.T) {
	s, d := a100(t, true)
	orig := d.CreateGpuInstanceWithPlacementFunc
	d.CreateGpuInstanceWithPlacementFunc = func(info *nvml.GpuInstanceProfileInfo, pl *nvml.GpuInstancePlacement) (nvml.GpuInstance, nvml.Return) {
		gi, ret := orig(info, pl)
		gi.(*server.GpuInstance).CreateComputeInstanceFunc = func(*nvml.ComputeInstanceProfileInfo) (nvml.ComputeInstance, nvml.Return) {
			return nil, nvml.ERROR_INSUFFICIENT_RESOURCES
		}
		return gi, ret
	}
	var steps []Step
	targets, _ := ParseTargets("2g.10gb@2")
	if err := Reconfig(context.Background(), s, 0, targets, 2, noName, func(st Step) { steps = append(steps, st) }); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || !strings.Contains(steps[0].Err, "create compute instance") || len(d.GpuInstances) != 0 {
		t.Fatalf("%+v, %d left", steps, len(d.GpuInstances))
	}
}

// NVML will not destroy a GPU instance that still has a compute instance; the step says both
// were left behind.
func TestReconfigReportsWhatItLeaves(t *testing.T) {
	s, d := a100(t, true)
	orig := d.CreateGpuInstanceWithPlacementFunc
	d.CreateGpuInstanceWithPlacementFunc = func(info *nvml.GpuInstanceProfileInfo, pl *nvml.GpuInstancePlacement) (nvml.GpuInstance, nvml.Return) {
		gi, ret := orig(info, pl)
		g := gi.(*server.GpuInstance)
		create, destroy := g.CreateComputeInstanceFunc, g.DestroyFunc
		g.CreateComputeInstanceFunc = func(info *nvml.ComputeInstanceProfileInfo) (nvml.ComputeInstance, nvml.Return) {
			ci, ret := create(info)
			ci.(*server.ComputeInstance).DestroyFunc = func() nvml.Return { return nvml.ERROR_UNKNOWN }
			return ci, ret
		}
		g.DestroyFunc = func() nvml.Return {
			if len(g.ComputeInstances) > 0 {
				return nvml.ERROR_IN_USE
			}
			return destroy()
		}
		return gi, ret
	}
	var steps []Step
	targets, _ := ParseTargets("2g.10gb@2")
	if err := Reconfig(context.Background(), s, 0, targets, 1, noName, func(st Step) { steps = append(steps, st) }); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || !strings.Contains(steps[0].Err, "destroy compute instance") || !strings.Contains(steps[0].Err, "destroy GPU instance") {
		t.Fatalf("%+v", steps)
	}
}
