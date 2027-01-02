package controller

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"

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
	devices map[string]*device
	at      map[planner.Placement]*device
}

var memorySlice = regexp.MustCompile(`(?i)memory.?slice.?(\d+)$`)

// newInventory reads the MIG placements in a driver's ResourceSlices. A physical GPU is a
// counter set of a pool; a placement is the run of memory-slice counters a device consumes.
// Devices that do not describe a placement the GPU's geometry allows are skipped and reported.
func newInventory(resourceSlices []resourceapi.ResourceSlice, driver string) (*inventory, []string) {
	generation := map[string]int64{}
	for _, s := range resourceSlices {
		if s.Spec.Driver == driver {
			generation[s.Spec.Pool.Name] = max(generation[s.Spec.Pool.Name], s.Spec.Pool.Generation)
		}
	}
	type published struct {
		d       *device
		gpu     string
		profile string
		mem     []int
	}
	var found []published
	profiles := map[string]map[string]bool{}
	nodes := map[string]string{}
	for _, s := range resourceSlices {
		if s.Spec.Driver != driver || s.Spec.NodeName == nil || s.Spec.Pool.Generation < generation[s.Spec.Pool.Name] {
			continue
		}
		for _, d := range s.Spec.Devices {
			if attribute(d.Attributes, driver, "type") != "mig" || len(d.ConsumesCounters) != 1 {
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
			id := s.Spec.Pool.Name + "/" + c.CounterSet
			p := attribute(d.Attributes, driver, "profile")
			if profiles[id] == nil {
				profiles[id] = map[string]bool{}
			}
			nodes[id] = *s.Spec.NodeName
			profiles[id][p] = true
			found = append(found, published{&device{driver: driver, pool: s.Spec.Pool.Name, name: d.Name, node: *s.Spec.NodeName}, id, p, mem})
		}
	}

	inv := &inventory{devices: map[string]*device{}, at: map[planner.Placement]*device{}}
	var warnings []string
	index := map[string]int{}
	for _, id := range slices.Sorted(maps.Keys(profiles)) {
		m := modelFor(profiles[id])
		if m == nil {
			warnings = append(warnings, fmt.Sprintf("%s: no known MIG geometry offers %v", id, slices.Sorted(maps.Keys(profiles[id]))))
			continue
		}
		index[id] = len(inv.gpus)
		inv.gpus = append(inv.gpus, gpu{id, nodes[id], m})
	}
	for _, f := range found {
		g, ok := index[f.gpu]
		if !ok {
			continue
		}
		m := inv.gpus[g].model
		p, _ := m.Profile(f.profile)
		at := planner.Placement{GPU: g, Profile: p, Start: -1}
		if len(f.mem) > 0 {
			at.Start = f.mem[0]
		}
		pr := m.Profiles[p]
		if len(f.mem) != pr.MemSlices || !slices.Contains(pr.Starts, at.Start) || f.mem[len(f.mem)-1] != at.Start+pr.MemSlices-1 {
			warnings = append(warnings, fmt.Sprintf("%s: %s is not a valid %s placement", f.gpu, f.d.name, f.profile))
			continue
		}
		if inv.at[at] != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %s and %s are the same placement", f.gpu, inv.at[at].name, f.d.name))
			continue
		}
		f.d.at = at
		inv.devices[f.d.key()] = f.d
		inv.at[at] = f.d
	}
	return inv, warnings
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
