package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bundled(t *testing.T) *Pricing {
	t.Helper()
	pricing, err := LoadPricing("")
	if err != nil {
		t.Fatal(err)
	}
	return pricing
}

func decodeJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func micros(t *testing.T, usd float64) int64 {
	t.Helper()
	value, err := USDToMicros(usd)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func equal[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
}

func TestTokensAreHashed(t *testing.T) {
	token := GenerateToken(TokenPrefix)
	if !strings.HasPrefix(token.Token, "spndr_") || token.Hash != HashToken(token.Token) {
		t.Fatalf("unexpected token %+v", token)
	}
	if strings.Contains(token.Hash, token.Token[6:]) || HashToken(token.Token+"x") == token.Hash {
		t.Fatal("the hash must not hold or match another token")
	}
	if SecretEqual("a", "abc") || !SecretEqual("same", "same") {
		t.Fatal("SecretEqual is wrong")
	}
}

func TestBundledRates(t *testing.T) {
	pricing := bundled(t)
	equal(t, "version", pricing.Version, 2)
	equal(t, "mini", pricing.Price(OpenAI, "gpt-4o-mini", 1e6, 1e6, CacheTokens{}), micros(t, 0.75))
	for _, row := range []struct {
		provider Provider
		model    string
		want     Rate
	}{
		{OpenAI, "o1-pro", Rate{150, 600, true}},
		{OpenAI, "o1-pro-2025-03-19", Rate{150, 600, true}},
		{OpenAI, "o3-pro", Rate{20, 80, true}},
		{OpenAI, "gpt-4.5-preview", Rate{75, 150, true}},
		{OpenRouter, "openai/o1-pro", Rate{150, 600, true}},
		{OpenRouter, "vendor/gpt-4o-mini", Rate{0.15, 0.6, true}},
		{OpenAI, "not-a-real-model", Rate{150, 600, false}},
		{OpenRouter, "vendor/not-listed", Rate{150, 600, false}},
		{Anthropic, "claude-does-not-exist", Rate{15, 75, false}},
	} {
		equal(t, row.model, pricing.RateFor(row.provider, row.model), row.want)
	}
	equal(t, "ollama known", pricing.RateFor(Ollama, "llama3.1").Known, true)
	equal(t, "ollama custom", pricing.RateFor(Ollama, "custom-tag").Known, false)
	equal(t, "router max", pricing.MaxOutputFor(OpenRouter, "vendor/gpt-4o-mini"), 16_384)
	equal(t, "gpt-4o max", pricing.MaxOutputFor(OpenAI, "gpt-4o"), 16_384)
	equal(t, "unknown max", pricing.MaxOutputFor(OpenAI, "not-a-real-model"), 200_000)
	for _, info := range Providers {
		if info.ID == Ollama || info.ID == Custom {
			continue
		}
		if rate := pricing.RateFor(info.ID, "no-such-model"); rate.Input <= 0 || rate.Output <= 0 || rate.Known {
			t.Fatalf("%s has no price for an unknown model: %+v", info.ID, rate)
		}
	}
}

const legacyPricing = `{"version":1,"updated":"2026-11-30","models":[
	{"provider":"openai","id":"pricey-in","inputPerMillion":10,"outputPerMillion":4},
	{"provider":"openai","id":"pricey-out","inputPerMillion":1,"outputPerMillion":9}],
	"defaults":{"openai":{"inputPerMillion":3,"outputPerMillion":3},"anthropic":{"inputPerMillion":1,"outputPerMillion":1},
	"openrouter":{"inputPerMillion":1,"outputPerMillion":1},"ollama":{"inputPerMillion":0,"outputPerMillion":0}}}`

func TestOverrideFileFromVersionOne(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "pricing.json"), []byte(legacyPricing), 0o600); err != nil {
		t.Fatal(err)
	}
	table, err := LoadPricing(home)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "listed", table.RateFor(OpenAI, "pricey-in"), Rate{10, 4, true})
	equal(t, "floor", table.RateFor(OpenAI, "missing"), Rate{10, 9, false})
	equal(t, "fallback max", table.MaxOutputFor(OpenAI, "pricey-in"), 200_000)
	if table.RateFor(Gemini, "anything").Output <= 0 {
		t.Fatal("a provider that the old file does not name keeps the bundled default")
	}
	for name, text := range map[string]string{
		"duplicate": strings.Replace(legacyPricing, "pricey-out", "pricey-in", 1),
		"negative":  strings.Replace(legacyPricing, `"inputPerMillion":10`, `"inputPerMillion":-10`, 1),
		"provider":  strings.Replace(legacyPricing, `"provider":"openai","id":"pricey-in"`, `"provider":"nope","id":"x"`, 1),
		"json":      "{",
	} {
		if _, err := ParsePricing([]byte(text), "test", table); CodeOf(err) != "pricing" {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

func TestCustomProviderPrices(t *testing.T) {
	pricing := bundled(t).WithCustom(&CustomProvider{BaseURL: "http://127.0.0.1:1234/v1", InputPerMillion: 1, OutputPerMillion: 2})
	equal(t, "rate", pricing.RateFor(Custom, "anything"), Rate{1, 2, true})
	equal(t, "root", (&CustomProvider{BaseURL: "http://127.0.0.1:1234/v1/"}).Root(), "http://127.0.0.1:1234")
	for _, bad := range []CustomProvider{{BaseURL: "ftp://x"}, {BaseURL: "nope"}, {BaseURL: "http://u:p@x"}, {BaseURL: "http://x?a=1"}, {BaseURL: "http://x", InputPerMillion: -1}} {
		if bad.Validate() == nil {
			t.Fatalf("%+v was accepted", bad)
		}
	}
}

func TestFitOutputBudget(t *testing.T) {
	pricing := bundled(t)
	fit := FitOutputBudget(pricing, OpenAI, "unlisted-200k", 0, nil, 1_000_000)
	if !fit.OK || fit.OutputTokens <= 1024 || fit.OutputTokens >= 200_000 || fit.CostMicros > 1_000_000 || !fit.Rewrite {
		t.Fatalf("missing limit: %+v", fit)
	}
	if pricing.Price(OpenAI, "unlisted-200k", 0, fit.OutputTokens+1, CacheTokens{}) <= 1_000_000 {
		t.Fatal("the fit must be the largest one")
	}
	hundred, large := int64(100), int64(100_000)
	if fit := FitOutputBudget(pricing, OpenAI, "gpt-4o-mini", 2, &hundred, 1_000_000); !fit.OK || fit.OutputTokens != 100 || fit.Rewrite {
		t.Fatalf("requested limit: %+v", fit)
	}
	if fit := FitOutputBudget(pricing, OpenAI, "gpt-4o", 2, &large, 500_000); !fit.OK || fit.OutputTokens >= large || !fit.Rewrite || fit.CostMicros > 500_000 {
		t.Fatalf("clamped limit: %+v", fit)
	}
	if fit := FitOutputBudget(pricing, OpenAI, "gpt-4o", 0, nil, 5); fit.OK || fit.CostMicros <= 5 {
		t.Fatalf("no room: %+v", fit)
	}
}

func TestAnthropicCacheRates(t *testing.T) {
	pricing := bundled(t)
	cache := CacheTokens{Creation: 1e6, Read: 1e6}
	equal(t, "anthropic", pricing.Price(Anthropic, "claude-3-5-haiku-latest", 1e6, 0, cache), micros(t, 0.8+0.8*1.25+0.8*0.1))
	equal(t, "openai", pricing.Price(OpenAI, "gpt-4o-mini", 0, 0, cache), 0)
}

func TestEstimateRequest(t *testing.T) {
	pricing := bundled(t)
	body := decodeJSON(t, `{"model":"gpt-4o-mini","max_tokens":100,"messages":[{"role":"user","content":"abcd"}]}`)
	estimate := EstimateRequest(OpenAI, "/v1/chat/completions", body, 10, pricing)
	if estimate.Model != "gpt-4o-mini" || estimate.InputTokens != 2 || estimate.OutputTokens != 100 {
		t.Fatalf("got %+v", estimate)
	}
	gemini := EstimateRequest(Gemini, "/v1beta/models/gemini-3.8-flash:generateContent",
		decodeJSON(t, `{"contents":[{"parts":[{"text":"abcd"}]}],"generationConfig":{"maxOutputTokens":9}}`), 10, pricing)
	if gemini.Model != "gemini-3.8-flash" || gemini.OutputTokens != 9 || gemini.InputTokens != 1 {
		t.Fatalf("got %+v", gemini)
	}
	raw := EstimateRequest(OpenAI, "/x", nil, 10, pricing)
	if raw.Model != "unknown" || raw.InputTokens != 3 {
		t.Fatalf("got %+v", raw)
	}
}

func TestDecideCap(t *testing.T) {
	limit := func(value int64) *int64 { return &value }
	equal(t, "under", DecideCap(CapCheck{DailyCap: limit(1_000_000), DailySpent: 100, Estimate: 50}).OK, true)
	daily := DecideCap(CapCheck{DailyCap: limit(100), MonthlyCap: limit(1000), DailySpent: 80, MonthlySpent: 80, Estimate: 30})
	equal(t, "daily", daily.OK || daily.Period != Daily, false)
	monthly := DecideCap(CapCheck{MonthlyCap: limit(100), MonthlySpent: 90, Estimate: 20})
	equal(t, "monthly", monthly.OK || monthly.Period != Monthly, false)
}

func usageOf(t *testing.T, chunks ...string) *TokenUsage {
	t.Helper()
	var accumulator UsageAccumulator
	for _, chunk := range chunks {
		accumulator.Push([]byte(chunk))
	}
	usage := accumulator.Finish()
	if usage == nil {
		t.Fatal("no usage was found")
	}
	return usage
}

func TestUsageFromStreams(t *testing.T) {
	latest := usageOf(t, `data: {"choices":[{"delta":{"content":"SECRET"}}]}`+"\n\n",
		`data: {"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":4}}`+"\n\ndata: {\"choi",
		`ces":[],"usage":{"prompt_tokens":5,"completion_tokens":7}}`+"\n\ndata: [DONE]\n\n")
	if latest.Input != 5 || latest.Output != 7 || latest.CostUSD != nil {
		t.Fatalf("got %+v", latest)
	}
	responses := usageOf(t, `data: {"type":"response.completed","response":{"usage":{"input_tokens":20,"output_tokens":90000}}}`+"\n\n")
	if responses.Input != 20 || responses.Output != 90_000 {
		t.Fatalf("got %+v", responses)
	}
	router := usageOf(t, "data: {\"usage\":null}\n\n", `data: {"usage":{"prompt_tokens":100,"completion_tokens":40,"cost":0.42}}`)
	if router.Input != 100 || router.CostUSD == nil || *router.CostUSD != 0.42 {
		t.Fatalf("got %+v", router)
	}
	claude := usageOf(t,
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1,"cache_creation_input_tokens":1000,"cache_read_input_tokens":2000}}}`+"\n",
		`data: {"type":"message_delta","usage":{"output_tokens":7}}`+"\n")
	if *claude != (TokenUsage{Input: 10, Output: 7, CacheCreation: 1000, CacheRead: 2000}) {
		t.Fatalf("got %+v", claude)
	}
	gemini := usageOf(t, `data: {"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":6,"thoughtsTokenCount":2}}`+"\n\n")
	if gemini.Input != 4 || gemini.Output != 8 {
		t.Fatalf("got %+v", gemini)
	}
}

func TestExtractUsage(t *testing.T) {
	body := ExtractUsage(decodeJSON(t, `{"id":"x","usage":{"input_tokens":12,"output_tokens":90000}}`))
	if body == nil || body.Input != 12 || body.Output != 90_000 {
		t.Fatalf("got %+v", body)
	}
	text := ExtractUsage(decodeJSON(t, `{"usage":{"prompt_tokens":1,"completion_tokens":1,"cost":"0.42"}}`))
	if text == nil || text.CostUSD != nil {
		t.Fatalf("a text cost must be ignored: %+v", text)
	}
	if ExtractUsage(decodeJSON(t, `{"id":"x"}`)) != nil {
		t.Fatal("no usage must give nil")
	}
}

func TestClassifyEndpoint(t *testing.T) {
	for _, row := range []struct {
		provider Provider
		method   string
		path     string
		want     EndpointKind
	}{
		{OpenAI, "POST", "/v1/chat/completions", Priced}, {OpenAI, "POST", "/v1/responses/", Priced}, {OpenAI, "POST", "/v1/embeddings", Priced},
		{Anthropic, "POST", "/v1/messages", Priced}, {OpenRouter, "POST", "/api/v1/chat/completions", Priced},
		{Ollama, "POST", "/api/chat", Priced}, {Ollama, "POST", "/api/generate", Priced}, {Ollama, "POST", "/api/embed", Priced},
		{Ollama, "POST", "/v1/chat/completions", Priced}, {Ollama, "POST", "/v1/completions", Priced}, {Ollama, "POST", "/v1/embeddings", Priced},
		{Gemini, "POST", "/v1beta/models/gemini-3.8-flash:streamGenerateContent?alt=sse", Priced},
		{Gemini, "POST", "/v1beta/openai/chat/completions", Priced}, {Groq, "POST", "/v1/chat/completions", Priced},
		{Custom, "POST", "/v1/chat/completions", Priced}, {Gemini, "POST", "/v1beta/models/a/b:generateContent", Unpriced},
		{OpenAI, "GET", "/v1/models", ReadOnly}, {Ollama, "GET", "/api/tags", ReadOnly}, {OpenAI, "HEAD", "/v1/models/gpt-4o-mini", ReadOnly},
		{OpenAI, "POST", "/v1/images/generations", Unpriced}, {OpenAI, "POST", "/v1/audio/transcriptions", Unpriced},
		{OpenAI, "POST", "/v1/audio/speech", Unpriced}, {OpenAI, "POST", "/v1/fine_tuning/jobs", Unpriced},
		{OpenAI, "POST", "/v1/batches", Unpriced}, {OpenAI, "POST", "/v1/files", Unpriced}, {OpenAI, "DELETE", "/v1/files/1", Unpriced},
	} {
		equal(t, row.method+" "+row.path, ClassifyEndpoint(row.provider, row.method, row.path), row.want)
	}
}

func TestToCSV(t *testing.T) {
	equal(t, "csv", ToCSV([][]string{{"=cmd", "a,b"}}), "'=cmd,\"a,b\"\n")
}

func TestFormatUSD(t *testing.T) {
	for value, want := range map[int64]string{0: "$0.00", 1234: "$0.001234", 250_000: "$0.2500", 12_500_000: "$12.50"} {
		equal(t, want, FormatUSD(value), want)
	}
}

func TestPeriodStartIsUTC(t *testing.T) {
	now := time.Date(2026, 11, 30, 22, 0, 0, 0, time.FixedZone("x", -5*3600))
	equal(t, "daily", PeriodStart(Daily, now), "2026-12-01T00:00:00.000Z")
	equal(t, "monthly", PeriodStart(Monthly, now), "2026-12-01T00:00:00.000Z")
}

func TestConfigFromVersionOneIsKept(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(ConfigFile(home), []byte(`{"version":1,"port":9191,"host":"127.0.0.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := EnsureConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	if config.Port != 9191 || !config.Switchyard.Enabled || config.Switchyard.CodeNodes || config.Custom != nil {
		t.Fatalf("got %+v", config)
	}
	if err := os.WriteFile(ConfigFile(home), []byte(`{"version":1,"port":9191,"host":"0.0.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureConfig(home); CodeOf(err) != "config" {
		t.Fatalf("a public host was accepted: %v", err)
	}
}

func TestRedact(t *testing.T) {
	for _, secret := range []string{"spndr_abcdefghijk", "sk-ant-abcdefghijk", "sk-or-abcdefghijk", "sk-abcdefghijk", "gsk_abcdefghijk", "spndr_run_abcdefghij"} {
		if text := Redact("key " + secret + " end"); strings.Contains(text, secret) || !strings.Contains(text, "end") {
			t.Fatalf("got %q", text)
		}
	}
}
