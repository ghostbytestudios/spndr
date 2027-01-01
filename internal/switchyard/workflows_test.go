package switchyard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func TestWorkflowLibrary(t *testing.T) {
	b := newBench(t)
	if info, err := os.Stat(core.SwitchyardFile(b.home)); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode: %v %v", info, err)
	}
	made := b.call(201, "POST", "/workflows", map[string]any{"name": "  First  "})
	id := at(made, "workflow", "id").(string)
	if at(made, "workflow", "name") != "First" || at(made, "workflow", "app") != "switchyard" || at(made, "workflow", "version") != 1.0 || at(made, "workflow", "archived") != false {
		t.Fatal(made)
	}
	if app, _ := b.store.AppByName("switchyard"); app == nil {
		t.Fatal("the default app was not made")
	}
	b.wantError(400, "needs a name", "POST", "/workflows", map[string]any{"name": " "})
	b.wantError(400, "80 characters", "POST", "/workflows", map[string]any{"name": strings.Repeat("a", 81)})
	b.wantError(400, "no app", "POST", "/workflows", map[string]any{"name": "x", "app": "nope"})
	b.wantError(404, "Workflow", "GET", "/workflows/nope", nil)
	b.wantError(404, "address", "GET", "/nope", nil)

	saved := b.call(200, "PUT", "/workflows/"+id, map[string]any{"graph": json.RawMessage(plainGraph), "note": "two nodes"})
	if at(saved, "workflow", "version") != 2.0 {
		t.Fatal(saved)
	}
	if again := b.call(200, "PUT", "/workflows/"+id, map[string]any{"graph": json.RawMessage(plainGraph)}); at(again, "workflow", "version") != 2.0 {
		t.Fatal("the same graph made a new version")
	}
	b.wantError(400, "needs a node", "PUT", "/workflows/"+id, map[string]any{"graph": map[string]any{"nodes": []any{}, "edges": []any{}}})
	b.wantError(400, "graph is missing", "PUT", "/workflows/"+id, map[string]any{})
	versions := b.call(200, "GET", "/workflows/"+id+"/versions", nil)
	if at(versions, "versions", 0, "nodes") != 2.0 || at(versions, "versions", 0, "note") != "two nodes" || at(versions, "versions", 1, "version") != 1.0 {
		t.Fatal(versions)
	}
	if one := b.call(200, "GET", "/workflows/"+id+"/versions/1", nil); at(one, "graph", "nodes", 0, "id") != "trigger_1" {
		t.Fatal(one)
	}
	b.call(404, "GET", "/workflows/"+id+"/versions/9", nil)
	b.call(400, "GET", "/workflows/"+id+"/versions/x", nil)

	if _, _, err := b.store.CreateApp("billing", testNow); err != nil {
		t.Fatal(err)
	}
	patched := b.call(200, "PATCH", "/workflows/"+id, map[string]any{"name": "Renamed", "app": "billing"})
	if at(patched, "workflow", "name") != "Renamed" || at(patched, "workflow", "app") != "billing" {
		t.Fatal(patched)
	}
	first := b.call(201, "POST", "/workflows/"+id+"/duplicate", nil)
	second := b.call(201, "POST", "/workflows/"+at(first, "workflow", "id").(string)+"/duplicate", nil)
	if at(first, "workflow", "name") != "Renamed (copy)" || at(second, "workflow", "name") != "Renamed (copy 2)" || at(second, "workflow", "app") != "billing" {
		t.Fatal(first, second)
	}

	exported := b.call(200, "GET", "/workflows/"+id+"/export", nil)
	if exported["format"] != workflowsFile {
		t.Fatal(exported)
	}
	imported := b.call(201, "POST", "/workflows", map[string]any{"import": exported})
	if !sameJSON([]byte(encode(at(imported, "workflow", "graph"))), []byte(encode(exported["graph"]))) {
		t.Fatal("the import changed the graph")
	}
	exported["format"] = "other/v1"
	b.wantError(400, "The format must be", "POST", "/workflows", map[string]any{"import": exported})

	if list := b.call(200, "GET", "/workflows", nil); len(at(list, "workflows").([]any)) != 4 {
		t.Fatal(list)
	}
	b.call(200, "DELETE", "/workflows/"+id, nil)
	b.call(404, "GET", "/workflows/"+id, nil)
	b.call(404, "DELETE", "/workflows/"+id, nil)
	activity := b.call(200, "GET", "/activity?limit=1", nil)
	if at(activity, "entries", 0, "action") != "workflow.deleted" || at(activity, "entries", 0, "data", "name") != "Renamed" {
		t.Fatal(activity)
	}
}

func TestTemplatesAreExamples(t *testing.T) {
	b := newBench(t)
	list := at(b.call(200, "GET", "/templates", nil), "templates").([]any)
	if len(list) != 4 || at(list[0], "nodes") != 9.0 {
		t.Fatal(list)
	}
	for _, item := range list {
		made := b.call(201, "POST", "/workflows", map[string]any{"template": at(item, "slug")})
		if at(made, "workflow", "example") != true {
			t.Fatal(made)
		}
	}
	b.wantError(404, "Template", "POST", "/workflows", map[string]any{"template": "nope"})
}

func TestSubworkflowRules(t *testing.T) {
	b := newBench(t)
	child := b.workflow(plainGraph)
	graph := func(id string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"nodes":[{"id":"start","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{}},
			{"id":"call","name":"Call","type":"subworkflow","position":{"x":0,"y":1},"config":{"workflowId":%q,"input":"{{ $input }}"}}],"edges":[]}`, id))
	}
	parent := b.workflow(plainGraph)
	b.call(200, "PUT", "/workflows/"+parent, map[string]any{"graph": graph(child)})
	b.wantError(400, "its own workflow", "PUT", "/workflows/"+parent, map[string]any{"graph": graph(parent)})
	b.wantError(400, "does not exist", "PUT", "/workflows/"+parent, map[string]any{"graph": graph(core.NewID())})
	b.wantError(409, "sub-workflow node", "DELETE", "/workflows/"+child, nil)
	b.svc.Start()
	run := b.until(b.start(parent, "echo"), "succeeded")
	if at(run, "output", "workflows", child, "nodes", 0, "id") != "start" {
		t.Fatal(run["output"])
	}
	b.call(200, "DELETE", "/workflows/"+parent, nil)
	b.call(200, "DELETE", "/workflows/"+child, nil)
}

func TestImportFromAnotherInstallation(t *testing.T) {
	b := newBench(t)
	foreign := core.NewID()
	graph := fmt.Sprintf(`{"nodes":[
		{"id":"a","name":"Agent","type":"agent","position":{"x":0,"y":0},"config":{"model":%q,"fallbacks":[{"model":%q}]}},
		{"id":"h","name":"Call","type":"http","position":{"x":0,"y":0},"config":{"url":"https://example.com","connectionId":%q}},
		{"id":"s","name":"Sub","type":"subworkflow","position":{"x":0,"y":0},"config":{"workflowId":%q}},
		{"id":"c","name":"Code","type":"code","position":{"x":0,"y":0},"config":{"code":"x","secrets":[{"name":"KEY","kind":"connection","id":%q}]}}],"edges":[]}`,
		foreign, foreign, foreign, foreign, foreign)
	made := b.call(201, "POST", "/workflows", map[string]any{"import": map[string]any{"format": workflowsFile, "name": "Moved", "graph": json.RawMessage(graph)}})
	nodes := at(made, "workflow", "graph", "nodes")
	if at(nodes, 0, "config", "model") != simulated || at(nodes, 1, "config", "connectionId") != nil || len(at(nodes, 3, "config", "secrets").([]any)) != 0 {
		t.Fatal(nodes)
	}
	all := encode(made["warnings"])
	for _, part := range []string{"model key of another installation", "connection that is not here", "workflow that is not here", "the secret KEY", "Code nodes are off"} {
		if !strings.Contains(all, part) {
			t.Errorf("no warning holds %q: %s", part, all)
		}
	}
}

func TestEngineMissing(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.svc.engine.override = filepath.Join(b.home, "nope")
	b.svc.engine.path = ""
	b.wantError(503, "spndr-engine", "PUT", "/workflows/"+id, map[string]any{"graph": json.RawMessage(approvalGraph)})
	summary := b.call(200, "GET", "/summary", nil)
	if at(summary, "engine", "ok") != false || at(summary, "engine", "version") != nil {
		t.Fatal(summary)
	}
	b.svc.Start()
	run := b.until(b.start(id, "x"), "failed")
	if !strings.Contains(run["error"].(string), "spndr-engine") {
		t.Fatal(run["error"])
	}
}

func TestSummarySettingsModelsAndCron(t *testing.T) {
	b := newBench(t)
	summary := b.call(200, "GET", "/summary", nil)
	if at(summary, "engine", "ok") != true || at(summary, "engine", "version") != core.Version || at(summary, "counts", "workflows") != 0.0 || at(summary, "enabled") != true {
		t.Fatal(summary)
	}
	settings := b.call(200, "PATCH", "/settings", map[string]any{"codeNodes": true, "retentionDays": 5})
	if settings["codeNodes"] != true || settings["retentionDays"] != 5.0 || settings["enabled"] != true || len(settings["languages"].([]any)) != 3 {
		t.Fatal(settings)
	}
	b.wantError(400, "between 0 and 3650", "PATCH", "/settings", map[string]any{"retentionDays": -1})
	b.wantError(400, "wrong type", "PATCH", "/settings", map[string]any{"enabled": "yes"})
	if err := b.keys.Set("anthropic", "sk-ant-test-value-123"); err != nil {
		t.Fatal(err)
	}
	ready := map[string]any{}
	for _, model := range at(b.call(200, "GET", "/models", nil), "models").([]any) {
		ready[at(model, "provider").(string)] = at(model, "ready")
		if at(model, "provider") == "anthropic" && len(at(model, "models").([]any)) == 0 {
			t.Fatal("no model names")
		}
	}
	if len(ready) != len(core.Providers) || ready["anthropic"] != true || ready["openai"] != false || ready["ollama"] != true || ready["custom"] != false {
		t.Fatal(ready)
	}
	cron := b.call(200, "POST", "/cron", map[string]any{"cron": "0 9 * * *", "timezone": "Europe/Paris"})
	if len(cron["next"].([]any)) != 3 {
		t.Fatal(cron)
	}
	b.wantError(400, "A cron expression needs five fields.", "POST", "/cron", map[string]any{"cron": "x", "timezone": "UTC"})
}
