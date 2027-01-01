package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func TestRouting(t *testing.T) {
	route, ok := matchProvider(chatPath)
	if !ok || route.provider != core.OpenAI || route.rest != "/v1/chat/completions" {
		t.Fatalf("got %+v %v", route, ok)
	}
	if route, ok := matchProvider("/openai"); !ok || route.rest != "/" {
		t.Fatalf("got %+v %v", route, ok)
	}
	for _, path := range []string{"/health", "/openaix/v1", "/"} {
		if _, ok := matchProvider(path); ok {
			t.Fatalf("%s matched", path)
		}
	}
	if got := joinUpstream("https://api.openai.com/", "/v1/chat/completions", "x=1"); got != "https://api.openai.com/v1/chat/completions?x=1" {
		t.Fatal(got)
	}
	for path, want := range map[string]string{
		"/a/b/../c": "/a/c", "/a/%2e%2E/c": "/c", "/a/./b": "/a/b", "/../../x": "/x", "/a/b/..": "/a/", "/a//b": "/a//b", "/a%2Fb": "/a%2Fb",
	} {
		if got := cleanPath(path); got != want {
			t.Fatalf("%s: got %s, want %s", path, got, want)
		}
	}
	if got := withoutQueryKey("a=1&key=secret&k%65y=x&b=2", "key"); got != "a=1&b=2" {
		t.Fatal(got)
	}
}

func TestLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:8787": true, "localhost": true, "LOCALHOST:1": true, "[::1]:8787": true, "evil.example": false,
		"127.0.0.1.evil.example": false, "127.0.0.1:": false, "127.0.0.1:99999": false, "": false, "localhost:80a": false,
	} {
		if loopbackHost(host) != want {
			t.Fatalf("%q: want %v", host, want)
		}
	}
}

func TestPrepareBodyAddsUsageToChatStreams(t *testing.T) {
	raw := []byte(`{"model":"m","stream":true,"seed":12345678901234567890,"x":1.50}`)
	for _, provider := range []core.Provider{core.OpenAI, core.OpenRouter, core.Groq} {
		body := prepareBody(provider, raw, "application/json", "/v1/chat/completions")
		want := `{"model":"m","stream":true,"seed":12345678901234567890,"x":1.50,"stream_options":{"include_usage":true}}`
		if string(body.raw) != want || !body.stream {
			t.Fatalf("%s: got %s", provider, body.raw)
		}
	}
	for _, row := range []struct {
		provider core.Provider
		path     string
	}{{core.OpenAI, "/v1/responses"}, {core.Mistral, "/v1/chat/completions"}, {core.Custom, "/v1/chat/completions"}, {core.Anthropic, "/v1/messages"}} {
		if body := prepareBody(row.provider, raw, "application/json", row.path); string(body.raw) != string(raw) {
			t.Fatalf("%s %s changed the body: %s", row.provider, row.path, body.raw)
		}
	}
	kept := prepareBody(core.OpenAI, []byte(`{"stream":true,"stream_options":{"include_usage":false,"a":1}}`), "", "/v1/chat/completions")
	if string(kept.raw) != `{"stream":true,"stream_options":{"include_usage":true,"a":1}}` {
		t.Fatalf("got %s", kept.raw)
	}
}

func TestPrepareBodyRemovesRepeatedKeys(t *testing.T) {
	body := prepareBody(core.OpenAI, []byte(`{"max_tokens":9,"model":"a","max_tokens":1}`), "application/json", "/v1/chat/completions")
	if string(body.raw) != `{"max_tokens":1,"model":"a"}` {
		t.Fatalf("got %s", body.raw)
	}
	for _, text := range []string{"", "hello", "{", "[1]"} {
		if body := prepareBody(core.OpenAI, []byte(text), "application/json", "/x"); string(body.raw) != text || body.record != nil {
			t.Fatalf("%q: got %+v", text, body)
		}
	}
}

func TestOutputLimitField(t *testing.T) {
	for _, row := range []struct {
		provider core.Provider
		path     string
		want     string
	}{
		{core.OpenAI, "/v1/chat/completions", "max_completion_tokens"}, {core.OpenAI, "/v1/responses", "max_output_tokens"},
		{core.OpenAI, "/v1/completions", "max_tokens"}, {core.Anthropic, "/v1/messages", "max_tokens"},
		{core.OpenRouter, "/v1/chat/completions", "max_tokens"}, {core.Ollama, "/api/chat", "num_predict"},
		{core.Ollama, "/api/generate", "num_predict"}, {core.Ollama, "/v1/chat/completions", "max_tokens"},
		{core.Groq, "/v1/chat/completions", "max_tokens"}, {core.Gemini, "/v1beta/openai/chat/completions", "max_tokens"},
		{core.Gemini, "/v1beta/models/g:generateContent", "maxOutputTokens"},
	} {
		if got := outputLimitField(row.provider, row.path); got != row.want {
			t.Fatalf("%s %s: got %s", row.provider, row.path, got)
		}
	}
}

func TestApplyOutputLimit(t *testing.T) {
	for _, row := range []struct {
		provider core.Provider
		path     string
		limit    int64
		in, want string
	}{
		{core.OpenAI, "/v1/chat/completions", 400, `{"a":1}`, `{"a":1,"max_completion_tokens":400}`},
		{core.OpenAI, "/v1/chat/completions", 500, `{"max_tokens":100000,"a":1}`, `{"max_tokens":500,"a":1}`},
		{core.Anthropic, "/v1/messages", 32, `{}`, `{"max_tokens":32}`},
		{core.OpenAI, "/v1/responses", 64, `{}`, `{"max_output_tokens":64}`},
		{core.Ollama, "/api/chat", 128, `{"options":{"seed":1}}`, `{"options":{"seed":1,"num_predict":128}}`},
		{core.Ollama, "/api/chat", 128, `{}`, `{"options":{"num_predict":128}}`},
		{core.Gemini, "/v1beta/models/g:generateContent", 9, `{"generationConfig":{"maxOutputTokens":100}}`, `{"generationConfig":{"maxOutputTokens":9}}`},
		{core.Gemini, "/v1beta/models/g:generateContent", 9, `{"generation_config":{"max_output_tokens":100}}`, `{"generation_config":{"max_output_tokens":9}}`},
		{core.Gemini, "/v1beta/models/g:generateContent", 9, `{}`, `{"generationConfig":{"maxOutputTokens":9}}`},
		{core.OpenAI, "/v1/chat/completions", 10, `{"max_tokens":10}`, `{"max_tokens":10}`},
	} {
		var record map[string]any
		if err := json.Unmarshal([]byte(row.in), &record); err != nil {
			t.Fatal(err)
		}
		body := parseObject([]byte(row.in))
		applyOutputLimit(row.provider, row.path, body, record, row.limit)
		if got := string(body.bytes()); got != row.want {
			t.Fatalf("%s: got %s, want %s", row.in, got, row.want)
		}
	}
}

func TestIsGeneration(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1/chat/completions": true, "/v1/messages": true, "/v1/embeddings": false, "/v1/moderations": false,
		"/v1beta/models/g:generateContent": true, "/v1/images/generations": false,
	} {
		if isGeneration(path, map[string]any{"prompt": "x"}) != want {
			t.Fatalf("%s: want %v", path, want)
		}
	}
}

func TestAdminTokenShape(t *testing.T) {
	home := t.TempDir()
	token, err := EnsureAdminToken(home)
	if err != nil || strings.HasPrefix(token, "spndr_") {
		t.Fatalf("got %q %v", token, err)
	}
	if again, _ := EnsureAdminToken(home); again != token {
		t.Fatal("the token changed")
	}
	shaped := "spndr_" + strings.Repeat("a", 32)
	if !bearerMatchesAdmin(token, token) || bearerMatchesAdmin(token+"x", token) || bearerMatchesAdmin("short", token) || bearerMatchesAdmin(shaped, shaped) {
		t.Fatal("bearerMatchesAdmin is wrong")
	}
	if err := core.WritePrivate(adminTokenPath(home), []byte(shaped+"\n")); err != nil {
		t.Fatal(err)
	}
	if replaced, err := EnsureAdminToken(home); err != nil || replaced == shaped || replaced == token {
		t.Fatalf("got %q %v", replaced, err)
	}
}
