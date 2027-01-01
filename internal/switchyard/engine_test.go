package switchyard

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func realBench(t *testing.T) *bench {
	t.Helper()
	path := os.Getenv("SPNDR_ENGINE")
	if path == "" {
		path = filepath.Join("..", "..", "engine", "target", "release", engineName)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if !executable(path) {
		if os.Getenv("SPNDR_REQUIRE_ENGINE") == "1" {
			t.Fatalf("the engine is not at %s", path)
		}
		t.Skip("the engine is not built")
	}
	b := newBench(t)
	b.close()
	b.engine = path
	b.open()
	return b
}

func TestRealEngineExample(t *testing.T) {
	b := realBench(t)
	if summary := b.call(200, "GET", "/summary", nil); at(summary, "engine", "ok") != true || at(summary, "engine", "version") != core.Version {
		t.Fatal(at(summary, "engine"))
	}
	b.svc.Start()
	for _, slug := range []string{"incident-summary", "daily-incident-digest", "ticket-batch-routing"} {
		made := b.call(201, "POST", "/workflows", map[string]any{"template": slug})
		id := at(made, "workflow", "id").(string)
		saved := b.call(200, "PUT", "/workflows/"+id, map[string]any{"graph": at(made, "workflow", "graph")})
		if len(saved["warnings"].([]any)) != 0 {
			t.Error(slug, saved["warnings"])
		}
		sample := at(made, "workflow", "sampleInput")
		if sample == nil {
			sample = map[string]any{"text": ""}
		}
		body := b.call(201, "POST", "/workflows/"+id+"/runs", map[string]any{"input": sample, "seed": 7})
		b.until(at(body, "run", "id").(string), "succeeded")
	}

	made := b.call(201, "POST", "/workflows", map[string]any{"template": "support-ticket-triage"})
	id := at(made, "workflow", "id").(string)
	body := b.call(201, "POST", "/workflows/"+id+"/runs", map[string]any{"input": at(made, "workflow", "sampleInput"), "seed": 7})
	runID := at(body, "run", "id").(string)
	run := b.until(runID, "waiting")
	approval := at(run, "approvals", 0)
	if at(approval, "text") == nil || at(approval, "nodeId") == nil {
		t.Fatal(approval)
	}
	b.restart()
	b.svc.Start()
	decide := func(decision string) {
		b.call(200, "POST", "/runs/"+runID+"/approvals", map[string]any{"nodeId": at(approval, "nodeId"), "decision": decision, "comment": "Say sorry first"})
	}
	decide("rejected")
	b.until(runID, "waiting")
	decide("approved")
	run = b.until(runID, "succeeded", "failed")
	if run["status"] != "succeeded" || len(run["decisions"].([]any)) != 2 || run["tokens"].(float64) <= 0 || run["costMicros"] != 0.0 {
		t.Fatal(run["status"], run["error"], run["decisions"], run["tokens"])
	}
	events := b.stored(runID)
	if last := events[len(events)-1]; last["type"] != "run.completed" || last["status"] != "succeeded" {
		t.Fatal(last)
	}
}

func TestRealEngineRefusesGraphs(t *testing.T) {
	b := realBench(t)
	id := at(b.call(201, "POST", "/workflows", map[string]any{"name": "Blank"}), "workflow", "id").(string)
	blank := at(b.call(200, "GET", "/workflows/"+id, nil), "workflow", "graph")
	if same := b.call(200, "PUT", "/workflows/"+id, map[string]any{"graph": blank}); at(same, "workflow", "version") != 1.0 {
		t.Error("an unchanged blank workflow made a new version")
	}
	for _, graph := range []string{`{"nodes":[],"edges":[]}`, `{"nodes":"x"}`, `[]`,
		`{"nodes":[{"id":"a","name":"A","type":"trigger","position":{"x":0,"y":0},"config":{}}],"edges":[{"id":"e","source":"a","target":"nope"}]}`} {
		if text := message(b.call(400, "PUT", "/workflows/"+id, map[string]any{"graph": json.RawMessage(graph)})); text == "" {
			t.Errorf("%s has no message", graph)
		}
	}
}

func TestRealEngineCallsModelsAndTools(t *testing.T) {
	b := realBench(t)
	var mu sync.Mutex
	seen := map[string]string{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("X-Api-Key") + r.Header.Get("Authorization") + " " + string(raw)
		mu.Unlock()
		switch r.URL.Path {
		case "/anthropic/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			for _, line := range []string{
				`{"type":"message_start","message":{"usage":{"input_tokens":12,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from the proxy"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
				`{"type":"message_stop"}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", line)
			}
		case "/ticket":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"number":42}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	port := upstream.Listener.Addr().(*net.TCPAddr).Port
	b.svc.deps.Port = func() int { return port }
	b.set(func(c *core.Config) { c.Switchyard.PrivateHosts = true })
	host := fmt.Sprintf("127.0.0.1:%d", port)
	link := at(b.call(201, "POST", "/connections", map[string]any{"name": "tickets", "kind": "bearer", "host": host, "secret": "ticket-secret-value-1"}), "item", "id")
	graph := fmt.Sprintf(`{"nodes":[
		{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{}},
		{"id":"ask","name":"Ask","type":"agent","position":{"x":0,"y":1},"config":{"model":"anthropic","instructions":"Be short","prompt":"{{ $input.text }}"}},
		{"id":"send","name":"Send","type":"http","position":{"x":0,"y":2},"config":{"method":"POST","url":"http://%s/ticket","body":"{{ nodes.ask.output.text }}","connectionId":%q}},
		{"id":"done","name":"Done","type":"output","position":{"x":0,"y":3},"config":{"template":"{{ nodes.ask.output.text }}"}}],
		"edges":[{"id":"a","source":"start","target":"ask"},{"id":"b","source":"ask","target":"send"},{"id":"c","source":"send","target":"done"}]}`, host, link)
	id := b.workflow(graph)
	b.svc.Start()
	run := b.until(b.start(id, "Say hello"), "succeeded", "failed")
	if run["status"] != "succeeded" || !strings.Contains(encode(run["output"]), "Hello from the proxy") {
		t.Fatal(run["status"], run["error"], run["output"])
	}
	mu.Lock()
	defer mu.Unlock()
	if sent := seen["/anthropic/v1/messages"]; !strings.Contains(sent, core.RunTokenPrefix+run["id"].(string)) || !strings.Contains(sent, "Say hello") {
		t.Fatal(sent)
	}
	if sent := seen["/ticket"]; !strings.HasPrefix(sent, "Bearer ticket-secret-value-1") || !strings.Contains(sent, "Hello from the proxy") {
		t.Fatal(sent)
	}
	if all := encode(b.stored(run["id"].(string))); strings.Contains(all, "ticket-secret-value-1") || strings.Contains(all, core.RunTokenPrefix) {
		t.Fatal("the events hold a secret")
	}
}

func TestRealEngineCodeAndCancel(t *testing.T) {
	b := realBench(t)
	b.set(func(c *core.Config) { c.Switchyard.CodeNodes = true })
	settings := b.call(200, "GET", "/settings", nil)
	if at(settings, "languages", 0, "ok") != true {
		t.Skip("Python is not installed")
	}
	graph := func(code string) string {
		return fmt.Sprintf(`{"nodes":[{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{}},
			{"id":"run","name":"Run","type":"code","position":{"x":0,"y":1},"config":{"language":"python","code":%q}},
			{"id":"done","name":"Done","type":"output","position":{"x":0,"y":2},"config":{"template":"{{ nodes.run.output.text }}"}}],
			"edges":[{"id":"a","source":"start","target":"run"},{"id":"b","source":"run","target":"done"}]}`, code)
	}
	id := b.workflow(graph("def main(ctx):\n    print('working')\n    return {\"text\": ctx[\"input\"][\"text\"].upper()}\n"))
	b.svc.Start()
	run := b.until(b.start(id, "quiet"), "succeeded", "failed")
	if run["status"] != "succeeded" || !strings.Contains(encode(run["output"]), "QUIET") {
		t.Fatal(run["error"], run["output"])
	}
	if !strings.Contains(encode(b.stored(run["id"].(string))), "working") {
		t.Error("the log of the code is missing")
	}
	slow := b.workflow(graph("import time\ndef main(ctx):\n    time.sleep(50)\n    return {}\n"))
	held := b.start(slow, "x")
	b.until(held, "running")
	time.Sleep(300 * time.Millisecond)
	began := time.Now()
	b.call(200, "POST", "/runs/"+held+"/cancel", nil)
	for b.svc.running(held) {
		if time.Since(began) > 10*time.Second {
			t.Fatal("the code did not stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.until(held, "cancelled")
}
