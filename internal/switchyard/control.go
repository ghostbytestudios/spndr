package switchyard

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
	"github.com/ghostbytestudios/spndr/internal/keystore"
)

const controlRoot = "/api/v1/switchyard"

type reply struct {
	status int
	body   any
}

func created(body any) reply { return reply{status: http.StatusCreated, body: body} }

var done = map[string]bool{"ok": true}

func (s *Service) controlRoutes() http.Handler {
	mux := http.NewServeMux()
	handle := func(route string, fn func(r *http.Request) (any, error)) {
		method, path, _ := strings.Cut(route, " ")
		mux.HandleFunc(method+" "+controlRoot+path, func(w http.ResponseWriter, r *http.Request) {
			body, err := fn(r)
			if err != nil {
				s.writeError(w, err)
				return
			}
			if answer, ok := body.(reply); ok {
				httpx.JSON(w, answer.status, answer.body)
				return
			}
			httpx.JSON(w, http.StatusOK, body)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "Switchyard has no such address.")
	})

	handle("GET /summary", s.getSummary)
	handle("GET /settings", func(r *http.Request) (any, error) { return s.settings(r.Context()), nil })
	handle("PATCH /settings", s.patchSettings)
	handle("GET /models", s.getModels)
	handle("GET /templates", func(*http.Request) (any, error) { return templateList(), nil })
	handle("POST /cron", postCron)

	handle("GET /workflows", func(*http.Request) (any, error) {
		list, err := s.workflows()
		return map[string]any{"workflows": list}, err
	})
	handle("POST /workflows", func(r *http.Request) (any, error) {
		var request createRequest
		if err := readBody(r, maxGraphBytes, &request); err != nil {
			return nil, err
		}
		made, warnings, err := s.createWorkflow(r.Context(), request)
		if err != nil {
			return nil, err
		}
		return created(map[string]any{"workflow": made, "warnings": warnings}), nil
	})
	handle("GET /workflows/{id}", func(r *http.Request) (any, error) {
		found, err := s.workflow(r.PathValue("id"))
		return map[string]any{"workflow": found}, err
	})
	handle("PUT /workflows/{id}", func(r *http.Request) (any, error) {
		var request struct {
			Graph json.RawMessage `json:"graph"`
			Note  string          `json:"note"`
		}
		if err := readBody(r, maxGraphBytes, &request); err != nil {
			return nil, err
		}
		saved, warnings, err := s.saveWorkflow(r.Context(), r.PathValue("id"), request.Graph, request.Note)
		return map[string]any{"workflow": saved, "warnings": warnings}, err
	})
	handle("PATCH /workflows/{id}", func(r *http.Request) (any, error) {
		var request patchRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		saved, err := s.patchWorkflow(r.PathValue("id"), request)
		return map[string]any{"workflow": saved}, err
	})
	handle("DELETE /workflows/{id}", func(r *http.Request) (any, error) { return done, s.deleteWorkflow(r.PathValue("id")) })
	handle("POST /workflows/{id}/duplicate", func(r *http.Request) (any, error) {
		made, err := s.duplicateWorkflow(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return created(map[string]any{"workflow": made}), nil
	})
	handle("GET /workflows/{id}/export", func(r *http.Request) (any, error) {
		found, err := s.workflow(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return struct {
			Format      string          `json:"format"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			SampleInput json.RawMessage `json:"sampleInput"`
			Graph       json.RawMessage `json:"graph"`
		}{workflowsFile, found.Name, found.Description, found.SampleInput, found.Graph}, nil
	})
	handle("GET /workflows/{id}/versions", func(r *http.Request) (any, error) {
		list, err := s.versions(r.PathValue("id"))
		return map[string]any{"versions": list}, err
	})
	handle("GET /workflows/{id}/versions/{version}", func(r *http.Request) (any, error) {
		version, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
		if err != nil || version < 1 {
			return nil, bad("The version must be a whole number, 1 or more.")
		}
		return s.version(r.PathValue("id"), version)
	})
	handle("GET /workflows/{id}/runs", func(r *http.Request) (any, error) {
		limit, err := whole(r, "limit")
		if err != nil {
			return nil, err
		}
		if found, err := exists(s.db, "SELECT 1 FROM workflows WHERE id = ?", r.PathValue("id")); err != nil || !found {
			if err == nil {
				err = missing("Workflow")
			}
			return nil, err
		}
		list, err := s.runs(r.PathValue("id"), "", limit)
		return map[string]any{"runs": list}, err
	})
	handle("POST /workflows/{id}/runs", func(r *http.Request) (any, error) {
		var request runRequest
		if err := readBody(r, httpx.MaxBody, &request); err != nil {
			return nil, err
		}
		run, err := s.requestRun(r.PathValue("id"), originManual, request)
		if err != nil {
			return nil, err
		}
		return created(map[string]any{"run": run}), nil
	})

	handle("GET /runs", func(r *http.Request) (any, error) {
		limit, err := whole(r, "limit")
		if err != nil {
			return nil, err
		}
		list, err := s.runs(r.URL.Query().Get("workflow"), r.URL.Query().Get("status"), limit)
		return map[string]any{"runs": list}, err
	})
	detail := func(id string, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		run, err := s.runDetail(id)
		return map[string]any{"run": run}, err
	}
	handle("GET /runs/{id}", func(r *http.Request) (any, error) { return detail(r.PathValue("id"), nil) })
	handle("DELETE /runs/{id}", func(r *http.Request) (any, error) { return done, s.deleteRun(r.PathValue("id")) })
	handle("POST /runs/{id}/cancel", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		return detail(id, s.cancelRun(id, originManual))
	})
	handle("POST /runs/{id}/approvals", func(r *http.Request) (any, error) {
		var request approvalRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		return detail(id, s.decide(id, originManual, request))
	})
	mux.HandleFunc("GET "+controlRoot+"/runs/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		s.serveEvents(w, r, 0, s.writeError)
	})

	handle("GET /variables", func(*http.Request) (any, error) {
		list, err := s.variables()
		return map[string]any{"variables": list}, err
	})
	saveVariable := func(r *http.Request) (any, error) {
		var request variable
		if err := readBody(r, httpx.MaxBody, &request); err != nil {
			return nil, err
		}
		return item(r, func(id string) (any, error) { return s.saveVariable(id, request) })
	}
	handle("POST /variables", saveVariable)
	handle("PUT /variables/{id}", saveVariable)
	handle("DELETE /variables/{id}", func(r *http.Request) (any, error) {
		_, err := s.deleteNamed("variables", r.PathValue("id"), "Variable", "variable.deleted")
		return done, err
	})

	handle("GET /connections", func(*http.Request) (any, error) {
		list, err := s.connections()
		return map[string]any{"connections": list}, err
	})
	saveConnection := func(r *http.Request) (any, error) {
		var request connectionRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		return item(r, func(id string) (any, error) { return s.saveConnection(id, request) })
	}
	handle("POST /connections", saveConnection)
	handle("PUT /connections/{id}", saveConnection)
	handle("DELETE /connections/{id}", func(r *http.Request) (any, error) { return done, s.deleteConnection(r.PathValue("id")) })

	handle("GET /tools", func(*http.Request) (any, error) {
		list, err := s.customTools()
		builtin := []map[string]any{}
		for _, tool := range sampleTools {
			builtin = append(builtin, map[string]any{"name": tool.Name, "description": tool.Description, "example": true})
		}
		return map[string]any{"builtin": builtin, "tools": list}, err
	})
	saveTool := func(r *http.Request) (any, error) {
		var request customTool
		if err := readBody(r, httpx.MaxBody, &request); err != nil {
			return nil, err
		}
		return item(r, func(id string) (any, error) { return s.saveTool(id, request) })
	}
	handle("POST /tools", saveTool)
	handle("PUT /tools/{id}", saveTool)
	handle("DELETE /tools/{id}", func(r *http.Request) (any, error) {
		_, err := s.deleteNamed("custom_tools", r.PathValue("id"), "Tool", "custom_tool.removed")
		return done, err
	})

	handle("GET /mcp", func(*http.Request) (any, error) {
		list, err := s.mcpServers()
		return map[string]any{"servers": list}, err
	})
	handle("POST /mcp", func(r *http.Request) (any, error) {
		var request mcpRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		return item(r, func(string) (any, error) { return s.saveServer(request) })
	})
	handle("DELETE /mcp/{id}", func(r *http.Request) (any, error) {
		_, err := s.deleteNamed("mcp_servers", r.PathValue("id"), "MCP server", "mcp_server.removed")
		return done, err
	})
	handle("POST /mcp/{id}/sync", func(r *http.Request) (any, error) {
		server, err := s.syncServer(r.PathValue("id"))
		return map[string]any{"item": server}, err
	})

	handle("GET /api-keys", func(*http.Request) (any, error) {
		list, err := s.apiKeys()
		return map[string]any{"keys": list}, err
	})
	handle("POST /api-keys", func(r *http.Request) (any, error) {
		var request struct {
			Name string `json:"name"`
		}
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		key, raw, err := s.createKey(request.Name)
		if err != nil {
			return nil, err
		}
		return created(map[string]any{"item": key, "key": raw}), nil
	})
	handle("DELETE /api-keys/{id}", func(r *http.Request) (any, error) {
		_, err := s.deleteNamed("api_keys", r.PathValue("id"), "API key", "api_key.revoked")
		return done, err
	})

	handle("GET /webhooks", func(*http.Request) (any, error) {
		list, err := s.webhooks()
		return map[string]any{"webhooks": list}, err
	})
	handle("PUT /webhooks/{workflowId}", func(r *http.Request) (any, error) {
		var request webhookRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		saved, secret, err := s.saveWebhook(r.PathValue("workflowId"), request)
		body := map[string]any{"item": saved}
		if secret != "" {
			body["secret"] = secret
		}
		return body, err
	})
	handle("DELETE /webhooks/{workflowId}", func(r *http.Request) (any, error) { return done, s.deleteWebhook(r.PathValue("workflowId")) })

	handle("GET /activity", func(r *http.Request) (any, error) {
		limit, err := whole(r, "limit")
		if err != nil {
			return nil, err
		}
		list, err := s.activity(limit)
		return map[string]any{"entries": list}, err
	})
	return mux
}

func item(r *http.Request, save func(id string) (any, error)) (any, error) {
	saved, err := save(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if r.Method == http.MethodPost {
		return created(map[string]any{"item": saved}), nil
	}
	return map[string]any{"item": saved}, nil
}

func number(r *http.Request, name string) (float64, bool, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return 0, false, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value != value || value > 1e15 || value < -1e15 {
		return 0, false, bad("%s must be a number.", name)
	}
	return value, true, nil
}

func whole(r *http.Request, name string) (int, error) {
	value, _, err := number(r, name)
	return int(value), err
}

func (s *Service) getSummary(r *http.Request) (any, error) {
	waiting, err := s.waiting()
	if err != nil {
		return nil, err
	}
	recent, err := s.runs("", "", 8)
	if err != nil {
		return nil, err
	}
	var counts struct {
		Workflows int `json:"workflows"`
		Running   int `json:"running"`
		Waiting   int `json:"waiting"`
	}
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM workflows), (SELECT COUNT(*) FROM runs WHERE status IN ('queued', 'running')),
		(SELECT COUNT(*) FROM runs WHERE status = 'waiting')`).Scan(&counts.Workflows, &counts.Running, &counts.Waiting); err != nil {
		return nil, err
	}
	return map[string]any{"enabled": s.enabled(), "engine": s.engine.status(r.Context()), "counts": counts, "waiting": waiting, "recent": recent}, nil
}

type language struct {
	ID      string  `json:"id"`
	OK      bool    `json:"ok"`
	Message *string `json:"message"`
}

func (s *Service) languages(ctx context.Context) []language {
	ctx, stop := context.WithTimeout(ctx, versionTimeout)
	defer stop()
	var answer struct {
		Languages []language `json:"languages"`
	}
	err := s.engine.ask(ctx, "languages", struct{}{}, &answer)
	if err == nil && len(answer.Languages) > 0 {
		return answer.Languages
	}
	reason := "The workflow engine did not list this language."
	if err != nil {
		reason = err.Error()
	}
	return []language{{ID: "python", Message: &reason}, {ID: "javascript", Message: &reason}, {ID: "typescript", Message: &reason}}
}

func (s *Service) settings(ctx context.Context) any {
	current := s.deps.Config().Switchyard
	return map[string]any{
		"enabled": current.Enabled, "codeNodes": current.CodeNodes, "privateHosts": current.PrivateHosts, "retentionDays": current.RetentionDays,
		"languages": s.languages(ctx),
	}
}

func (s *Service) patchSettings(r *http.Request) (any, error) {
	var request struct {
		Enabled       *bool `json:"enabled"`
		CodeNodes     *bool `json:"codeNodes"`
		PrivateHosts  *bool `json:"privateHosts"`
		RetentionDays *int  `json:"retentionDays"`
	}
	if err := readBody(r, maxPublicBody, &request); err != nil {
		return nil, err
	}
	if days := request.RetentionDays; days != nil && (*days < 0 || *days > 3650) {
		return nil, bad("The number of days must be between 0 and 3650. Use 0 to keep runs until you delete them.")
	}
	before := s.deps.Config().Switchyard
	changes := map[string]any{}
	if request.Enabled != nil && *request.Enabled && !before.Enabled {
		if err := s.resetSchedules(); err != nil {
			return nil, err
		}
	}
	err := s.deps.SaveConfig(func(config *core.Config) {
		target := &config.Switchyard
		if request.Enabled != nil {
			target.Enabled = *request.Enabled
			changes["enabled"] = *request.Enabled
		}
		if request.CodeNodes != nil {
			target.CodeNodes = *request.CodeNodes
			changes["codeNodes"] = *request.CodeNodes
		}
		if request.PrivateHosts != nil {
			target.PrivateHosts = *request.PrivateHosts
			changes["privateHosts"] = *request.PrivateHosts
		}
		if request.RetentionDays != nil {
			target.RetentionDays = *request.RetentionDays
			changes["retentionDays"] = *request.RetentionDays
		}
	})
	if err != nil {
		return nil, err
	}
	if len(changes) > 0 {
		if err := audit(s.db, "", "settings.changed", "", changes); err != nil {
			return nil, err
		}
	}
	if !before.Enabled && s.enabled() {
		s.poke()
	}
	if request.RetentionDays != nil {
		s.background(func() { s.sweep(time.Now()) })
	}
	return s.settings(r.Context()), nil
}

func (s *Service) getModels(*http.Request) (any, error) {
	keys, err := keystore.List(s.deps.Keys, s.deps.Config().Custom != nil)
	if err != nil {
		return nil, err
	}
	ready := map[core.Provider]keystore.KeyStatus{}
	for _, key := range keys {
		ready[key.Provider] = key
	}
	type model struct {
		Provider     core.Provider `json:"provider"`
		Label        string        `json:"label"`
		Ready        bool          `json:"ready"`
		Reason       *string       `json:"reason"`
		DefaultModel string        `json:"defaultModel"`
		ModelHint    string        `json:"modelHint"`
		Models       []string      `json:"models"`
	}
	pricing := s.deps.Pricing()
	out := []model{}
	for _, info := range core.Providers {
		entry := model{Provider: info.ID, Label: info.Label, Ready: true, DefaultModel: defaultModel(info), ModelHint: info.ModelHint, Models: []string{}}
		if names := pricing.Models(info.ID); len(names) > 0 {
			entry.Models = names
		}
		status := ready[info.ID]
		switch {
		case !status.Configured:
			entry.Ready, entry.Reason = false, text("Set the address and the prices of the custom provider in Spndr.")
		case status.Required && !status.Set:
			entry.Ready, entry.Reason = false, text("Add a "+info.Label+" key in Spndr.")
		}
		out = append(out, entry)
	}
	return map[string]any{"models": out}, nil
}

func templateList() any {
	type row struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Nodes       int    `json:"nodes"`
	}
	out := []row{}
	for _, t := range templates {
		parsed, _ := parseGraph(t.Graph)
		out = append(out, row{t.Slug, t.Name, t.Description, len(parsed.Nodes)})
	}
	return map[string]any{"templates": out}
}

func postCron(r *http.Request) (any, error) {
	var request struct {
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
	}
	if err := readBody(r, maxPublicBody, &request); err != nil {
		return nil, err
	}
	times, err := nextTimes(request.Cron, request.Timezone, time.Now(), 3)
	if err != nil {
		return nil, bad("%s.", strings.ToUpper(err.Error()[:1])+err.Error()[1:])
	}
	next := make([]string, len(times))
	for index, at := range times {
		next[index] = core.ISO(at)
	}
	return map[string]any{"ok": true, "next": next}, nil
}
