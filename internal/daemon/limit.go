package daemon

import (
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const (
	fieldTokens     = "max_tokens"
	fieldCompletion = "max_completion_tokens"
	fieldResponses  = "max_output_tokens"
	fieldOllama     = "num_predict"
	fieldGemini     = "maxOutputTokens"
)

var openAIFields = []string{fieldCompletion, fieldTokens, fieldResponses}

func barePath(path string) string {
	path, _, _ = strings.Cut(path, "?")
	return strings.TrimRight(path, "/")
}

func hasAnySuffix(path string, suffixes ...string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func isGeneration(rest string, record map[string]any) bool {
	path := barePath(rest)
	if hasAnySuffix(path, "/chat/completions", "/responses", "/messages", "/api/chat", "/api/generate", "/completions") {
		return true
	}
	if _, ok := core.GeminiModel(path); ok {
		return true
	}
	if hasAnySuffix(path, "/embeddings", "/moderations") || strings.Contains(path, "/images") || strings.Contains(path, "/audio") {
		return false
	}
	if _, ok := record["messages"].([]any); ok {
		return true
	}
	_, ok := record["prompt"].(string)
	return ok
}

func outputLimitField(provider core.Provider, rest string) string {
	path := barePath(rest)
	if provider == core.Ollama && hasAnySuffix(path, "/api/chat", "/api/generate") {
		return fieldOllama
	}
	if _, ok := core.GeminiModel(path); ok && provider == core.Gemini {
		return fieldGemini
	}
	if strings.HasSuffix(path, "/responses") {
		return fieldResponses
	}
	if provider == core.OpenAI && strings.HasSuffix(path, "/chat/completions") {
		return fieldCompletion
	}
	return fieldTokens
}

func applyOutputLimit(provider core.Provider, rest string, body *object, record map[string]any, limit int64) {
	primary := outputLimitField(provider, rest)
	switch primary {
	case fieldOllama:
		lowerNested(body, record, "options", []string{fieldOllama}, limit)
		lowerFields(body, record, limit)
		return
	case fieldGemini:
		parent := "generationConfig"
		if _, ok := record["generation_config"]; ok {
			parent = "generation_config"
		}
		lowerNested(body, record, parent, []string{fieldGemini, fieldResponses}, limit)
		return
	}
	if !lowerFields(body, record, limit) {
		body.setInt(primary, limit)
	}
}

func lowerNested(body *object, record map[string]any, parent string, names []string, limit int64) {
	nested := body.child(parent)
	values, _ := record[parent].(map[string]any)
	bounded, changed := false, nested.repeated
	for _, name := range names {
		current, ok := core.PositiveInt(values[name])
		if !ok {
			continue
		}
		bounded = true
		if current > limit {
			nested.setInt(name, limit)
			changed = true
		}
	}
	if !bounded {
		nested.setInt(names[0], limit)
		changed = true
	}
	if changed {
		body.set(parent, nested.bytes())
	}
}

func lowerFields(body *object, record map[string]any, limit int64) bool {
	bounded := false
	for _, name := range openAIFields {
		current, ok := core.PositiveInt(record[name])
		if !ok {
			continue
		}
		bounded = true
		if current > limit {
			body.setInt(name, limit)
		}
	}
	return bounded
}

func quoteCapped(pricing *core.Pricing, provider core.Provider, record map[string]any, draft core.Estimate) func(int64) store.Quote {
	return func(remaining int64) store.Quote {
		var requested *int64
		if ceiling, ok := core.OutputCeiling(record); ok {
			requested = &ceiling
		}
		fit := core.FitOutputBudget(pricing, provider, draft.Model, draft.InputTokens, requested, remaining)
		return store.Quote{OK: fit.OK, EstimateMicros: fit.CostMicros, OutputTokens: fit.OutputTokens, Rewrite: fit.Rewrite}
	}
}
