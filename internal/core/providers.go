package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type Provider string

const (
	OpenAI     Provider = "openai"
	Anthropic  Provider = "anthropic"
	OpenRouter Provider = "openrouter"
	Gemini     Provider = "gemini"
	Groq       Provider = "groq"
	Mistral    Provider = "mistral"
	Together   Provider = "together"
	DeepSeek   Provider = "deepseek"
	XAI        Provider = "xai"
	Ollama     Provider = "ollama"
	Custom     Provider = "custom"
)

type AuthKind string

const (
	AuthBearer   AuthKind = "bearer"
	AuthXAPIKey  AuthKind = "x-api-key"
	AuthGoogle   AuthKind = "x-goog-api-key"
	AuthNone     AuthKind = "none"
	AuthOptional AuthKind = "optional"
)

type ProviderInfo struct {
	ID           Provider
	Label        string
	BaseURL      string
	Auth         AuthKind
	Wire         string
	SDKPath      string
	StreamUsage  bool
	DefaultModel string
	ModelHint    string
}

var Providers = []ProviderInfo{
	{ID: OpenAI, Label: "OpenAI", BaseURL: "https://api.openai.com", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, DefaultModel: "gpt-4o", ModelHint: "gpt-4o"},
	{ID: Anthropic, Label: "Anthropic", BaseURL: "https://api.anthropic.com", Auth: AuthXAPIKey, Wire: "anthropic", DefaultModel: "claude-sonnet-5-5", ModelHint: "claude-sonnet-5-5"},
	{ID: OpenRouter, Label: "OpenRouter", BaseURL: "https://openrouter.ai/api", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, ModelHint: "anthropic/claude-sonnet-5-5"},
	{ID: Gemini, Label: "Google Gemini", BaseURL: "https://generativelanguage.googleapis.com", Auth: AuthGoogle, Wire: "gemini", SDKPath: "/v1beta", ModelHint: "gemini-3.8-flash"},
	{ID: Groq, Label: "Groq", BaseURL: "https://api.groq.com/openai", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, ModelHint: "openai/gpt-oss-120b"},
	{ID: Mistral, Label: "Mistral", BaseURL: "https://api.mistral.ai", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", ModelHint: "mistral-large-4-0"},
	{ID: Together, Label: "Together AI", BaseURL: "https://api.together.xyz", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, ModelHint: "meta-llama/Llama-3.3-70B-Instruct-Turbo"},
	{ID: DeepSeek, Label: "DeepSeek", BaseURL: "https://api.deepseek.com", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, ModelHint: "deepseek-flash"},
	{ID: XAI, Label: "xAI", BaseURL: "https://api.x.ai", Auth: AuthBearer, Wire: "openai", SDKPath: "/v1", StreamUsage: true, ModelHint: "grok-4.7"},
	{ID: Ollama, Label: "Ollama", BaseURL: "http://127.0.0.1:11434", Auth: AuthNone, Wire: "openai", SDKPath: "/v1", ModelHint: "llama3.3"},
	{ID: Custom, Label: "Custom", Auth: AuthOptional, Wire: "openai", SDKPath: "/v1", ModelHint: "model-name"},
}

func Info(id Provider) ProviderInfo {
	for _, info := range Providers {
		if info.ID == id {
			return info
		}
	}
	return ProviderInfo{ID: id, Label: string(id), Auth: AuthBearer}
}

func ProviderNames() string {
	names := make([]string, len(Providers))
	for i, info := range Providers {
		names[i] = string(info.ID)
	}
	return strings.Join(names, ", ")
}

func ParseProvider(value string) (Provider, error) {
	for _, info := range Providers {
		if string(info.ID) == value {
			return info.ID, nil
		}
	}
	return "", Errorf("unknown_provider", "Unknown provider %q. Spndr knows %s.", value, ProviderNames())
}

func ProxyBaseURLs(port int) map[string]string {
	out := make(map[string]string, len(Providers))
	for _, info := range Providers {
		path := info.SDKPath
		if info.ID == Ollama {
			path = ""
		}
		out[string(info.ID)] = fmt.Sprintf("http://127.0.0.1:%d/%s%s", port, info.ID, path)
	}
	return out
}

type EndpointKind string

const (
	Priced   EndpointKind = "priced"
	ReadOnly EndpointKind = "readonly"
	Unpriced EndpointKind = "unpriced"
)

var pricedPaths = map[Provider][]string{
	OpenAI:     {"/v1/chat/completions", "/v1/responses", "/v1/embeddings"},
	Anthropic:  {"/v1/messages"},
	OpenRouter: {"/v1/chat/completions", "/api/v1/chat/completions"},
	Gemini:     {"/v1beta/openai/chat/completions"},
	Groq:       {"/v1/chat/completions"},
	Mistral:    {"/v1/chat/completions", "/v1/embeddings"},
	Together:   {"/v1/chat/completions", "/v1/embeddings"},
	DeepSeek:   {"/v1/chat/completions"},
	XAI:        {"/v1/chat/completions"},
	Ollama:     {"/api/chat", "/api/generate", "/api/embed", "/api/embeddings", "/v1/chat/completions", "/v1/completions", "/v1/embeddings"},
	Custom:     {"/v1/chat/completions", "/v1/completions", "/v1/embeddings"},
}

var geminiGenerate = regexp.MustCompile(`^/v1(?:beta)?/models/([A-Za-z0-9._-]+):(generateContent|streamGenerateContent)$`)

func GeminiModel(path string) (string, bool) {
	match := geminiGenerate.FindStringSubmatch(NormalizePath(path))
	if match == nil {
		return "", false
	}
	return match[1], true
}

func NormalizePath(path string) string {
	path, _, _ = strings.Cut(path, "?")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
		if path == "" {
			return "/"
		}
	}
	return path
}

func IsChatCompletions(path string) bool {
	return strings.HasSuffix(NormalizePath(path), "/chat/completions")
}

func ClassifyEndpoint(provider Provider, method, path string) EndpointKind {
	verb := strings.ToUpper(method)
	if verb == "GET" || verb == "HEAD" {
		return ReadOnly
	}
	if verb != "POST" {
		return Unpriced
	}
	clean := NormalizePath(path)
	if slices.Contains(pricedPaths[provider], clean) {
		return Priced
	}
	if provider == Gemini {
		if _, ok := GeminiModel(clean); ok {
			return Priced
		}
	}
	return Unpriced
}
