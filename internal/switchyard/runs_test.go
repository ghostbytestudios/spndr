package switchyard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/store"
)

func (b *bench) stored(run string) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, event := range at(b.call(200, "GET", "/runs/"+run+"/events", nil), "events").([]any) {
		out = append(out, event.(map[string]any))
	}
	return out
}

func TestRunStoresMergedEvents(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	run := b.until(b.start(id, "hello"), "succeeded")
	if at(run, "output", "text") != "hello" || run["tokens"] != 9.0 || run["trigger"] != "manual" || run["startedAt"] == nil || run["finishedAt"] == nil || run["error"] != nil {
		t.Fatal(run)
	}
	events := b.stored(run["id"].(string))
	tokens, previous := 0, 0.0
	for index, event := range events {
		if event["seq"] != float64(index+1) || event["id"].(float64) <= previous {
			t.Fatal(event)
		}
		previous = event["id"].(float64)
		if event["type"] == "node.token" {
			tokens++
			if event["nodeId"] == "start" && event["text"] != "one two three" {
				t.Fatal(event)
			}
		}
	}
	last := events[len(events)-1]
	if tokens != 2 || last["type"] != "run.completed" || last["status"] != "succeeded" || last["costMicros"] != 0.0 || at(last, "output", "text") != "hello" {
		t.Fatal(tokens, last)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var seen []string
	for _, event := range b.events {
		if event["type"] == "run.changed" {
			seen = append(seen, event["status"].(string))
		}
	}
	if len(seen) != 3 || seen[0] != "queued" && seen[0] != "running" || seen[2] != "succeeded" {
		t.Fatal(seen)
	}
}

func TestRunRequestsAreChecked(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	for _, body := range []map[string]any{{}, {"input": "x"}, {"input": map[string]any{}}, {"input": map[string]any{"text": 4}}, {"input": []string{"a"}},
		{"input": map[string]any{"text": strings.Repeat("a", 20_001)}}, {"input": map[string]any{"text": ""}, "seed": 1.5},
		{"input": map[string]any{"text": ""}, "chaos": map[string]any{"failureRate": 2}}} {
		b.wantError(400, "Invalid run request", "POST", "/workflows/"+id+"/runs", body)
	}
	b.call(404, "POST", "/workflows/nope/runs", map[string]any{"input": map[string]any{"text": ""}})
	made := b.call(201, "POST", "/workflows", map[string]any{"template": "support-ticket-triage"})
	example := at(made, "workflow", "id").(string)
	b.call(201, "POST", "/workflows/"+example+"/runs", map[string]any{"input": map[string]any{"text": ""}, "seed": 4})
	graph := b.call(200, "GET", "/workflows/"+example+"/export", nil)
	plain := b.call(201, "POST", "/workflows", map[string]any{"import": graph})
	if !strings.Contains(encode(plain["warnings"]), "has no model") {
		t.Fatal(plain["warnings"])
	}
	b.wantError(400, "has no model", "POST", "/workflows/"+at(plain, "workflow", "id").(string)+"/runs", map[string]any{"input": map[string]any{"text": ""}})
}

func TestApprovalSurvivesRestart(t *testing.T) {
	b := newBench(t)
	id := b.workflow(approvalGraph)
	b.svc.Start()
	runID := b.start(id, "hello")
	run := b.until(runID, "waiting")
	approval := at(run, "approvals", 0)
	if at(approval, "nodeId") != "check" || at(approval, "name") != "Check the request" || at(approval, "message") != "Is this request correct?" || at(approval, "text") != "draft of write" || at(approval, "since") == nil {
		t.Fatal(approval)
	}
	if run["finishedAt"] != nil {
		t.Fatal(run["finishedAt"])
	}
	b.restart()
	summary := b.call(200, "GET", "/summary", nil)
	if at(summary, "counts", "waiting") != 1.0 || at(summary, "waiting", 0, "runId") != runID {
		t.Fatal(summary)
	}
	b.svc.Start()
	path := "/runs/" + runID + "/approvals"
	b.wantError(400, "approved", "POST", path, map[string]any{"nodeId": "check", "decision": "maybe"})
	b.wantError(400, "nodeId", "POST", path, map[string]any{"decision": "approved"})
	b.wantError(409, "not waiting", "POST", path, map[string]any{"nodeId": "write", "decision": "approved"})
	b.wantError(409, "in progress", "DELETE", "/runs/"+runID, nil)
	b.wantError(409, "run in progress", "DELETE", "/workflows/"+id, nil)
	b.call(200, "POST", path, map[string]any{"nodeId": "check", "decision": "approved", "comment": "Good"})
	run = b.until(runID, "succeeded")
	if at(run, "output", "text") != "hello approved:Good" || at(run, "decisions", 0, "comment") != "Good" || len(run["approvals"].([]any)) != 0 {
		t.Fatal(run)
	}
	b.wantError(409, "not waiting for approval", "POST", path, map[string]any{"nodeId": "check", "decision": "approved"})
	resumed := 0
	for _, event := range b.stored(runID) {
		if event["type"] == "run.started" && event["resumed"] == true {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatal("the run did not continue from its snapshot")
	}
}

func TestCancel(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	queued := b.start(id, "hello")
	if run := b.call(200, "POST", "/runs/"+queued+"/cancel", nil); at(run, "run", "status") != "cancelled" {
		t.Fatal(run)
	}
	b.wantError(409, "already", "POST", "/runs/"+queued+"/cancel", nil)
	b.call(404, "POST", "/runs/nope/cancel", nil)
	b.svc.Start()
	for _, kind := range []string{"hang", "stubborn"} {
		running := b.start(id, kind)
		b.until(running, "running")
		b.call(200, "POST", "/runs/"+running+"/cancel", nil)
		deadline := time.Now().Add(10 * time.Second)
		for b.svc.running(running) {
			if time.Now().After(deadline) {
				t.Fatal("the engine did not stop")
			}
			time.Sleep(10 * time.Millisecond)
		}
		events := b.stored(running)
		if last := events[len(events)-1]; last["type"] != "run.completed" || last["status"] != "cancelled" {
			t.Fatal(last)
		}
		count := 0
		for _, event := range events {
			if event["type"] == "run.completed" {
				count++
			}
		}
		if count != 1 || b.until(running, "cancelled")["error"] != nil {
			t.Fatal(events)
		}
	}
}

func TestEngineFailures(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	for kind, part := range map[string]string{"crash": "stopped before it gave a result", "fail": "The node broke.", "flood": "more output"} {
		run := b.until(b.start(id, kind), "failed")
		if !strings.Contains(run["error"].(string), part) {
			t.Errorf("%s: %v", kind, run["error"])
		}
		events := b.stored(run["id"].(string))
		if kind != "flood" && at(events[len(events)-1], "error") != run["error"] {
			t.Error(events[len(events)-1])
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !strings.Contains(strings.Join(b.logs, "\n"), "the engine broke") {
		t.Error("the log does not hold the engine message")
	}
}

func TestStopAndRecovery(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	running := b.start(id, "hang")
	b.until(running, "running")
	b.restart()
	if run := b.until(running, "failed"); run["error"] != stoppedMessage {
		t.Fatal(run["error"])
	}
	waiting := b.start(id, "after the restart")
	if _, err := b.svc.db.Exec("UPDATE runs SET status = 'running' WHERE id = ?", running); err != nil {
		t.Fatal(err)
	}
	b.restart()
	b.svc.Start()
	if run := b.until(running, "failed"); run["error"] != stoppedMessage {
		t.Fatal(run["error"])
	}
	b.until(waiting, "succeeded")
}

func TestWorkerLimit(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	var runs []string
	for range workers + 2 {
		runs = append(runs, b.start(id, "hang"))
	}
	for _, run := range runs[:workers] {
		b.until(run, "running")
	}
	time.Sleep(100 * time.Millisecond)
	if run := b.until(runs[workers], "queued", "running"); run["status"] != "queued" {
		t.Fatal("more runs than workers")
	}
	for _, run := range runs {
		b.call(200, "POST", "/runs/"+run+"/cancel", nil)
	}
	b.until(b.start(id, "x"), "succeeded")
}

func TestModelCallsUseTheAppOfTheWorkflow(t *testing.T) {
	b := newBench(t)
	id := b.workflow(agentGraph)
	secret := b.call(201, "POST", "/connections", map[string]any{"name": "tickets", "kind": "bearer", "host": "api.example.com", "secret": "ticket-secret-value-1"})
	link := at(secret, "item", "id")
	b.call(201, "POST", "/tools", map[string]any{"name": "tickets.create", "description": "Makes a ticket", "method": "POST", "url": "https://api.example.com/t", "connectionId": link})
	b.call(201, "POST", "/tools", map[string]any{"name": "other.tool", "description": "Not used", "method": "GET", "url": "https://api.example.com/o"})
	b.call(201, "POST", "/mcp", map[string]any{"name": "docs", "url": "https://docs.example.com/mcp"})
	b.call(201, "POST", "/connections", map[string]any{"name": "unused", "kind": "bearer", "host": "x.example.com", "secret": "unused-secret-value-1"})
	b.call(201, "POST", "/variables", map[string]any{"name": "team", "value": "red"})
	b.svc.Start()
	run := b.until(b.start(id, "echo"), "succeeded")
	sent := run["output"]
	app, _ := b.store.AppByName("switchyard")
	if at(sent, "models", "anthropic", "baseUrl") != "http://127.0.0.1:8787/anthropic" || at(sent, "models", "openai", "baseUrl") != "http://127.0.0.1:8787/openai/v1" ||
		at(sent, "models", "openai", "kind") != "openai" || at(sent, "models", "anthropic", "token") != core.RunTokenPrefix+run["id"].(string) {
		t.Fatal(at(sent, "models"))
	}
	if at(sent, "connections", link.(string), "secret") != "ticket-secret-value-1" || len(at(sent, "connections").(map[string]any)) != 1 ||
		len(at(sent, "tools", "custom").([]any)) != 1 || at(sent, "tools", "mcp", 0, "tools", 0, "inputSchema") == nil || at(sent, "vars", "team") != "red" ||
		at(sent, "code", "enabled") != false || at(sent, "net", "allowPrivate") != false || at(sent, "example") != false {
		t.Fatal(sent)
	}
	b.tokens.mu.Lock()
	if b.tokens.issued != 1 || b.tokens.revoked != 1 || len(b.tokens.live) != 0 {
		t.Fatal(b.tokens)
	}
	b.tokens.mu.Unlock()

	if err := b.store.InsertUsage(store.Usage{AppID: app.ID, AppName: app.Name, Provider: core.Anthropic, Model: "m", InputTokens: 5, CostMicros: 1234, CostSource: "usage", Status: "ok", HTTPStatus: 200, RequestID: "r", RunID: "other"}); err != nil {
		t.Fatal(err)
	}
	held := b.start(id, "hang")
	b.until(held, "running")
	for _, cost := range []int64{1000, 500} {
		if err := b.store.InsertUsage(store.Usage{AppID: app.ID, AppName: app.Name, Provider: core.Anthropic, Model: "m", InputTokens: 10, OutputTokens: 2, CostMicros: cost, CostSource: "usage", Status: "ok", HTTPStatus: 200, RequestID: "r", RunID: held}); err != nil {
			t.Fatal(err)
		}
	}
	if live := b.until(held, "running"); live["costMicros"] != 1500.0 || live["tokens"] != 24.0 {
		t.Fatal(live["costMicros"], live["tokens"])
	}
	b.call(200, "POST", "/runs/"+held+"/cancel", nil)
	for b.svc.running(held) {
		time.Sleep(5 * time.Millisecond)
	}
	if run := b.until(held, "cancelled"); run["costMicros"] != 1500.0 {
		t.Fatal(run["costMicros"])
	}

	if _, err := b.store.RemoveApp("switchyard"); err != nil {
		t.Fatal(err)
	}
	b.wantError(409, "no app with the name", "POST", "/workflows/"+id+"/runs", map[string]any{"input": map[string]any{"text": ""}})
	b.call(201, "POST", "/workflows", map[string]any{"name": "Later"})
	if app, _ := b.store.AppByName("switchyard"); app != nil {
		t.Fatal("the removed app came back")
	}
}

func TestLateCostIsCounted(t *testing.T) {
	b := newBench(t)
	costDelay = 300 * time.Millisecond
	t.Cleanup(func() { costDelay = 20 * time.Millisecond })
	id := b.workflow(plainGraph)
	b.svc.Start()
	run := b.until(b.start(id, "x"), "succeeded")["id"].(string)
	if err := b.store.InsertUsage(store.Usage{AppID: "a", AppName: "a", Provider: core.OpenAI, Model: "m", CostMicros: 77, CostSource: "usage", Status: "ok", RunID: run}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for b.until(run, "succeeded")["costMicros"] != 77.0 {
		if time.Now().After(deadline) {
			t.Fatal("the late cost is missing")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSwitchedOff(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	b.call(200, "PATCH", "/settings", map[string]any{"enabled": false})
	b.wantError(409, "Switchyard is off", "POST", "/workflows/"+id+"/runs", map[string]any{"input": map[string]any{"text": ""}})
	b.publicCall(503, "GET", "/v1/workflows", nil)
	b.call(200, "GET", "/workflows", nil)
}

func TestCodeNodesNeedTheSetting(t *testing.T) {
	b := newBench(t)
	id := b.workflow(`{"nodes":[{"id":"c","name":"Code","type":"code","position":{"x":0,"y":0},"config":{"code":"x"}}],"edges":[]}`)
	b.wantError(409, "Code nodes are off", "POST", "/workflows/"+id+"/runs", map[string]any{"input": map[string]any{"text": ""}})
	b.set(func(c *core.Config) { c.Switchyard.CodeNodes = true })
	b.svc.Start()
	run := b.until(b.start(id, "echo"), "succeeded")
	if at(run, "output", "code", "enabled") != true || !strings.HasPrefix(at(run, "output", "code", "workDir").(string), b.home) {
		t.Fatal(at(run, "output", "code"))
	}
}

func TestSchedules(t *testing.T) {
	b := newBench(t)
	graph := func(cron, zone string) json.RawMessage {
		return json.RawMessage(`{"nodes":[{"id":"s","name":"Daily","type":"schedule","position":{"x":0,"y":0},"config":{"cron":"` + cron + `","timezone":"` + zone + `","input":{"text":"from the clock"}}}],"edges":[]}`)
	}
	id := b.workflow(string(graph("0 9 * * *", "Europe/Paris")))
	if w := b.call(200, "GET", "/workflows/"+id, nil); at(w, "workflow", "scheduled") != true || at(w, "workflow", "nextRunAt") == nil {
		t.Fatal(w)
	}
	b.wantError(400, "Invalid schedule", "PUT", "/workflows/"+id, map[string]any{"graph": graph("nope", "UTC")})
	b.wantError(400, "time zone", "PUT", "/workflows/"+id, map[string]any{"graph": graph("0 9 * * *", "Mars")})
	if _, err := b.svc.db.Exec("UPDATE schedules SET next_run_at = ?", core.ISO(time.Now().AddDate(0, 0, -10))); err != nil {
		t.Fatal(err)
	}
	b.svc.Start()
	deadline := time.Now().Add(10 * time.Second)
	var runs []any
	for len(runs) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the missed time did not start a run")
		}
		time.Sleep(20 * time.Millisecond)
		runs = at(b.call(200, "GET", "/workflows/"+id+"/runs", nil), "runs").([]any)
	}
	time.Sleep(200 * time.Millisecond)
	runs = at(b.call(200, "GET", "/workflows/"+id+"/runs", nil), "runs").([]any)
	if len(runs) != 1 || at(runs[0], "trigger") != "schedule" {
		t.Fatal(runs)
	}
	run := b.until(at(runs[0], "id").(string), "succeeded")
	if at(run, "input", "text") != "from the clock" {
		t.Fatal(run["input"])
	}
	var next string
	if err := b.svc.db.QueryRow("SELECT next_run_at FROM schedules").Scan(&next); err != nil || next <= core.ISO(time.Now()) {
		t.Fatal(next, err)
	}
	b.call(200, "PATCH", "/settings", map[string]any{"enabled": false})
	_, _ = b.svc.db.Exec("UPDATE schedules SET next_run_at = ?", core.ISO(time.Now().AddDate(0, 0, -10)))
	time.Sleep(150 * time.Millisecond)
	b.call(200, "PATCH", "/settings", map[string]any{"enabled": true})
	time.Sleep(150 * time.Millisecond)
	if runs := at(b.call(200, "GET", "/runs?workflow="+id, nil), "runs").([]any); len(runs) != 1 {
		t.Fatal("a schedule ran for the time when Switchyard was off")
	}
	b.call(200, "PUT", "/workflows/"+id, map[string]any{"graph": json.RawMessage(plainGraph)})
	if w := b.call(200, "GET", "/workflows/"+id, nil); at(w, "workflow", "scheduled") != false {
		t.Fatal(w)
	}
}

func TestRetentionAndDelete(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.Start()
	old, kept := b.start(id, "old"), b.start(id, "kept")
	b.until(old, "succeeded")
	b.until(kept, "succeeded")
	if _, err := b.svc.db.Exec("UPDATE runs SET finished_at = ? WHERE id = ?", core.ISO(time.Now().AddDate(0, 0, -31)), old); err != nil {
		t.Fatal(err)
	}
	b.svc.sweep(time.Now())
	b.call(404, "GET", "/runs/"+old, nil)
	b.call(200, "GET", "/runs/"+kept, nil)
	b.call(200, "DELETE", "/runs/"+kept, nil)
	b.call(404, "DELETE", "/runs/"+kept, nil)
	var left int
	if err := b.svc.db.QueryRow("SELECT COUNT(*) FROM run_events").Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
	b.set(func(c *core.Config) { c.Switchyard.RetentionDays = 0 })
	forever := b.start(id, "x")
	b.until(forever, "succeeded")
	_, _ = b.svc.db.Exec("UPDATE runs SET finished_at = '2001-01-01T00:00:00.000Z'")
	b.svc.sweep(time.Now())
	b.call(200, "GET", "/runs/"+forever, nil)
}
