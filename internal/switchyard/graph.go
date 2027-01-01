package switchyard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	simulated     = "simulated"
	httpTool      = "http.request"
	maxDepth      = 3
	maxWorkflows  = 20
	workflowsFile = "switchyard.workflow/v1"
)

var sampleTools = []struct{ Name, Description string }{
	{"crm.lookup_customer", "Find a customer by email and return their plan and recent invoices."},
	{"kb.search", "Search help-center articles by keywords."},
	{"deploys.recent", "List deploys from the last 24 hours, optionally for one service."},
}

func isSampleTool(name string) bool {
	for _, tool := range sampleTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

type modelChoice struct {
	Model     string `json:"model"`
	ModelName string `json:"modelName"`
}

type secretRef struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type nodeConfig struct {
	modelChoice
	Fallbacks    []modelChoice   `json:"fallbacks"`
	Tools        []string        `json:"tools"`
	Tool         json.RawMessage `json:"tool"`
	ConnectionID string          `json:"connectionId"`
	WorkflowID   string          `json:"workflowId"`
	Secrets      []secretRef     `json:"secrets"`
	Cron         string          `json:"cron"`
	Timezone     string          `json:"timezone"`
	Input        json.RawMessage `json:"input"`
	Message      string          `json:"message"`
	Kind         string          `json:"kind"`
}

type node struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Type   string     `json:"type"`
	Config nodeConfig `json:"config"`
}

type edge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Loop   bool   `json:"loop"`
}

type graph struct {
	Nodes []node `json:"nodes"`
	Edges []edge `json:"edges"`
}

func parseGraph(raw []byte) (graph, error) {
	var parsed graph
	err := json.Unmarshal(raw, &parsed)
	return parsed, err
}

func (n node) tools() []string {
	switch n.Type {
	case "agent":
		return n.Config.Tools
	case "tool":
		var name string
		if json.Unmarshal(n.Config.Tool, &name) == nil && name != "" {
			return []string{name}
		}
	}
	return nil
}

func (n node) models() []modelChoice {
	switch n.Type {
	case "agent":
		return append([]modelChoice{n.Config.modelChoice}, n.Config.Fallbacks...)
	case "model_router":
		return []modelChoice{n.Config.modelChoice}
	}
	return nil
}

func (g graph) find(id string) *node {
	for index := range g.Nodes {
		if g.Nodes[index].ID == id {
			return &g.Nodes[index]
		}
	}
	return nil
}

func (g graph) schedule() *node {
	for index := range g.Nodes {
		if g.Nodes[index].Type == "schedule" {
			return &g.Nodes[index]
		}
	}
	return nil
}

func (g graph) hasCode() bool {
	return slices.ContainsFunc(g.Nodes, func(n node) bool { return n.Type == "code" })
}

func (g graph) subworkflows() []string {
	var out []string
	for _, n := range g.Nodes {
		if n.Type == "subworkflow" && n.Config.WorkflowID != "" {
			out = append(out, n.Config.WorkflowID)
		}
	}
	return out
}

func (g graph) exampleProblems() []string {
	var out []string
	for _, n := range g.Nodes {
		for index, choice := range n.models() {
			if choice.Model != simulated {
				continue
			}
			if index == 0 {
				out = append(out, fmt.Sprintf("The node %q has no model. Select a model in the node settings.", n.Name))
			} else {
				out = append(out, fmt.Sprintf("The node %q has a fallback with no model. Select a model for the fallback or remove the fallback.", n.Name))
			}
			break
		}
		for _, tool := range n.tools() {
			if isSampleTool(tool) {
				out = append(out, fmt.Sprintf("The node %q uses the tool %s, which is only for example workflows. Select a different tool.", n.Name, tool))
			}
		}
	}
	return out
}

func (g graph) modelProblems() []string {
	var out []string
	check := func(n node, id string) {
		if id == simulated {
			return
		}
		if _, err := core.ParseProvider(id); err != nil {
			out = append(out, fmt.Sprintf("The node %q uses the model provider %q, which Spndr does not know. Select a model in the node settings.", n.Name, id))
		}
	}
	for _, n := range g.Nodes {
		for _, choice := range n.models() {
			check(n, choice.Model)
		}
		if n.Type == "code" {
			for _, secret := range n.Config.Secrets {
				if secret.Kind == "model" {
					check(n, secret.ID)
				}
			}
		}
	}
	return out
}

func (g graph) providers() []core.Provider {
	var out []core.Provider
	add := func(id string) {
		if provider, err := core.ParseProvider(id); err == nil && !slices.Contains(out, provider) {
			out = append(out, provider)
		}
	}
	for _, n := range g.Nodes {
		for _, choice := range n.models() {
			add(choice.Model)
		}
		if n.Type == "code" {
			for _, secret := range n.Config.Secrets {
				if secret.Kind == "model" {
					add(secret.ID)
				}
			}
		}
	}
	return out
}

func (g graph) connections() []string {
	var out []string
	for _, n := range g.Nodes {
		switch n.Type {
		case "http":
			if n.Config.ConnectionID != "" {
				out = append(out, n.Config.ConnectionID)
			}
		case "code":
			for _, secret := range n.Config.Secrets {
				if secret.Kind == "connection" {
					out = append(out, secret.ID)
				}
			}
		}
	}
	return out
}

func sameJSON(left, right []byte) bool {
	var a, b any
	return json.Unmarshal(left, &a) == nil && json.Unmarshal(right, &b) == nil && reflect.DeepEqual(a, b)
}

func adaptImport(raw json.RawMessage, connections map[string]bool) (json.RawMessage, []string) {
	var whole map[string]any
	if decode(raw, &whole) != nil {
		return raw, nil
	}
	nodes, _ := whole["nodes"].([]any)
	var warnings []string
	changed := false
	warn := func(name any, format string, args ...any) {
		changed = true
		warnings = append(warnings, fmt.Sprintf("The node %q "+format, append([]any{name}, args...)...))
	}
	known := func(value any) bool {
		id, ok := value.(string)
		if !ok || id == simulated {
			return true
		}
		_, err := core.ParseProvider(id)
		return err == nil
	}
	for _, item := range nodes {
		n, _ := item.(map[string]any)
		config, _ := n["config"].(map[string]any)
		if config == nil {
			continue
		}
		name := n["name"]
		switch n["type"] {
		case "agent", "model_router":
			if !known(config["model"]) {
				config["model"] = simulated
				warn(name, "had a model key of another installation. Select a model in the node settings.")
			}
			fallbacks, _ := config["fallbacks"].([]any)
			for _, item := range fallbacks {
				if fallback, _ := item.(map[string]any); fallback != nil && !known(fallback["model"]) {
					fallback["model"] = simulated
					warn(name, "had a fallback with a model key of another installation. Select a model for the fallback.")
				}
			}
		case "http":
			if id, ok := config["connectionId"].(string); ok && id != "" && !connections[id] {
				delete(config, "connectionId")
				warn(name, "had a connection that is not here. Select a connection in the node settings.")
			}
		case "code":
			secrets, _ := config["secrets"].([]any)
			kept := make([]any, 0, len(secrets))
			for _, item := range secrets {
				secret, _ := item.(map[string]any)
				id, _ := secret["id"].(string)
				if (secret["kind"] == "connection" && !connections[id]) || (secret["kind"] == "model" && !known(id)) {
					warn(name, "had the secret %v, which is not here. Add the secret again.", secret["name"])
					continue
				}
				kept = append(kept, item)
			}
			if len(kept) != len(secrets) {
				config["secrets"] = kept
			}
		}
	}
	if !changed {
		return raw, nil
	}
	return json.RawMessage(encode(whole)), warnings
}

func cutRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}
