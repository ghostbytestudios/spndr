package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const providerKey = "sk-e2e-not-real-key"

type provider struct {
	mu       sync.Mutex
	requests []map[string]any
	auth     []string
	reply    string
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	p.mu.Lock()
	p.requests = append(p.requests, body)
	p.auth = append(p.auth, r.Header.Get("Authorization"))
	reply := p.reply
	p.mu.Unlock()
	if body["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range strings.SplitAfter(reply, " ") {
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": part}}}})
			fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`+"\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": 500},
	})
}

func (p *provider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

type app struct {
	t      *testing.T
	binary string
	home   string
	port   int
	env    []string
}

func start(t *testing.T) (*app, *provider) {
	t.Helper()
	folder := os.Getenv("SPNDR_E2E_BIN")
	if folder == "" {
		t.Skip("set SPNDR_E2E_BIN to the folder that holds spndr and spndr-engine")
	}
	upstream := &provider{reply: "The draft is ready."}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	home := filepath.Join(t.TempDir(), "home")
	a := &app{t: t, binary: filepath.Join(folder, "spndr"), home: home, port: port}
	a.env = append(os.Environ(), "SPNDR_HOME="+home, "SPNDR_KEYSTORE=memory", "SPNDR_UPSTREAM_OPENAI="+server.URL)
	a.cli("start", "--port", fmt.Sprint(port))
	t.Cleanup(func() {
		command := exec.Command(a.binary, "stop")
		command.Env = a.env
		_ = command.Run()
	})
	a.cli("keys", "add", "openai", "--key", providerKey)
	return a, upstream
}

func (a *app) try(args ...string) (string, error) {
	command := exec.Command(a.binary, args...)
	command.Env = a.env
	out, err := command.CombinedOutput()
	return string(out), err
}

func (a *app) cli(args ...string) string {
	a.t.Helper()
	out, err := a.try(args...)
	if err != nil {
		a.t.Fatalf("spndr %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (a *app) send(method, path string, headers map[string]string, body []byte) (int, map[string]any) {
	a.t.Helper()
	request, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", a.port, path), bytes.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		a.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		a.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, raw)
	}
	return response.StatusCode, out
}

func (a *app) admin() string {
	a.t.Helper()
	raw, err := os.ReadFile(filepath.Join(a.home, "admin-token"))
	if err != nil {
		a.t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

func (a *app) call(method, path string, body any) map[string]any {
	a.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	status, out := a.send(method, "/api/v1"+path, map[string]string{"Authorization": "Bearer " + a.admin(), "Content-Type": "application/json"}, raw)
	if status >= 300 {
		a.t.Fatalf("%s %s: %d %v", method, path, status, out)
	}
	return out
}

func (a *app) wait(run string, want ...string) map[string]any {
	a.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		detail := a.call("GET", "/switchyard/runs/"+run, nil)["run"].(map[string]any)
		for _, status := range want {
			if detail["status"] == status {
				return detail
			}
		}
		if time.Now().After(deadline) || detail["status"] == "failed" || detail["status"] == "succeeded" {
			a.t.Fatalf("run is %v (%v), want %v", detail["status"], detail["error"], want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func node(id, kind string, config map[string]any) map[string]any {
	return map[string]any{"id": id, "name": strings.ToUpper(id[:1]) + id[1:], "type": kind, "position": map[string]any{"x": 0, "y": 0}, "config": config}
}

func chain(nodes ...map[string]any) map[string]any {
	edges := []any{}
	for index := 1; index < len(nodes); index++ {
		edge := map[string]any{"id": fmt.Sprintf("e%d", index), "source": nodes[index-1]["id"], "target": nodes[index]["id"]}
		if nodes[index-1]["type"] == "approval" {
			edge["when"] = "approved"
		}
		edges = append(edges, edge)
	}
	return map[string]any{"nodes": nodes, "edges": edges, "state": map[string]any{}}
}

func writer() map[string]any {
	return node("writer", "agent", map[string]any{"model": "openai", "modelName": "gpt-4o-mini", "instructions": "Write a short reply.", "prompt": "{{ $input.text }}", "maxOutputTokens": 800, "retries": 0})
}

func (a *app) workflow(name string, graph map[string]any) string {
	a.t.Helper()
	created := a.call("POST", "/switchyard/workflows", map[string]any{"import": map[string]any{"name": name, "graph": graph}})
	return created["workflow"].(map[string]any)["id"].(string)
}

func (a *app) run(workflow, text string) string {
	a.t.Helper()
	return a.call("POST", "/switchyard/workflows/"+workflow+"/runs", map[string]any{"input": map[string]any{"text": text}})["run"].(map[string]any)["id"].(string)
}

func TestWorkflowSpendGoesThroughSpndr(t *testing.T) {
	a, upstream := start(t)
	id := a.workflow("Reply", chain(node("start", "trigger", map[string]any{}), writer(), node("result", "output", map[string]any{"template": "{{ nodes.writer.output }}"})))
	const secret = "a very private question"
	run := a.wait(a.run(id, secret), "succeeded")
	if !strings.Contains(fmt.Sprint(run["output"]), "The draft is ready.") {
		t.Fatalf("output: %v", run["output"])
	}
	if run["costMicros"].(float64) != 450 || run["tokens"].(float64) != 1500 {
		t.Fatalf("cost %v tokens %v", run["costMicros"], run["tokens"])
	}
	if upstream.auth[0] != "Bearer "+providerKey {
		t.Fatalf("the provider did not get the provider key: %q", upstream.auth[0])
	}
	log := a.cli("log", "--app", "switchyard")
	if !strings.Contains(log, "gpt-4o-mini") {
		t.Fatalf("usage log: %s", log)
	}
	for _, name := range []string{"spndr.sqlite", "spndr.sqlite-wal", "daemon.log"} {
		raw, err := os.ReadFile(filepath.Join(a.home, name))
		if err == nil && (bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("spndr_run_"))) {
			t.Fatalf("%s holds run text or a run token", name)
		}
	}
	events := a.call("GET", "/switchyard/runs/"+run["id"].(string)+"/events", nil)
	if text, _ := json.Marshal(events); bytes.Contains(text, []byte("spndr_run_")) || bytes.Contains(text, []byte(providerKey)) {
		t.Fatal("the run events hold a secret")
	}

	a.cli("caps", "set", "switchyard", "daily", "0.0001")
	before := upstream.count()
	failed := a.run(id, "again")
	deadline := time.Now().Add(20 * time.Second)
	for {
		detail := a.call("GET", "/switchyard/runs/"+failed, nil)["run"].(map[string]any)
		if detail["status"] == "failed" {
			if !strings.Contains(fmt.Sprint(detail["error"]), "cap") {
				t.Fatalf("error: %v", detail["error"])
			}
			t.Logf("over the cap: %v", detail["error"])
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run over the cap is %v", detail["status"])
		}
		time.Sleep(50 * time.Millisecond)
	}
	if upstream.count() != before {
		t.Fatal("a request over the cap reached the provider")
	}
}

func TestSpndrApprovalHoldsAWorkflowRequest(t *testing.T) {
	a, upstream := start(t)
	id := a.workflow("Held", chain(node("start", "trigger", map[string]any{}), writer(), node("result", "output", map[string]any{})))
	a.cli("approvals", "set", "switchyard", "--above", "0")
	run := a.run(id, "hold me")
	var held []any
	for deadline := time.Now().Add(20 * time.Second); len(held) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no request was held")
		}
		time.Sleep(50 * time.Millisecond)
		held, _ = a.call("GET", "/approvals?status=pending", nil)["approvals"].([]any)
	}
	if upstream.count() != 0 {
		t.Fatal("a held request reached the provider")
	}
	a.cli("approve", held[0].(map[string]any)["id"].(string), "allow")
	a.wait(run, "succeeded")
}

func TestWaitingRunSurvivesARestart(t *testing.T) {
	a, _ := start(t)
	id := a.workflow("Review", chain(
		node("start", "trigger", map[string]any{}), writer(),
		node("review", "approval", map[string]any{"message": "Is this good?"}),
		node("result", "output", map[string]any{"template": "{{ nodes.writer.output }}"})))
	run := a.run(id, "please")
	a.wait(run, "waiting")
	a.cli("stop")
	a.cli("start", "--port", fmt.Sprint(a.port))
	detail := a.wait(run, "waiting")
	approvals := detail["approvals"].([]any)
	if len(approvals) != 1 || approvals[0].(map[string]any)["message"] != "Is this good?" {
		t.Fatalf("approvals: %v", approvals)
	}
	a.call("POST", "/switchyard/runs/"+run+"/approvals", map[string]any{"nodeId": "review", "decision": "approved"})
	done := a.wait(run, "succeeded")
	if done["costMicros"].(float64) != 450 {
		t.Fatalf("cost after the restart: %v", done["costMicros"])
	}
}

func TestPublicAPIWebhookAndSwitchOff(t *testing.T) {
	a, _ := start(t)
	id := a.workflow("Hook", chain(node("start", "trigger", map[string]any{"kind": "webhook"}), writer(), node("result", "output", map[string]any{})))
	key := a.call("POST", "/switchyard/api-keys", map[string]any{"name": "test"})["key"].(string)
	status, run := a.send("POST", "/switchyard/api/v1/workflows/"+id+"/runs", map[string]string{"Authorization": "Bearer " + key}, []byte(`{"input":"hi","wait":20}`))
	if status >= 300 || run["status"] != "succeeded" {
		t.Fatalf("public run: %d %v", status, run)
	}
	if status, _ := a.send("GET", "/api/v1/status", map[string]string{"Authorization": "Bearer " + key}, nil); status != 401 {
		t.Fatalf("an API key opened the control API: %d", status)
	}
	secret := a.call("PUT", "/switchyard/webhooks/"+id, map[string]any{"scheme": "hmac-sha256"})["secret"].(string)
	hook := a.call("GET", "/switchyard/webhooks", nil)["webhooks"].([]any)[0].(map[string]any)
	payload := []byte(`{"text":"from a webhook"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	status, out := a.send("POST", hook["path"].(string), map[string]string{hook["header"].(string): signature}, payload)
	if status >= 300 {
		t.Fatalf("signed webhook: %d %v", status, out)
	}
	if status, out = a.send("POST", hook["path"].(string), map[string]string{hook["header"].(string): "sha256=00"}, payload); status != 401 {
		t.Fatalf("wrong signature: %d %v", status, out)
	}
	a.cli("switchyard", "off")
	if out, err := a.try("workflows", "run", id, "--input", "x"); err == nil {
		t.Fatalf("a run started while Switchyard is off: %s", out)
	}
	if !strings.Contains(a.cli("status"), "running") {
		t.Fatal("Spndr stopped with Switchyard")
	}
	a.cli("switchyard", "on")
	a.cli("workflows", "run", id, "--input", "x", "--wait")
}

func TestCodeNodeUsesTheProxyAndNotTheKey(t *testing.T) {
	a, _ := start(t)
	a.call("PATCH", "/switchyard/settings", map[string]any{"codeNodes": true})
	code := "import json, os, urllib.request\n\ndef main(ctx):\n    secrets = ctx.get('secrets') or {}\n    value = os.environ.get('MODEL_KEY') or secrets.get('MODEL_KEY') or ''\n    return {'real': value.startswith('sk-'), 'run': value.startswith('spndr_run_') or '***' in value or 'redacted' in value, 'text': ctx['input']['text'].upper()}\n"
	id := a.workflow("Code", chain(node("start", "trigger", map[string]any{}),
		node("script", "code", map[string]any{"language": "python", "code": code, "secrets": []any{map[string]any{"name": "MODEL_KEY", "kind": "model", "id": "openai"}}}),
		node("result", "output", map[string]any{"template": "{{ nodes.script.output }}"})))
	run := a.wait(a.run(id, "shout"), "succeeded")
	text := fmt.Sprint(run["output"])
	if !strings.Contains(text, "SHOUT") || !strings.Contains(text, `"real":false`) && !strings.Contains(text, "real:false") {
		t.Fatalf("output: %s", text)
	}
}
