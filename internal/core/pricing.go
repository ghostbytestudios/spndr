package core

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"strings"
)

const (
	cacheWriteMultiplier  = 1.25
	cacheReadMultiplier   = 0.1
	fallbackMaxOutput     = 200_000
	absoluteOutputCeiling = 2_000_000
	minOutputTokens       = 1
)

//go:embed pricing.json
var bundledPricing []byte

type rateRow struct {
	InputPerMillion  *float64 `json:"inputPerMillion"`
	OutputPerMillion *float64 `json:"outputPerMillion"`
	MaxOutputTokens  *int64   `json:"maxOutputTokens"`
}

func (r rateRow) valid() bool {
	return r.InputPerMillion != nil && r.OutputPerMillion != nil &&
		*r.InputPerMillion >= 0 && *r.OutputPerMillion >= 0 &&
		(r.MaxOutputTokens == nil || *r.MaxOutputTokens > 0)
}

type pricingFile struct {
	Version int    `json:"version"`
	Updated string `json:"updated"`
	Models  []struct {
		Provider string `json:"provider"`
		ID       string `json:"id"`
		rateRow
	} `json:"models"`
	Defaults map[string]rateRow `json:"defaults"`
}

type Rate struct {
	Input  float64
	Output float64
	Known  bool
}

type catalogEntry struct {
	provider  Provider
	id        string
	rate      Rate
	maxOutput int64
}

type Pricing struct {
	Version    int
	Updated    string
	Source     string
	models     []catalogEntry
	unknown    map[Provider]Rate
	defaultMax map[Provider]int64
}

type CacheTokens struct {
	Creation int64
	Read     int64
}

func LoadPricing(home string) (*Pricing, error) {
	base, err := ParsePricing(bundledPricing, "bundled", nil)
	if err != nil {
		return nil, err
	}
	if home == "" {
		return base, nil
	}
	file := PricingOverrideFile(home)
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return base, nil
	}
	if err != nil {
		return nil, Errorf("pricing", "Could not read the pricing file %s: %v", file, err)
	}
	return ParsePricing(raw, file, base)
}

func ParsePricing(raw []byte, source string, base *Pricing) (*Pricing, error) {
	invalid := func(detail string) error {
		return Errorf("pricing", "Pricing file %s is invalid: %s", source, detail)
	}
	var file pricingFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, Errorf("pricing", "Could not read the pricing file %s: %v", source, err)
	}
	if file.Version < 1 || len(file.Updated) < 4 {
		return nil, invalid("version and updated are required")
	}
	table := &Pricing{
		Version:    file.Version,
		Updated:    file.Updated,
		Source:     source,
		unknown:    map[Provider]Rate{},
		defaultMax: map[Provider]int64{},
	}
	for _, info := range Providers {
		row, ok := file.Defaults[string(info.ID)]
		if !ok {
			if base == nil {
				if info.ID == Custom {
					table.defaultMax[info.ID] = fallbackMaxOutput
					continue
				}
				return nil, invalid("defaults has no row for " + string(info.ID))
			}
			table.unknown[info.ID] = base.unknown[info.ID]
			table.defaultMax[info.ID] = base.defaultMax[info.ID]
			continue
		}
		if !row.valid() {
			return nil, invalid("the default for " + string(info.ID) + " is not a price")
		}
		table.unknown[info.ID] = Rate{Input: *row.InputPerMillion, Output: *row.OutputPerMillion}
		table.defaultMax[info.ID] = fallbackMaxOutput
		if row.MaxOutputTokens != nil {
			table.defaultMax[info.ID] = *row.MaxOutputTokens
		}
	}
	seen := map[string]bool{}
	for _, model := range file.Models {
		provider, err := ParseProvider(model.Provider)
		id := strings.TrimSpace(model.ID)
		if err != nil || id == "" || len(id) > 200 || !model.valid() {
			return nil, invalid("the row for " + model.Provider + "/" + model.ID + " is not a price")
		}
		key := string(provider) + "\x00" + id
		if seen[key] {
			return nil, Errorf("pricing", "Pricing file %s lists %s/%s more than once.", source, provider, id)
		}
		seen[key] = true
		entry := catalogEntry{
			provider: provider,
			id:       id,
			rate:     Rate{Input: *model.InputPerMillion, Output: *model.OutputPerMillion, Known: true},
		}
		if model.MaxOutputTokens != nil {
			entry.maxOutput = *model.MaxOutputTokens
		}
		table.models = append(table.models, entry)
		floor := table.unknown[provider]
		floor.Input = math.Max(floor.Input, entry.rate.Input)
		floor.Output = math.Max(floor.Output, entry.rate.Output)
		table.unknown[provider] = floor
	}
	return table, nil
}

func (p *Pricing) WithCustom(custom *CustomProvider) *Pricing {
	next := *p
	next.unknown = map[Provider]Rate{}
	for provider, rate := range p.unknown {
		next.unknown[provider] = rate
	}
	if custom == nil {
		next.unknown[Custom] = Rate{}
		return &next
	}
	next.unknown[Custom] = Rate{Input: custom.InputPerMillion, Output: custom.OutputPerMillion, Known: true}
	return &next
}

func (p *Pricing) find(provider Provider, model string) *catalogEntry {
	suffix := model[strings.LastIndexByte(model, '/')+1:]
	for _, id := range []string{model, suffix} {
		for i := range p.models {
			if p.models[i].provider == provider && p.models[i].id == id {
				return &p.models[i]
			}
		}
	}
	for i := range p.models {
		if p.models[i].provider == provider && strings.HasSuffix(p.models[i].id, "/"+suffix) {
			return &p.models[i]
		}
	}
	return nil
}

func (p *Pricing) RateFor(provider Provider, model string) Rate {
	if entry := p.find(provider, model); entry != nil {
		return entry.rate
	}
	return p.unknown[provider]
}

func (p *Pricing) Known(provider, model string) bool {
	id, err := ParseProvider(provider)
	if err != nil {
		return true
	}
	return p.RateFor(id, model).Known
}

func (p *Pricing) MaxOutputFor(provider Provider, model string) int64 {
	if entry := p.find(provider, model); entry != nil && entry.maxOutput > 0 {
		return entry.maxOutput
	}
	return p.defaultMax[provider]
}

func (p *Pricing) Models(provider Provider) []string {
	var out []string
	for _, entry := range p.models {
		if entry.provider == provider {
			out = append(out, entry.id)
		}
	}
	return out
}

func (p *Pricing) Price(provider Provider, model string, input, output int64, cache CacheTokens) int64 {
	rate := p.RateFor(provider, model)
	in, out := float64(max(input, 0)), float64(max(output, 0))
	var creation, read float64
	if provider == Anthropic {
		creation, read = float64(max(cache.Creation, 0)), float64(max(cache.Read, 0))
	}
	usd := in/1e6*rate.Input +
		creation/1e6*rate.Input*cacheWriteMultiplier +
		read/1e6*rate.Input*cacheReadMultiplier +
		out/1e6*rate.Output
	micros := math.Floor(usd*MicrosPerUSD + 0.5)
	if math.IsNaN(micros) || micros > math.MaxInt64/4 {
		return math.MaxInt64 / 4
	}
	return int64(micros)
}
