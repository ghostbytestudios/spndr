package core

import (
	"bytes"
	"encoding/json"
	"math"
)

const maxUsageLine = 2_000_000

type TokenUsage struct {
	Input         int64
	Output        int64
	CacheCreation int64
	CacheRead     int64
	CostUSD       *float64
}

func (u *TokenUsage) Seen() bool {
	return u != nil && (u.Input > 0 || u.Output > 0 || u.CacheCreation > 0 || u.CacheRead > 0 ||
		(u.CostUSD != nil && *u.CostUSD > 0))
}

func Number(value any) (float64, bool) {
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	return number, !math.IsNaN(number) && !math.IsInf(number, 0)
}

func firstNumber(record map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if number, ok := Number(record[key]); ok {
			return number, true
		}
	}
	return 0, false
}

func count(number float64) int64 {
	if number < 0 {
		return 0
	}
	return int64(math.Min(math.Floor(number), 1e15))
}

func merge(into *TokenUsage, part *TokenUsage) *TokenUsage {
	if part == nil {
		return into
	}
	if into == nil {
		copied := *part
		return &copied
	}
	into.Input = max(into.Input, part.Input)
	into.Output = max(into.Output, part.Output)
	into.CacheCreation = max(into.CacheCreation, part.CacheCreation)
	into.CacheRead = max(into.CacheRead, part.CacheRead)
	if part.CostUSD != nil {
		into.CostUSD = part.CostUSD
	}
	return into
}

func ExtractUsage(payload any) *TokenUsage { return extractUsage(payload, 0) }

func extractUsage(payload any, depth int) *TokenUsage {
	if depth > 4 {
		return nil
	}
	if list, ok := payload.([]any); ok {
		var merged *TokenUsage
		for _, item := range list {
			merged = merge(merged, extractUsage(item, depth+1))
		}
		return merged
	}
	record, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	var merged *TokenUsage
	if usage, ok := record["usage"].(map[string]any); ok {
		merged = merge(merged, usageFromRecord(usage))
	}
	for _, key := range []string{"response", "message"} {
		if nested, ok := record[key].(map[string]any); ok {
			merged = merge(merged, extractUsage(nested, depth+1))
		}
	}
	if gemini, ok := record["usageMetadata"].(map[string]any); ok {
		merged = merge(merged, usageFromGemini(gemini))
	}
	if merged != nil {
		return merged
	}
	prompt, hasPrompt := firstNumber(record, "prompt_eval_count")
	output, hasOutput := firstNumber(record, "eval_count")
	if hasPrompt || hasOutput {
		return &TokenUsage{Input: count(prompt), Output: count(output)}
	}
	return nil
}

func usageFromRecord(usage map[string]any) *TokenUsage {
	input, hasInput := firstNumber(usage, "prompt_tokens", "input_tokens")
	output, hasOutput := firstNumber(usage, "completion_tokens", "output_tokens")
	creation, hasCreation := firstNumber(usage, "cache_creation_input_tokens")
	read, hasRead := firstNumber(usage, "cache_read_input_tokens")
	cost, hasCost := firstNumber(usage, "cost")
	if !hasInput && !hasOutput && !hasCreation && !hasRead && !hasCost {
		return nil
	}
	parsed := &TokenUsage{Input: count(input), Output: count(output), CacheCreation: count(creation), CacheRead: count(read)}
	if hasCost && cost >= 0 {
		parsed.CostUSD = &cost
	}
	return parsed
}

func usageFromGemini(usage map[string]any) *TokenUsage {
	sum := func(keys ...string) (total int64) {
		for _, key := range keys {
			if number, ok := Number(usage[key]); ok {
				total += count(number)
			}
		}
		return total
	}
	parsed := &TokenUsage{
		Input:  sum("promptTokenCount", "toolUsePromptTokenCount"),
		Output: sum("candidatesTokenCount", "thoughtsTokenCount"),
	}
	if parsed.Input == 0 && parsed.Output == 0 {
		return nil
	}
	return parsed
}

type UsageAccumulator struct {
	buffer []byte
	usage  *TokenUsage
}

func (a *UsageAccumulator) Push(chunk []byte) {
	a.buffer = append(a.buffer, chunk...)
	for {
		end := bytes.IndexByte(a.buffer, '\n')
		if end < 0 {
			break
		}
		a.consume(a.buffer[:end])
		a.buffer = a.buffer[end+1:]
	}
	if len(a.buffer) > maxUsageLine {
		a.buffer = nil
	}
}

func (a *UsageAccumulator) Finish() *TokenUsage {
	a.consume(a.buffer)
	a.buffer = nil
	return a.usage
}

func (a *UsageAccumulator) consume(line []byte) {
	payload := bytes.TrimSpace(line)
	if rest, ok := bytes.CutPrefix(payload, []byte("data:")); ok {
		payload = bytes.TrimSpace(rest)
	}
	payload = bytes.TrimPrefix(payload, []byte("["))
	payload = bytes.TrimPrefix(payload, []byte(","))
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || payload[0] != '{' {
		return
	}
	var value any
	if json.Unmarshal(payload, &value) != nil {
		return
	}
	a.usage = merge(a.usage, ExtractUsage(value))
}
