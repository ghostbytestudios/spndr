package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const maxImport = 5 * 1024 * 1024

func switchyardCommands() []*command {
	workflow := argument{name: "workflow", help: "id or exact name"}
	return []*command{
		{name: "providers", help: "Providers that Spndr can send requests to", subs: []*command{
			{name: "list", help: "List providers and the local base URL for each one", run: providersList},
			{name: "custom", help: "Set or clear an OpenAI-compatible server of your own", run: providersCustom,
				options: []option{{name: "url", value: "url", help: "base URL of the server, with or without /v1"},
					{name: "input", value: "usd", help: "price of one million input tokens"},
					{name: "output", value: "usd", help: "price of one million output tokens"},
					{name: "clear", help: "remove the custom provider"}}}}},
		{name: "workflows", help: "Switchyard workflows", subs: []*command{
			{name: "list", help: "List workflows", run: workflowsList},
			{name: "run", help: "Start a workflow", run: workflowsRun, args: []argument{workflow},
				options: []option{{name: "input", value: "text", help: "input text, or - to read stdin"},
					{name: "wait", help: "wait for the result and print it"}}},
			{name: "import", help: "Create a workflow from a JSON file", run: workflowsImport,
				args:    []argument{{name: "file", help: "workflow file, or - to read stdin"}},
				options: []option{{name: "name", value: "name", help: "name of the new workflow"}}},
			{name: "export", help: "Write a workflow as JSON", run: workflowsExport,
				args: []argument{workflow, {name: "file", help: "file to write (stdout when omitted)", optional: true}}}}},
		{name: "runs", help: "Show workflow runs, or one run", run: runs,
			args: []argument{{name: "id", help: "run id", optional: true}},
			options: []option{{name: "tail", value: "n", help: "number of runs", fallback: "20"},
				{name: "workflow", value: "workflow", help: "only runs of this workflow"},
				{name: "status", value: "status", help: "queued, running, waiting, succeeded, failed, or cancelled"}}},
		{name: "switchyard", help: "Turn the Switchyard tab on or off", subs: []*command{
			{name: "on", help: "Turn Switchyard on", run: func(c *call) error { return c.toggle(true) }},
			{name: "off", help: "Turn Switchyard off. Schedules and webhooks stop.", run: func(c *call) error { return c.toggle(false) }}}},
	}
}

func providersList(c *call) error {
	var status struct {
		Port int `json:"port"`
	}
	if _, err := c.fetch("GET", "/status", nil, &status); err != nil {
		return err
	}
	var custom struct {
		Custom *core.CustomProvider `json:"custom"`
	}
	if _, err := c.fetch("GET", "/providers/custom", nil, &custom); err != nil {
		return err
	}
	type view struct {
		Provider core.Provider `json:"provider"`
		Label    string        `json:"label"`
		BaseURL  string        `json:"baseUrl"`
		Upstream string        `json:"upstream"`
	}
	urls := core.ProxyBaseURLs(status.Port)
	var views []view
	var rows [][]string
	for _, info := range core.Providers {
		upstream := info.BaseURL
		if info.ID == core.Custom {
			upstream = "not configured"
			if custom.Custom != nil {
				upstream = custom.Custom.BaseURL
			}
		}
		views = append(views, view{info.ID, info.Label, urls[string(info.ID)], upstream})
		rows = append(rows, []string{string(info.ID), urls[string(info.ID)], upstream})
	}
	return c.emit(table([]string{"provider", "local base URL", "sends to"}, rows), struct {
		OK        bool   `json:"ok"`
		Providers []view `json:"providers"`
	}{true, views})
}

func providersCustom(c *call) error {
	if c.has("clear") {
		raw, err := c.request("DELETE", "/providers/custom", nil)
		if err != nil {
			return err
		}
		return c.emit("Removed the custom provider.", raw)
	}
	if c.options["url"] == "" || !c.has("input") || !c.has("output") {
		return usageError("Set --url, --input, and --output together, or use --clear.")
	}
	input, err := parseUSD(c.options["input"])
	if err != nil {
		return err
	}
	output, err := parseUSD(c.options["output"])
	if err != nil {
		return err
	}
	raw, err := c.request("PUT", "/providers/custom", core.CustomProvider{BaseURL: c.options["url"], InputPerMillion: input, OutputPerMillion: output})
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("The custom provider sends to %s. Prices per million tokens: input %s, output %s.",
		c.options["url"], core.FormatUSD(toMicros(input)), core.FormatUSD(toMicros(output))), raw)
}

type workflowView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	App       string   `json:"app"`
	Version   int      `json:"version"`
	UpdatedAt string   `json:"updatedAt"`
	LastRun   *runView `json:"lastRun"`
}

type runView struct {
	ID           string          `json:"id"`
	WorkflowName string          `json:"workflowName"`
	Status       string          `json:"status"`
	Trigger      string          `json:"trigger"`
	Tokens       int64           `json:"tokens"`
	CostMicros   int64           `json:"costMicros"`
	CreatedAt    string          `json:"createdAt"`
	Output       json.RawMessage `json:"output"`
	Error        *string         `json:"error"`
	Approvals    []struct {
		NodeID  string `json:"nodeId"`
		Name    string `json:"name"`
		Message string `json:"message"`
	} `json:"approvals"`
}

func (c *call) workflows() ([]workflowView, json.RawMessage, error) {
	var payload struct {
		Workflows []workflowView `json:"workflows"`
	}
	raw, err := c.fetch("GET", "/switchyard/workflows", nil, &payload)
	return payload.Workflows, raw, err
}

func (c *call) findWorkflow(wanted string) (workflowView, error) {
	workflows, _, err := c.workflows()
	if err != nil {
		return workflowView{}, err
	}
	var named []workflowView
	for _, workflow := range workflows {
		if workflow.ID == wanted {
			return workflow, nil
		}
		if strings.EqualFold(workflow.Name, wanted) {
			named = append(named, workflow)
		}
	}
	switch len(named) {
	case 0:
		return workflowView{}, usageError(fmt.Sprintf("No workflow has the id or name %q. See: spndr workflows list", wanted))
	case 1:
		return named[0], nil
	}
	return workflowView{}, usageError(fmt.Sprintf("%d workflows have the name %q. Use the id.", len(named), wanted))
}

func workflowsList(c *call) error {
	workflows, raw, err := c.workflows()
	if err != nil {
		return err
	}
	human := "No workflows yet. Create one in the Switchyard tab, or use: spndr workflows import <file>"
	if len(workflows) > 0 {
		rows := make([][]string, len(workflows))
		for i, workflow := range workflows {
			last := "never"
			if workflow.LastRun != nil {
				last = workflow.LastRun.Status
			}
			rows[i] = []string{workflow.ID, workflow.Name, workflow.App, strconv.Itoa(workflow.Version), last, workflow.UpdatedAt}
		}
		human = table([]string{"id", "name", "app", "version", "last run", "updated"}, rows)
	}
	return c.emit(human, raw)
}

func workflowsRun(c *call) error {
	workflow, err := c.findWorkflow(c.arg(0))
	if err != nil {
		return err
	}
	text := c.options["input"]
	if text == "-" {
		raw, err := readLimited("-")
		if err != nil {
			return err
		}
		text = string(raw)
	}
	var started struct {
		Run runView `json:"run"`
	}
	raw, err := c.fetch("POST", "/switchyard/workflows/"+url.PathEscape(workflow.ID)+"/runs",
		map[string]any{"input": map[string]string{"text": text}}, &started)
	if err != nil {
		return err
	}
	if !c.has("wait") {
		return c.emit(fmt.Sprintf("Started run %s of %s. See it with: spndr runs %s", started.Run.ID, workflow.Name, started.Run.ID), raw)
	}
	ctx, cancel := untilInterrupt()
	defer cancel()
	for {
		run, raw, err := c.runDetail(started.Run.ID)
		if err != nil {
			return err
		}
		if run.Status != "queued" && run.Status != "running" {
			if err := c.emit(describeRun(run), raw); err != nil {
				return err
			}
			if run.Status == "failed" || run.Status == "cancelled" {
				return exitCode(1)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return exitCode(130)
		case <-time.After(pollEvery):
		}
	}
}

func (c *call) runDetail(id string) (runView, json.RawMessage, error) {
	var payload struct {
		Run runView `json:"run"`
	}
	raw, err := c.fetch("GET", "/switchyard/runs/"+url.PathEscape(id), nil, &payload)
	return payload.Run, raw, err
}

func describeRun(run runView) string {
	lines := []string{fmt.Sprintf("Run %s of %s: %s. %d tokens, %s.", run.ID, run.WorkflowName, run.Status, run.Tokens, core.FormatUSD(run.CostMicros))}
	if run.Error != nil && *run.Error != "" {
		lines = append(lines, "", core.Redact(*run.Error))
	}
	for _, approval := range run.Approvals {
		lines = append(lines, "", fmt.Sprintf("%s waits for approval: %s", approval.Name, approval.Message))
	}
	if len(run.Output) > 0 && string(run.Output) != "null" {
		var text string
		if json.Unmarshal(run.Output, &text) != nil {
			var pretty bytes.Buffer
			if json.Indent(&pretty, run.Output, "", "  ") == nil {
				text = pretty.String()
			} else {
				text = string(run.Output)
			}
		}
		lines = append(lines, "", text)
	}
	return strings.Join(lines, "\n")
}

func readLimited(file string) ([]byte, error) {
	var source io.Reader = os.Stdin
	if file != "-" {
		opened, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer opened.Close()
		source = opened
	}
	raw, err := io.ReadAll(io.LimitReader(source, maxImport+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxImport {
		return nil, usageError("The input is larger than 5 MB.")
	}
	return raw, nil
}

func workflowsImport(c *call) error {
	raw, err := readLimited(c.arg(0))
	if err != nil {
		return err
	}
	var file struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Graph       json.RawMessage `json:"graph"`
		Nodes       json.RawMessage `json:"nodes"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return usageError("The workflow file is not JSON.")
	}
	if len(file.Graph) == 0 && len(file.Nodes) > 0 {
		file.Graph = raw
	}
	if len(file.Graph) == 0 {
		return usageError("The workflow file has no graph. Use a file from: spndr workflows export <workflow>")
	}
	if c.options["name"] != "" {
		file.Name = c.options["name"]
	}
	if file.Name == "" {
		file.Name = "Imported workflow"
	}
	var created struct {
		Workflow workflowView `json:"workflow"`
	}
	reply, err := c.fetch("POST", "/switchyard/workflows", map[string]any{
		"import": map[string]any{"name": file.Name, "description": file.Description, "graph": file.Graph},
	}, &created)
	if err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Imported %s (%s).", created.Workflow.Name, created.Workflow.ID), reply)
}

func workflowsExport(c *call) error {
	workflow, err := c.findWorkflow(c.arg(0))
	if err != nil {
		return err
	}
	raw, err := c.request("GET", "/switchyard/workflows/"+url.PathEscape(workflow.ID)+"/export", nil)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	file := c.arg(1)
	if file == "" || file == "-" {
		c.write(pretty.String())
		return nil
	}
	if err := os.WriteFile(file, pretty.Bytes(), 0o600); err != nil {
		return err
	}
	return c.emit(fmt.Sprintf("Wrote %s to %s.", workflow.Name, file), struct {
		OK   bool   `json:"ok"`
		File string `json:"file"`
		ID   string `json:"id"`
	}{true, file, workflow.ID})
}

func runs(c *call) error {
	if id := c.arg(0); id != "" {
		run, raw, err := c.runDetail(id)
		if err != nil {
			return err
		}
		return c.emit(describeRun(run), raw)
	}
	tail, err := parseTail(c.options["tail"])
	if err != nil {
		return err
	}
	query := url.Values{"limit": {strconv.Itoa(tail)}}
	if wanted := c.options["workflow"]; wanted != "" {
		workflow, err := c.findWorkflow(wanted)
		if err != nil {
			return err
		}
		query.Set("workflow", workflow.ID)
	}
	if c.has("status") {
		switch c.options["status"] {
		case "queued", "running", "waiting", "succeeded", "failed", "cancelled":
			query.Set("status", c.options["status"])
		default:
			return usageError("--status must be queued, running, waiting, succeeded, failed, or cancelled.")
		}
	}
	var payload struct {
		Runs []runView `json:"runs"`
	}
	raw, err := c.fetch("GET", "/switchyard/runs?"+query.Encode(), nil, &payload)
	if err != nil {
		return err
	}
	human := "No runs yet."
	if len(payload.Runs) > 0 {
		rows := make([][]string, len(payload.Runs))
		for i, run := range payload.Runs {
			rows[i] = []string{run.ID, run.WorkflowName, run.Status, run.Trigger, strconv.FormatInt(run.Tokens, 10),
				core.FormatUSD(run.CostMicros), run.CreatedAt}
		}
		human = table([]string{"id", "workflow", "status", "trigger", "tokens", "cost", "created"}, rows)
	}
	return c.emit(human, raw)
}

func (c *call) toggle(enabled bool) error {
	raw, err := c.request("PATCH", "/switchyard/settings", map[string]bool{"enabled": enabled})
	if err != nil {
		return err
	}
	human := "Switchyard is off. Your workflows and runs are kept."
	if enabled {
		human = "Switchyard is on. Open the dashboard to see the tab."
	}
	return c.emit(human, raw)
}
