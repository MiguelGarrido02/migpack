// Package probe measures what the simulator assumes about MIG, on real hardware (Phase 4).
package probe

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/go-nvml/pkg/nvml"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
)

// Profile is a GPU instance profile as NVML reports it.
type Profile struct {
	Profile    int         `json:"profile"` // NVML's GPU_INSTANCE_PROFILE_*
	ID         int         `json:"id"`      // as nvidia-smi mig -lgip prints it
	Name       string      `json:"name"`
	Slices     int         `json:"slices"` // compute slices
	MemoryMB   uint64      `json:"memoryMB"`
	Instances  int         `json:"instances"` // at most, on an idle GPU
	Placements []Placement `json:"placements"`
}

// Placement is where an instance may start and how many memory slices it takes.
type Placement struct {
	Start int `json:"start"`
	Size  int `json:"size"`
}

type Report struct {
	GPU      int       `json:"gpu"`
	Name     string    `json:"name"`
	Driver   string    `json:"driver"`
	MIG      bool      `json:"mig"`
	Profiles []Profile `json:"profiles"`
	Model    string    `json:"model,omitempty"` // the migpack geometry compared against
	Diffs    []string  `json:"diffs,omitempty"` // where NVML and that geometry disagree
	Extra    []string  `json:"extra,omitempty"` // profiles the geometry lacks, such as +me
}

// Namer returns NVML's name for a profile, or "" where the library cannot say.
type Namer func(dev nvml.Device, id int) string

// NVMLName reads the name from the v3 profile info, which drivers since R510 provide.
func NVMLName(dev nvml.Device, id int) string {
	info, ret := dev.GetGpuInstanceProfileInfoV(id).V3()
	if ret != nvml.SUCCESS {
		return ""
	}
	b := make([]byte, 0, len(info.Name))
	for _, c := range info.Name {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return strings.TrimPrefix(string(b), "MIG ")
}

var suffix = map[int]string{
	nvml.GPU_INSTANCE_PROFILE_1_SLICE_REV1:   "+me",
	nvml.GPU_INSTANCE_PROFILE_2_SLICE_REV1:   "+me",
	nvml.GPU_INSTANCE_PROFILE_1_SLICE_GFX:    "+gfx",
	nvml.GPU_INSTANCE_PROFILE_2_SLICE_GFX:    "+gfx",
	nvml.GPU_INSTANCE_PROFILE_3_SLICE_GFX:    "+gfx",
	nvml.GPU_INSTANCE_PROFILE_4_SLICE_GFX:    "+gfx",
	nvml.GPU_INSTANCE_PROFILE_1_SLICE_NO_ME:  "-me",
	nvml.GPU_INSTANCE_PROFILE_2_SLICE_NO_ME:  "-me",
	nvml.GPU_INSTANCE_PROFILE_1_SLICE_ALL_ME: "+me.all",
	nvml.GPU_INSTANCE_PROFILE_2_SLICE_ALL_ME: "+me.all",
}

// Placements lists every GPU instance profile the GPU offers and where each may start, and
// compares them with migpack's geometry for that GPU.
func Placements(lib nvml.Interface, index int, name Namer) (Report, error) {
	dev, err := device(lib, index)
	if err != nil {
		return Report{}, err
	}
	r := Report{GPU: index}
	r.Name, _ = dev.GetName()
	r.Driver, _ = lib.SystemGetDriverVersion()
	mode, _, ret := dev.GetMigMode()
	r.MIG = ret == nvml.SUCCESS && mode == nvml.DEVICE_MIG_ENABLE
	for id := range nvml.GPU_INSTANCE_PROFILE_COUNT {
		info, ret := dev.GetGpuInstanceProfileInfo(id)
		if ret == nvml.ERROR_NOT_SUPPORTED || ret == nvml.ERROR_INVALID_ARGUMENT {
			continue
		}
		if ret != nvml.SUCCESS {
			return r, fmt.Errorf("profile %d: %v", id, ret)
		}
		p := Profile{Profile: id, ID: int(info.Id), Slices: int(info.SliceCount), MemoryMB: info.MemorySizeMB, Instances: int(info.InstanceCount)}
		if p.Name = name(dev, id); p.Name == "" {
			p.Name = fmt.Sprintf("%dg.%dgb%s", p.Slices, int(math.Ceil(float64(info.MemorySizeMB)/1024)), suffix[id])
		}
		pls, ret := dev.GetGpuInstancePossiblePlacements(&info)
		if ret != nvml.SUCCESS {
			return r, fmt.Errorf("placements of %s: %v", p.Name, ret)
		}
		for _, pl := range pls {
			p.Placements = append(p.Placements, Placement{int(pl.Start), int(pl.Size)})
		}
		r.Profiles = append(r.Profiles, p)
	}
	r.compare()
	return r, nil
}

// compare checks the report against the first migpack geometry whose profiles NVML all offers.
func (r *Report) compare() {
	if len(r.Profiles) == 0 {
		r.Diffs = []string{"NVML reports no GPU instance profiles; is MIG on?"}
		return
	}
	byName := map[string]Profile{}
	for _, p := range r.Profiles {
		byName[p.Name] = p
	}
	var m *geometry.Model
	for _, n := range geometry.Names() {
		g, _ := geometry.Lookup(n)
		if !slices.ContainsFunc(g.Profiles, func(p geometry.Profile) bool { _, ok := byName[p.Name]; return !ok }) {
			m = g
			break
		}
	}
	if m == nil {
		r.Diffs = []string{"no migpack geometry has exactly these profile names"}
		return
	}
	r.Model = m.Name
	known := map[string]bool{}
	for _, g := range m.Profiles {
		known[g.Name] = true
		p := byName[g.Name]
		var starts []int
		for _, pl := range p.Placements {
			starts = append(starts, pl.Start)
			if pl.Size != g.MemSlices {
				r.Diffs = append(r.Diffs, fmt.Sprintf("%s@%d takes %d memory slices, migpack assumes %d", g.Name, pl.Start, pl.Size, g.MemSlices))
			}
		}
		if !slices.Equal(starts, g.Starts) {
			r.Diffs = append(r.Diffs, fmt.Sprintf("%s starts at %v, migpack assumes %v", g.Name, starts, g.Starts))
		}
		if p.Slices != g.SMSlices {
			r.Diffs = append(r.Diffs, fmt.Sprintf("%s has %d compute slices, migpack assumes %d", g.Name, p.Slices, g.SMSlices))
		}
	}
	for _, p := range r.Profiles {
		if !known[p.Name] {
			r.Extra = append(r.Extra, p.Name)
		}
	}
}

// Target is a profile at one start.
type Target struct {
	Profile string
	Start   int
}

// ParseTargets reads "3g.40gb@4,1g.10gb@5".
func ParseTargets(s string) ([]Target, error) {
	var out []Target
	for f := range strings.SplitSeq(s, ",") {
		name, at, ok := strings.Cut(strings.TrimSpace(f), "@")
		start, err := strconv.Atoi(at)
		if !ok || err != nil || name == "" {
			return nil, fmt.Errorf("target %q: want PROFILE@START", f)
		}
		out = append(out, Target{name, start})
	}
	return out, nil
}

// Step times one create-and-destroy cycle, in milliseconds.
type Step struct {
	Profile   string    `json:"profile"`
	Start     int       `json:"start"`
	Iter      int       `json:"iter"`
	At        time.Time `json:"at"`
	CreateGI  float64   `json:"createGI"`
	CreateCI  float64   `json:"createCI"`
	DestroyCI float64   `json:"destroyCI"`
	DestroyGI float64   `json:"destroyGI"`
	Err       string    `json:"err,omitempty"`
}

// ciProfile is the compute instance that takes the whole GPU instance, as nvidia-smi -cgi -C makes.
var ciProfile = map[int]int{
	1: nvml.COMPUTE_INSTANCE_PROFILE_1_SLICE, 2: nvml.COMPUTE_INSTANCE_PROFILE_2_SLICE,
	3: nvml.COMPUTE_INSTANCE_PROFILE_3_SLICE, 4: nvml.COMPUTE_INSTANCE_PROFILE_4_SLICE,
	6: nvml.COMPUTE_INSTANCE_PROFILE_6_SLICE, 7: nvml.COMPUTE_INSTANCE_PROFILE_7_SLICE,
	8: nvml.COMPUTE_INSTANCE_PROFILE_8_SLICE,
}

// Reconfig creates and destroys each target n times and reports every cycle. It never touches
// instances it did not create. With no targets, each profile is tried at its first placement.
func Reconfig(ctx context.Context, lib nvml.Interface, index int, targets []Target, n int, name Namer, emit func(Step)) error {
	r, err := Placements(lib, index, name)
	if err != nil {
		return err
	}
	if !r.MIG {
		return fmt.Errorf("MIG mode is off on GPU %d: run nvidia-smi -i %d -mig 1", index, index)
	}
	if len(targets) == 0 {
		for _, p := range r.Profiles {
			if len(p.Placements) > 0 {
				targets = append(targets, Target{p.Name, p.Placements[0].Start})
			}
		}
	}
	dev, _ := device(lib, index)
	type plan struct {
		t    Target
		info nvml.GpuInstanceProfileInfo
		pl   nvml.GpuInstancePlacement
	}
	var plans []plan
	for _, t := range targets {
		i := slices.IndexFunc(r.Profiles, func(p Profile) bool { return p.Name == t.Profile })
		if i < 0 {
			return fmt.Errorf("GPU %d has no profile %s", index, t.Profile)
		}
		p := r.Profiles[i]
		j := slices.IndexFunc(p.Placements, func(pl Placement) bool { return pl.Start == t.Start })
		if j < 0 {
			return fmt.Errorf("%s cannot start at %d", t.Profile, t.Start)
		}
		info, _ := dev.GetGpuInstanceProfileInfo(p.Profile)
		plans = append(plans, plan{t, info, nvml.GpuInstancePlacement{Start: uint32(t.Start), Size: uint32(p.Placements[j].Size)}})
	}
	for _, p := range plans {
		for it := range n {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			emit(cycle(dev, p.t, it, &p.info, &p.pl))
		}
	}
	return nil
}

func cycle(dev nvml.Device, t Target, it int, info *nvml.GpuInstanceProfileInfo, pl *nvml.GpuInstancePlacement) (s Step) {
	s = Step{Profile: t.Profile, Start: t.Start, Iter: it, At: time.Now()}
	ms := func(from time.Time) float64 { return float64(time.Since(from).Microseconds()) / 1000 }
	t0 := time.Now()
	gi, ret := dev.CreateGpuInstanceWithPlacement(info, pl)
	s.CreateGI = ms(t0)
	if ret != nvml.SUCCESS {
		s.Err = "create GPU instance: " + ret.Error()
		return s
	}
	defer func() {
		t0 := time.Now()
		if ret := gi.Destroy(); ret != nvml.SUCCESS {
			s.Err = strings.TrimPrefix(s.Err+"; destroy GPU instance: "+ret.Error(), "; ")
		}
		s.DestroyGI = ms(t0)
	}()
	t0 = time.Now()
	cinfo, ret := gi.GetComputeInstanceProfileInfo(ciProfile[int(info.SliceCount)], nvml.COMPUTE_INSTANCE_ENGINE_PROFILE_SHARED)
	if ret != nvml.SUCCESS {
		s.Err = "compute instance profile: " + ret.Error()
		return s
	}
	ci, ret := gi.CreateComputeInstance(&cinfo)
	s.CreateCI = ms(t0)
	if ret != nvml.SUCCESS {
		s.Err = "create compute instance: " + ret.Error()
		return s
	}
	t0 = time.Now()
	if ret := ci.Destroy(); ret != nvml.SUCCESS {
		s.Err = "destroy compute instance: " + ret.Error()
	}
	s.DestroyCI = ms(t0)
	return s
}

func device(lib nvml.Interface, index int) (nvml.Device, error) {
	dev, ret := lib.DeviceGetHandleByIndex(index)
	if ret != nvml.SUCCESS {
		return nil, fmt.Errorf("GPU %d: %v", index, ret)
	}
	return dev, nil
}
