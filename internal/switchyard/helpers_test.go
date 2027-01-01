package switchyard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

func TestMain(m *testing.M) {
	if os.Getenv("SWITCHYARD_FAKE_ENGINE") == "1" || filepath.Base(os.Args[0]) == "spndr-engine.exe" {
		fakeEngine(os.Args[len(os.Args)-1])
		return
	}
	scheduleEvery = 50 * time.Millisecond
	flushEvery = 20 * time.Millisecond
	cancelGrace = time.Second
	costDelay = 20 * time.Millisecond
	maxRunEvents = 2000
	os.Exit(m.Run())
}

func emit(value any) {
	raw, _ := json.Marshal(value)
	fmt.Println(string(raw))
}

func emitEvent(fields map[string]any) { emit(map[string]any{"type": "event", "event": fields}) }

func fakeEngine(command string) {
	reader := bufio.NewReaderSize(os.Stdin, 1<<20)
	switch command {
	case "version":
		fmt.Println("spndr-engine " + core.Version)
		return
	case "languages":
		emit(map[string]any{"languages": []map[string]any{{"id": "python", "ok": true, "message": nil}, {"id": "javascript", "ok": true, "message": nil}, {"id": "typescript", "ok": false, "message": "Install Node.js."}}})
		return
	case "check":
		var request struct {
			Graph json.RawMessage `json:"graph"`
		}
		_ = json.NewDecoder(reader).Decode(&request)
		parsed, err := parseGraph(request.Graph)
		if err != nil || len(parsed.Nodes) == 0 {
			emit(map[string]any{"ok": false, "error": "Invalid workflow: the graph needs a node."})
			return
		}
		emit(map[string]any{"ok": true, "graph": request.Graph, "warnings": []string{}})
		return
	case "mcp-list":
		var request struct {
			URL        string            `json:"url"`
			Connection *engineConnection `json:"connection"`
			Net        struct {
				AllowPrivate bool `json:"allowPrivate"`
			} `json:"net"`
		}
		_ = json.NewDecoder(reader).Decode(&request)
		if strings.Contains(request.URL, "broken") {
			emit(map[string]any{"ok": false, "error": "The server did not answer."})
			return
		}
		description := "No secret"
		if request.Connection != nil {
			description = "Secret of " + fmt.Sprint(len(request.Connection.Secret)) + " characters"
		}
		emit(map[string]any{"ok": true, "tools": []map[string]any{{"name": "find", "description": description, "inputSchema": map[string]any{"type": "object"}}}})
		return
	}
	line, _ := reader.ReadBytes('\n')
	var request struct {
		Graph     json.RawMessage `json:"graph"`
		Input     map[string]any  `json:"input"`
		Snapshot  json.RawMessage `json:"snapshot"`
		Approvals []struct {
			NodeID   string `json:"nodeId"`
			Decision string `json:"decision"`
			Comment  string `json:"comment"`
		} `json:"approvals"`
	}
	if json.Unmarshal(line, &request) != nil {
		os.Exit(2)
	}
	said, _ := request.Input["text"].(string)
	emitEvent(map[string]any{"type": "run.started", "resumed": string(request.Snapshot) != "null", "t": 0})
	cancelled := make(chan struct{})
	go func() {
		_, _ = reader.ReadBytes('\n')
		close(cancelled)
	}()
	switch said {
	case "echo":
		emit(map[string]any{"type": "result", "status": "succeeded", "snapshot": nil, "output": json.RawMessage(line), "tokens": 7})
		return
	case "crash":
		fmt.Fprintln(os.Stderr, "the engine broke")
		os.Exit(1)
	case "hang":
		<-cancelled
		emit(map[string]any{"type": "result", "status": "cancelled", "snapshot": nil, "output": nil, "tokens": 3})
		return
	case "stubborn":
		time.Sleep(time.Minute)
		return
	case "flood":
		for index := range 5000 {
			emitEvent(map[string]any{"type": "node.log", "nodeId": "a", "stream": "stdout", "text": "x", "t": index})
		}
		<-cancelled
		return
	case "fail":
		emit(map[string]any{"type": "result", "status": "failed", "snapshot": nil, "output": nil, "error": "The node broke.", "tokens": 1})
		return
	}
	parsed, _ := parseGraph(request.Graph)
	nodes := map[string]any{}
	for _, n := range parsed.Nodes {
		if n.Type == "approval" {
			decided := ""
			for _, approval := range request.Approvals {
				if approval.NodeID == n.ID {
					decided = approval.Decision + ":" + approval.Comment
				}
			}
			if decided == "" {
				nodes[n.ID] = map[string]any{"status": "waiting"}
				emitEvent(map[string]any{"type": "node.waiting", "nodeId": n.ID, "message": n.Config.Message, "t": 5})
				emitEvent(map[string]any{"type": "run.completed", "status": "waiting", "tokens": 4, "costUsd": 0, "t": 5})
				emit(map[string]any{"type": "result", "status": "waiting", "snapshot": map[string]any{"nodes": nodes, "revisions": map[string]any{n.ID: 1}}, "output": nil, "tokens": 4})
				return
			}
			said += " " + decided
		}
		emitEvent(map[string]any{"type": "node.started", "nodeId": n.ID, "attempt": 1, "t": 1})
		for _, piece := range []string{"one ", "two ", "three"} {
			emitEvent(map[string]any{"type": "node.token", "nodeId": n.ID, "text": piece, "t": 2})
		}
		nodes[n.ID] = map[string]any{"status": "done", "output": "draft of " + n.ID}
		emitEvent(map[string]any{"type": "node.completed", "nodeId": n.ID, "output": "draft of " + n.ID, "tokens": 9, "ms": 1, "t": 3})
	}
	emit(map[string]any{"type": "result", "status": "succeeded", "snapshot": map[string]any{"nodes": nodes, "revisions": map[string]any{}}, "output": map[string]any{"text": said}, "tokens": 9})
}

type issued struct {
	mu      sync.Mutex
	live    map[string]string
	revoked int
	issued  int
}

func (i *issued) Issue(app, run string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.issued++
	token := core.RunTokenPrefix + run
	i.live[token] = app
	return token
}

func (i *issued) Revoke(token string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.live, token)
	i.revoked++
}

type bench struct {
	t      *testing.T
	home   string
	store  *store.Store
	keys   keystore.Store
	tokens *issued
	svc    *Service
	engine string

	mu     sync.Mutex
	config core.Config
	events []map[string]any
	logs   []string
}

func writeFakeEngine(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), engineName)
	if runtime.GOOS == "windows" {
		raw, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	script := "#!/bin/sh\nexport SWITCHYARD_FAKE_ENGINE=1\nexport GORACE=atexit_sleep_ms=0\nexec '" + self + "' \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newBench(t *testing.T) *bench {
	t.Helper()
	t.Setenv("SPNDR_KEYSTORE", "memory")
	b := &bench{t: t, home: t.TempDir(), tokens: &issued{live: map[string]string{}}, config: core.DefaultConfig(), engine: writeFakeEngine(t)}
	b.config.Port = 8787
	var err error
	if b.store, err = store.Open(b.home); err != nil {
		t.Fatal(err)
	}
	if b.keys, err = keystore.New(b.home); err != nil {
		t.Fatal(err)
	}
	b.open()
	t.Cleanup(func() {
		b.close()
		b.store.Close()
	})
	return b
}

func (b *bench) open() {
	b.t.Helper()
	pricing, err := core.LoadPricing(b.home)
	if err != nil {
		b.t.Fatal(err)
	}
	b.svc, err = New(Deps{
		Home: b.home, Port: func() int { return 8787 }, Store: b.store, Keys: b.keys, Pricing: func() *core.Pricing { return pricing },
		Config: func() core.Config {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.config
		},
		SaveConfig: func(change func(*core.Config)) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			change(&b.config)
			return b.config.Validate()
		},
		Tokens: b.tokens,
		Publish: func(event any) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.events = append(b.events, event.(map[string]any))
		},
		Log: func(level, message string) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.logs = append(b.logs, level+" "+message)
		},
		EnginePath: b.engine,
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) close() {
	b.t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	if err := b.svc.Close(ctx); err != nil {
		b.t.Errorf("close: %v", err)
	}
}

func (b *bench) restart() {
	b.close()
	b.open()
}

func (b *bench) set(change func(*core.Config)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(&b.config)
}

func send(handler http.Handler, method, path string, body any, headers ...string) (int, []byte) {
	var reader io.Reader
	switch typed := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(typed)
	case string:
		reader = strings.NewReader(typed)
	default:
		raw, _ := json.Marshal(typed)
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, path, reader)
	for index := 0; index+1 < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

func (b *bench) call(want int, method, path string, body any) map[string]any {
	b.t.Helper()
	status, raw := send(b.svc.Control(), method, controlRoot+path, body)
	if status != want {
		b.t.Fatalf("%s %s: status %d, want %d: %s", method, path, status, want, raw)
	}
	return object(b.t, raw)
}

func (b *bench) publicCall(want int, method, path string, body any, headers ...string) map[string]any {
	b.t.Helper()
	status, raw := send(b.svc.Public(), method, publicRoot+path, body, headers...)
	if status != want {
		b.t.Fatalf("%s %s: status %d, want %d: %s", method, path, status, want, raw)
	}
	return object(b.t, raw)
}

func object(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("not JSON: %s", raw)
	}
	return out
}

func at(value any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			fields, _ := value.(map[string]any)
			value = fields[key]
		case int:
			list, _ := value.([]any)
			if key >= len(list) {
				return nil
			}
			value = list[key]
		}
	}
	return value
}

func message(body map[string]any) string {
	text, _ := at(body, "error", "message").(string)
	return text
}

func (b *bench) wantError(want int, part, method, path string, body any) {
	b.t.Helper()
	if got := message(b.call(want, method, path, body)); !strings.Contains(got, part) {
		b.t.Fatalf("%s %s: error %q does not hold %q", method, path, got, part)
	}
}

func (b *bench) workflow(graph string) string {
	b.t.Helper()
	body := b.call(201, "POST", "/workflows", map[string]any{"import": map[string]any{"name": "Test workflow", "graph": json.RawMessage(graph)}})
	return at(body, "workflow", "id").(string)
}

func (b *bench) start(id, text string) string {
	b.t.Helper()
	body := b.call(201, "POST", "/workflows/"+id+"/runs", map[string]any{"input": map[string]any{"text": text}})
	return at(body, "run", "id").(string)
}

func (b *bench) until(id string, want ...string) map[string]any {
	b.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		run := at(b.call(200, "GET", "/runs/"+id, nil), "run").(map[string]any)
		for _, status := range want {
			if run["status"] == status {
				return run
			}
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("the run stayed %v (%v), want %v", run["status"], run["error"], want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const (
	plainGraph = `{"nodes":[{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{"kind":"webhook"}},
		{"id":"done","name":"Done","type":"output","position":{"x":0,"y":1},"config":{"template":"{{ $input.text }}"}}],"edges":[{"id":"e","source":"start","target":"done"}],"state":{}}`
	approvalGraph = `{"nodes":[{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{"kind":"webhook"}},
		{"id":"write","name":"Write","type":"output","position":{"x":0,"y":1},"config":{"template":"x"}},
		{"id":"check","name":"Check the request","type":"approval","position":{"x":0,"y":2},"config":{"message":"Is this request correct?"}}],
		"edges":[{"id":"a","source":"start","target":"write"},{"id":"b","source":"write","target":"check"}],"state":{}}`
	agentGraph = `{"nodes":[{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{"kind":"manual"}},
		{"id":"ask","name":"Ask","type":"agent","position":{"x":0,"y":1},"config":{"model":"anthropic","tools":["tickets.create","docs.find"],"fallbacks":[{"model":"openai"}]}}],
		"edges":[{"id":"e","source":"start","target":"ask"}],"state":{}}`
)

var testNow = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
