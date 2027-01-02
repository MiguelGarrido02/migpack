package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

// Experiment is a base configuration, the values to sweep by dotted path, and the seeds.
type Experiment struct {
	Base  map[string]any   `json:"base"`
	Sweep map[string][]any `json:"sweep"`
	Seeds []uint64         `json:"seeds"`
}

type Param struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

type Case struct {
	Params []Param `json:"params"`
	Config Config  `json:"config"`
}

func ParseExperiment(data []byte) (Experiment, error) {
	var x Experiment
	js, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return x, err
	}
	return x, strictDecode(js, &x)
}

// strictDecode rejects unknown fields and, unlike encoding/json, fields spelt in another case.
func strictDecode(js []byte, v any) error {
	return jsonv2.Unmarshal(js, v, jsonv2.RejectUnknownMembers(true))
}

// Cases expands the sweep into one run per combination and seed, in a stable order.
func (x Experiment) Cases() ([]Case, error) {
	keys := make([]string, 0, len(x.Sweep))
	for k, v := range x.Sweep {
		if len(v) == 0 {
			return nil, fmt.Errorf("sweep %s has no values", k)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	seeds := x.Seeds
	if len(seeds) == 0 {
		seeds = []uint64{1}
	}
	var runs []Case
	idx := make([]int, len(keys))
	for {
		params := make([]Param, len(keys))
		for i, k := range keys {
			params[i] = Param{k, x.Sweep[k][idx[i]]}
		}
		for _, seed := range seeds {
			cfg, err := x.config(params, seed)
			if err != nil {
				return nil, err
			}
			runs = append(runs, Case{params, cfg})
		}
		i := len(idx) - 1
		for ; i >= 0; i-- {
			if idx[i]++; idx[i] < len(x.Sweep[keys[i]]) {
				break
			}
			idx[i] = 0
		}
		if i < 0 {
			return runs, nil
		}
	}
}

func (x Experiment) config(params []Param, seed uint64) (Config, error) {
	var cfg Config
	js, err := json.Marshal(x.Base)
	if err != nil {
		return cfg, err
	}
	var m map[string]any
	if err := json.Unmarshal(js, &m); err != nil {
		return cfg, err
	}
	if m == nil {
		m = map[string]any{}
	}
	for _, p := range params {
		var v any // a copy: set may write into it when another key goes deeper
		if js, err = json.Marshal(p.Value); err == nil {
			err = json.Unmarshal(js, &v)
		}
		if err == nil {
			err = set(m, p.Key, v)
		}
		if err != nil {
			return cfg, err
		}
	}
	if _, ok := m["seed"]; ok {
		return cfg, errors.New("set seeds at the top level, not seed")
	}
	m["seed"] = seed
	if js, err = json.Marshal(m); err != nil {
		return cfg, err
	}
	if err := strictDecode(js, &cfg); err != nil {
		return cfg, fmt.Errorf("config: %w", err)
	}
	_, err = cfg.build()
	return cfg, err
}

func set(m map[string]any, path string, v any) error {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			if m[p] != nil {
				return fmt.Errorf("sweep %s: %s is not an object", path, p)
			}
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
	return nil
}

// Hash identifies a configuration, seed included.
func (c Config) Hash() string {
	js, _ := json.Marshal(c)
	sum := sha256.Sum256(js)
	return hex.EncodeToString(sum[:6])
}
