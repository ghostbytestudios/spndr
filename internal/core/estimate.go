package core

import (
	"math"
	"strings"
	"unicode/utf16"
)

type Estimate struct {
	Model        string
	InputTokens  int64
	OutputTokens int64
	CostMicros   int64
}

func EstimateRequest(provider Provider, path string, body any, rawBytes int, pricing *Pricing) Estimate {
	record, ok := body.(map[string]any)
	out := Estimate{Model: modelOf(provider, path, record)}
	if ok {
		for key, value := range record {
			if key == "model" || key == "stream" || key == "stream_options" {
				continue
			}
			out.InputTokens += countStrings(value)
		}
		out.OutputTokens = DefaultOutputTokenEstimate
		if ceiling, ok := OutputCeiling(body); ok {
			out.OutputTokens = ceiling
		}
	} else if rawBytes > 0 {
		out.InputTokens = int64((rawBytes + 3) / 4)
	}
	out.CostMicros = pricing.Price(provider, out.Model, out.InputTokens, out.OutputTokens, CacheTokens{})
	return out
}

func modelOf(provider Provider, path string, record map[string]any) string {
	if provider == Gemini {
		if model, ok := GeminiModel(path); ok {
			return model
		}
	}
	model, _ := record["model"].(string)
	model = strings.TrimSpace(model)
	if model == "" {
		return "unknown"
	}
	return Truncate(model, 200)
}

func Truncate(text string, limit int) string {
	runes := 0
	for i := range text {
		if runes == limit {
			return text[:i]
		}
		runes++
	}
	return text
}

func EstimateTokens(text string) int64 {
	units := 0
	for _, r := range text {
		if n := utf16.RuneLen(r); n > 0 {
			units += n
		} else {
			units++
		}
	}
	return int64((units + 3) / 4)
}

func countStrings(value any) int64 {
	switch typed := value.(type) {
	case string:
		return EstimateTokens(typed)
	case []any:
		var total int64
		for _, item := range typed {
			total += countStrings(item)
		}
		return total
	case map[string]any:
		var total int64
		for key, item := range typed {
			if key == "model" || key == "stream" || key == "stream_options" {
				continue
			}
			total += countStrings(item)
		}
		return total
	}
	return 0
}

func PositiveInt(value any) (int64, bool) {
	number, ok := Number(value)
	if !ok || number <= 0 {
		return 0, false
	}
	return int64(math.Min(math.Floor(number), absoluteOutputCeiling*2)), true
}

func OutputCeiling(body any) (int64, bool) {
	record, ok := body.(map[string]any)
	if !ok {
		return 0, false
	}
	best, found := int64(0), false
	consider := func(value any) {
		if parsed, ok := PositiveInt(value); ok {
			best, found = max(best, parsed), true
		}
	}
	for _, key := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		consider(record[key])
	}
	if options, ok := record["options"].(map[string]any); ok {
		consider(options["num_predict"])
	}
	for _, name := range []string{"generationConfig", "generation_config"} {
		if config, ok := record[name].(map[string]any); ok {
			consider(config["maxOutputTokens"])
			consider(config["max_output_tokens"])
		}
	}
	return best, found
}

type OutputFit struct {
	OK           bool
	OutputTokens int64
	CostMicros   int64
	Rewrite      bool
}

const NoLimit = int64(math.MaxInt64)

func FitOutputBudget(pricing *Pricing, provider Provider, model string, input int64, requested *int64, remaining int64) OutputFit {
	cost := func(output int64) int64 {
		return pricing.Price(provider, model, input, output, CacheTokens{})
	}
	if pricing.RateFor(provider, model).Output == 0 {
		output := int64(DefaultOutputTokenEstimate)
		if requested != nil {
			output = *requested
		}
		total := cost(output)
		if total > remaining {
			return OutputFit{CostMicros: cost(0)}
		}
		return OutputFit{OK: true, OutputTokens: output, CostMicros: total}
	}
	ceiling := pricing.MaxOutputFor(provider, model)
	if requested != nil {
		ceiling = *requested
	}
	ceiling = min(ceiling, absoluteOutputCeiling)
	if inputOnly := cost(0); inputOnly > remaining {
		return OutputFit{CostMicros: inputOnly}
	}
	if minimum := cost(minOutputTokens); minimum > remaining || ceiling < minOutputTokens {
		return OutputFit{CostMicros: minimum}
	}
	low, high := int64(minOutputTokens), ceiling
	for low < high {
		middle := (low + high + 1) / 2
		if cost(middle) <= remaining {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return OutputFit{
		OK:           true,
		OutputTokens: low,
		CostMicros:   cost(low),
		Rewrite:      requested == nil || *requested > low,
	}
}
