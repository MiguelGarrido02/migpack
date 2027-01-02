package controller

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// device is one MIG placement a driver publishes.
type device struct {
	driver, pool, name, node string
	at                       planner.Placement
}

func (d *device) key() string { return deviceKey(d.driver, d.pool, d.name) }

func deviceKey(driver, pool, name string) string { return driver + "/" + pool + "/" + name }

type gpu struct {
	id    string // pool/counter set
	node  string
	model *geometry.Model
}

// inventory maps a driver's published MIG devices onto the planner's GPUs and placements.
type inventory struct {
	gpus    []gpu
	devices map[string]*device // the MIG devices migpack allocates
	others  map[string]*device // other devices that take a GPU's memory slices, such as the whole GPU
	at      map[planner.Placement]*device
}

var memorySlice = regexp.MustCompile(`(?i)memory.?slice.?(\d+)$`)

// newInventory reads the MIG placements in a driver's ResourceSlices. A physical GPU is a
// counter set of a pool; a placement is the run of memory-slice counters a device consumes.
// A pool counts once its newest generation is fully published, and a GPU once it publishes every
// placement of a known geometry untainted; any other device that consumes memory slices, such
// as the whole GPU or a profile variant like 1g.10gb+me, holds the placement with the same
// slices. Anything else is skipped and reported.
func newInventory(resourceSlices []resourceapi.ResourceSlice, driver string) (*inventory, []string) {
	latest := map[string][]*resourceapi.ResourceSlice{}
	for i := range resourceSlices {
		s := &resourceSlices[i]
		if s.Spec.Driver != driver {
			continue
		}
		switch ss := latest[s.Spec.Pool.Name]; {
		case len(ss) == 0 || s.Spec.Pool.Generation > ss[0].Spec.Pool.Generation:
			latest[s.Spec.Pool.Name] = []*resourceapi.ResourceSlice{s}
		case s.Spec.Pool.Generation == ss[0].Spec.Pool.Generation:
			latest[s.Spec.Pool.Name] = append(ss, s)
		}
	}
	type published struct {
		d       *device
		profile string // empty if the device is not a MIG instance
		mem     []int
	}
	var warnings []string
	found := map[string][]published{}
	profiles := map[string]map[string]bool{}
	nodes := map[string]string{}
	for _, pool := range slices.Sorted(maps.Keys(latest)) {
		ss := latest[pool]
		if n := ss[0].Spec.Pool.ResourceSliceCount; int64(len(ss)) != n {
			warnings = append(warnings, fmt.Sprintf("%s: %d of %d slices published", pool, len(ss), n))
			continue
		}
		for _, s := range ss {
			if s.Spec.NodeName == nil {
				continue
			}
			for _, d := range s.Spec.Devices {
				if len(d.ConsumesCounters) != 1 {
					continue
				}
				c := d.ConsumesCounters[0]
				var mem []int
				for name := range c.Counters {
					if m := memorySlice.FindStringSubmatch(name); m != nil {
						i, _ := strconv.Atoi(m[1])
						mem = append(mem, i)
					}
				}
				slices.Sort(mem)
				id := pool + "/" + c.CounterSet
				p := ""
				if attribute(d.Attributes, driver, "type") == "mig" {
					p = attribute(d.Attributes, driver, "profile")
				}
				if strings.ContainsAny(p, "+-") {
					p = "" // a variant, such as 1g.10gb+me, holds the slices of the plain profile
				}
				if p != "" {
					if profiles[id] == nil {
						profiles[id] = map[string]bool{}
					}
					profiles[id][p] = true
					if slices.ContainsFunc(d.Taints, func(t resourceapi.DeviceTaint) bool { return t.Effect != resourceapi.DeviceTaintEffectNone }) {
						warnings = append(warnings, fmt.Sprintf("%s: %s is tainted", id, d.Name))
						continue
					}
				} else if len(mem) == 0 {
					continue
				}
				nodes[id] = *s.Spec.NodeName
				found[id] = append(found[id], published{&device{driver: driver, pool: pool, name: d.Name, node: *s.Spec.NodeName}, p, mem})
			}
		}
	}

	inv := &inventory{devices: map[string]*device{}, others: map[string]*device{}, at: map[planner.Placement]*device{}}
	for _, id := range slices.Sorted(maps.Keys(profiles)) {
		m := modelFor(profiles[id])
		if m == nil {
			warnings = append(warnings, fmt.Sprintf("%s: no known MIG geometry offers %v", id, slices.Sorted(maps.Keys(profiles[id]))))
			continue
		}
		g := len(inv.gpus)
		at := map[planner.Placement]*device{}
		var others []*device
		usable := true
		for _, f := range found[id] {
			p, ok := placement(m, f.profile, f.mem)
			p.GPU = g
			switch {
			case !ok && f.profile == "":
				warnings = append(warnings, fmt.Sprintf("%s: %s takes memory slices %v, which no %s placement does", id, f.d.name, f.mem, m.Name))
				usable = false
			case !ok:
				warnings = append(warnings, fmt.Sprintf("%s: %s is not a valid %s placement", id, f.d.name, f.profile))
			case f.profile == "":
				f.d.at = p
				others = append(others, f.d)
			case at[p] != nil:
				warnings = append(warnings, fmt.Sprintf("%s: %s and %s are the same placement", id, at[p].name, f.d.name))
			default:
				f.d.at = p
				at[p] = f.d
			}
		}
		n := 0
		for _, pr := range m.Profiles {
			n += len(pr.Starts)
		}
		if len(at) < n {
			warnings = append(warnings, fmt.Sprintf("%s: publishes %d of the %d %s placements", id, len(at), n, m.Name))
			continue
		}
		if !usable {
			continue
		}
		inv.gpus = append(inv.gpus, gpu{id, nodes[id], m})
		for p, d := range at {
			inv.devices[d.key()] = d
			inv.at[p] = d
		}
		for _, d := range others {
			inv.others[d.key()] = d
		}
	}
	return inv, warnings
}

// placement is where a device with these memory slices sits. A device that is not a MIG
// instance (no profile) takes the profile with the same slices and the most compute.
func placement(m *geometry.Model, profile string, mem []int) (planner.Placement, bool) {
	at := planner.Placement{Profile: -1}
	if len(mem) == 0 || mem[len(mem)-1] != mem[0]+len(mem)-1 {
		return at, false
	}
	at.Start = mem[0]
	for i, pr := range m.Profiles {
		if (profile == "" || pr.Name == profile) && pr.MemSlices == len(mem) && slices.Contains(pr.Starts, at.Start) {
			at.Profile = i
		}
	}
	return at, at.Profile >= 0
}

// modelFor picks the first geometry that offers every profile a GPU publishes.
func modelFor(profiles map[string]bool) *geometry.Model {
	for _, name := range geometry.Names() {
		m, _ := geometry.Lookup(name)
		if !slices.ContainsFunc(slices.Collect(maps.Keys(profiles)), func(p string) bool { _, ok := m.Profile(p); return !ok }) {
			return m
		}
	}
	return nil
}

// attribute reads a string attribute, qualified by the driver's domain or not.
func attribute(attrs map[resourceapi.QualifiedName]resourceapi.DeviceAttribute, driver, name string) string {
	for _, k := range []string{name, driver + "/" + name} {
		if a, ok := attrs[resourceapi.QualifiedName(k)]; ok && a.StringValue != nil {
			return *a.StringValue
		}
	}
	return ""
}

func (inv *inventory) models() []*geometry.Model {
	ms := make([]*geometry.Model, len(inv.gpus))
	for i, g := range inv.gpus {
		ms[i] = g.model
	}
	return ms
}

func (inv *inventory) mask(d *device) uint8 {
	return inv.gpus[d.at.GPU].model.Profiles[d.at.Profile].Mask(d.at.Start)
}
