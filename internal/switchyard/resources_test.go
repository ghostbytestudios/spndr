package switchyard

import (
	"os"
	"strings"
	"testing"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func (b *bench) databaseHolds(text string) bool {
	b.t.Helper()
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(core.SwitchyardFile(b.home) + suffix)
		if err == nil && strings.Contains(string(raw), text) {
			return true
		}
	}
	return false
}

func TestVariables(t *testing.T) {
	b := newBench(t)
	made := b.call(201, "POST", "/variables", map[string]any{"name": "team_name", "value": "red", "description": "The team"})
	id := at(made, "item", "id").(string)
	b.wantError(409, "exists already", "POST", "/variables", map[string]any{"name": "team_name", "value": "x"})
	b.wantError(400, "lowercase", "POST", "/variables", map[string]any{"name": "Team", "value": "x"})
	b.call(200, "PUT", "/variables/"+id, map[string]any{"name": "team_name", "value": "blue"})
	if list := b.call(200, "GET", "/variables", nil); at(list, "variables", 0, "value") != "blue" {
		t.Fatal(list)
	}
	b.call(404, "PUT", "/variables/nope", map[string]any{"name": "a", "value": "x"})
	b.call(200, "DELETE", "/variables/"+id, nil)
	b.call(404, "DELETE", "/variables/"+id, nil)
}

func TestConnections(t *testing.T) {
	b := newBench(t)
	const secret = "a-very-secret-value-9876"
	made := b.call(201, "POST", "/connections", map[string]any{"name": "tickets", "kind": "header", "host": "https://API.example.com/v1/x", "param": "X-API-Key", "secret": secret})
	id := at(made, "item", "id").(string)
	if at(made, "item", "host") != "api.example.com" || at(made, "item", "hint") != "…9876" || at(made, "item", "usedBy") != 0.0 || strings.Contains(encode(made), secret) {
		t.Fatal(made)
	}
	if stored, _ := b.keys.Get(connectionAccount(id)); stored != secret || b.databaseHolds(secret) {
		t.Fatal("the secret is not only in the keychain")
	}
	for part, body := range map[string]map[string]any{
		"lowercase":          {"name": "Bad", "kind": "bearer", "host": "a.com", "secret": "x"},
		"No connection type": {"name": "a", "kind": "magic", "host": "a.com", "secret": "x"},
		"needs a host":       {"name": "a", "kind": "bearer", "host": " ", "secret": "x"},
		"Type the host only": {"name": "a", "kind": "bearer", "host": "a b", "secret": "x"},
		"secret value":       {"name": "a", "kind": "bearer", "host": "a.com", "secret": " "},
		"cannot set":         {"name": "a", "kind": "header", "host": "a.com", "param": "Host", "secret": "x"},
		"header name":        {"name": "a", "kind": "header", "host": "a.com", "secret": "x"},
		"query parameter":    {"name": "a", "kind": "query", "host": "a.com", "param": "a b", "secret": "x"},
		"without a colon":    {"name": "a", "kind": "basic", "host": "a.com", "param": "a:b", "secret": "x"},
		"one line":           {"name": "a", "kind": "bearer", "host": "a.com", "secret": "x\ny"},
	} {
		b.wantError(400, part, "POST", "/connections", body)
	}
	b.wantError(409, "exists already", "POST", "/connections", map[string]any{"name": "tickets", "kind": "bearer", "host": "a.com", "secret": "x"})

	graph := `{"nodes":[{"id":"h","name":"Call","type":"http","position":{"x":0,"y":0},"config":{"url":"https://api.example.com","connectionId":"` + id + `"}}],"edges":[]}`
	workflow := b.workflow(graph)
	if list := b.call(200, "GET", "/connections", nil); at(list, "connections", 0, "usedBy") != 1.0 {
		t.Fatal(list)
	}
	b.wantError(400, "secret again", "PUT", "/connections/"+id, map[string]any{"name": "tickets", "kind": "bearer", "host": "evil.example.com"})
	changed := b.call(200, "PUT", "/connections/"+id, map[string]any{"name": "tickets2", "kind": "bearer", "host": "api.example.com"})
	if at(changed, "item", "hint") != "…9876" || at(changed, "item", "param") != "" {
		t.Fatal(changed)
	}
	b.call(200, "DELETE", "/connections/"+id, nil)
	if stored, _ := b.keys.Get(connectionAccount(id)); stored != "" {
		t.Fatal("the secret stayed in the keychain")
	}
	b.wantError(400, "connection that does not exist", "PUT", "/workflows/"+workflow, map[string]any{"graph": b.call(200, "GET", "/workflows/"+workflow+"/export", nil)["graph"]})
}

func TestToolsAndServers(t *testing.T) {
	b := newBench(t)
	link := at(b.call(201, "POST", "/connections", map[string]any{"name": "a", "kind": "bearer", "host": "a.com", "secret": "0123456789"}), "item", "id").(string)
	made := b.call(201, "POST", "/tools", map[string]any{"name": "tickets.create", "description": "Makes a ticket", "method": "POST", "url": "https://a.com", "headers": map[string]any{"X-A": "b"}, "connectionId": link})
	id := at(made, "item", "id").(string)
	if at(made, "item", "parameters", "type") != "object" || at(made, "item", "headers", "X-A") != "b" {
		t.Fatal(made)
	}
	base := map[string]any{"name": "x", "description": "d", "method": "GET", "url": "https://a.com"}
	for part, change := range map[string]map[string]any{
		"One dot": {"name": "a.b.c"}, "built-in": {"name": "kb.search"}, "description": {"description": ""}, "not available": {"method": "TRACE"},
		"must start with": {"url": "ftp://a"}, `"type": "object"`: {"parameters": map[string]any{"type": "array"}}, "JSON Schema": {"parameters": []int{1}},
		"valid header name": {"headers": map[string]any{"bad name": "x"}}, "text value": {"headers": map[string]any{"X": 1}}, "does not exist": {"connectionId": "nope"},
	} {
		body := map[string]any{}
		for key, value := range base {
			body[key] = value
		}
		for key, value := range change {
			body[key] = value
		}
		b.wantError(400, part, "POST", "/tools", body)
	}
	b.wantError(409, "exists already", "POST", "/tools", map[string]any{"name": "tickets.create", "description": "d", "method": "GET", "url": "https://a.com"})
	b.wantError(400, "starts with", "POST", "/mcp", map[string]any{"name": "tickets", "url": "https://m.com"})
	b.wantError(400, "built-in", "POST", "/mcp", map[string]any{"name": "kb", "url": "https://m.com"})
	b.wantError(400, "must start with", "POST", "/mcp", map[string]any{"name": "docs", "url": "nope"})

	server := b.call(201, "POST", "/mcp", map[string]any{"name": "docs", "url": "https://m.com/mcp", "connectionId": link})
	if at(server, "item", "status") != "ok" || at(server, "item", "tools", 0, "description") != "Secret of 10 characters" || at(server, "item", "syncedAt") == nil {
		t.Fatal(server)
	}
	b.wantError(400, "MCP server", "POST", "/tools", map[string]any{"name": "docs.more", "description": "d", "method": "GET", "url": "https://a.com"})
	broken := b.call(201, "POST", "/mcp", map[string]any{"name": "docs", "url": "https://broken.com/mcp"})
	serverID := at(broken, "item", "id").(string)
	if serverID != at(server, "item", "id") || at(broken, "item", "status") != "error" || at(broken, "item", "error") != "The server did not answer." || at(broken, "item", "connectionId") != nil {
		t.Fatal(broken)
	}
	if again := b.call(200, "POST", "/mcp/"+serverID+"/sync", nil); at(again, "item", "status") != "error" {
		t.Fatal(again)
	}
	b.call(404, "POST", "/mcp/nope/sync", nil)
	b.call(200, "DELETE", "/mcp/"+serverID, nil)
	b.call(200, "DELETE", "/connections/"+link, nil)
	list := b.call(200, "GET", "/tools", nil)
	if at(list, "tools", 0, "connectionId") != nil || len(list["builtin"].([]any)) != 3 {
		t.Fatal(list)
	}
	b.call(200, "PUT", "/tools/"+id, map[string]any{"name": "tickets.make", "description": "Makes", "method": "PUT", "url": "{{ $vars.base }}/x"})
	b.call(200, "DELETE", "/tools/"+id, nil)
}

func TestAPIKeys(t *testing.T) {
	b := newBench(t)
	b.wantError(400, "needs a name", "POST", "/api-keys", map[string]any{"name": " "})
	b.wantError(400, "maximum of 60", "POST", "/api-keys", map[string]any{"name": strings.Repeat("a", 61)})
	made := b.call(201, "POST", "/api-keys", map[string]any{"name": "Script"})
	key, id := made["key"].(string), at(made, "item", "id").(string)
	if !strings.HasPrefix(key, "sy_") || len(key) != 35 || at(made, "item", "hint") != key[:7] || b.databaseHolds(key) {
		t.Fatal(made)
	}
	if list := encode(b.call(200, "GET", "/api-keys", nil)); strings.Contains(list, key) || !strings.Contains(list, `"lastUsedAt":null`) {
		t.Fatal(list)
	}
	b.publicCall(200, "GET", "/v1/workflows", nil, "Authorization", "Bearer "+key)
	if list := b.call(200, "GET", "/api-keys", nil); at(list, "keys", 0, "lastUsedAt") == nil {
		t.Fatal(list)
	}
	for _, header := range []string{"", "Bearer ", "Bearer sy_wrong", "Basic " + key} {
		if body := b.publicCall(401, "GET", "/v1/workflows", nil, "Authorization", header); at(body, "error", "code") != "unauthorized" {
			t.Fatal(body)
		}
	}
	for range maxKeys - 1 {
		b.call(201, "POST", "/api-keys", map[string]any{"name": "More"})
	}
	b.wantError(409, "20 API keys", "POST", "/api-keys", map[string]any{"name": "Too many"})
	b.call(200, "DELETE", "/api-keys/"+id, nil)
	b.publicCall(401, "GET", "/v1/workflows", nil, "Authorization", "Bearer "+key)
	b.call(404, "DELETE", "/api-keys/"+id, nil)
}
