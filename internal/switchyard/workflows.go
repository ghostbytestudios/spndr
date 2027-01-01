package switchyard

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	maxName        = 80
	maxDescription = 500
	maxNote        = 200
	maxVersions    = 200
	maxGraphBytes  = 4 * 1024 * 1024
	blankGraph     = `{"nodes":[{"id":"trigger_1","name":"Start","type":"trigger","position":{"x":0,"y":0},"config":{"kind":"manual"}}],"edges":[],"state":{}}`
)

//go:embed assets/templates.json
var templatesJSON []byte

type template struct {
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	SampleInput json.RawMessage `json:"sampleInput"`
	Graph       json.RawMessage `json:"graph"`
}

var templates = func() []template {
	var list []template
	if err := json.Unmarshal(templatesJSON, &list); err != nil {
		panic(err)
	}
	return list
}()

type workflow struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	App         string      `json:"app"`
	Example     bool        `json:"example"`
	Version     int64       `json:"version"`
	CreatedAt   string      `json:"createdAt"`
	UpdatedAt   string      `json:"updatedAt"`
	LastRun     *runSummary `json:"lastRun"`
	NextRunAt   *string     `json:"nextRunAt"`
	Scheduled   bool        `json:"scheduled"`
	Webhook     bool        `json:"webhook"`
	Archived    bool        `json:"archived"`
}

type workflowDetail struct {
	workflow
	Graph       json.RawMessage `json:"graph"`
	SampleInput json.RawMessage `json:"sampleInput"`
}

const workflowColumns = `SELECT w.id, w.name, w.description, w.app, w.example, w.current_version, w.created_at, w.updated_at,
  c.next_run_at, c.workflow_id IS NOT NULL, EXISTS (SELECT 1 FROM webhooks h WHERE h.workflow_id = w.id)
  FROM workflows w LEFT JOIN schedules c ON c.workflow_id = w.id`

func scanWorkflow(row scanner) (workflow, error) {
	var w workflow
	err := row.Scan(&w.ID, &w.Name, &w.Description, &w.App, &w.Example, &w.Version, &w.CreatedAt, &w.UpdatedAt, &w.NextRunAt, &w.Scheduled, &w.Webhook)
	return w, err
}

func (s *Service) workflows() ([]workflow, error) {
	list, err := collect(s.db, scanWorkflow, workflowColumns+" ORDER BY w.updated_at DESC, w.rowid DESC")
	if err != nil {
		return nil, err
	}
	latest, err := collect(s.db, scanRun, runColumns+" WHERE r.rowid IN (SELECT MAX(rowid) FROM runs GROUP BY workflow_id)")
	if err != nil {
		return nil, err
	}
	byWorkflow := map[string]*runSummary{}
	for index := range latest {
		s.liveCost(&latest[index])
		byWorkflow[latest[index].WorkflowID] = &latest[index]
	}
	for index := range list {
		list[index].LastRun = byWorkflow[list[index].ID]
	}
	return list, nil
}

func (s *Service) workflow(id string) (*workflowDetail, error) {
	base, err := scanWorkflow(s.db.QueryRow(workflowColumns+" WHERE w.id = ?", id))
	if notFound(err) {
		return nil, missing("Workflow")
	}
	if err != nil {
		return nil, err
	}
	detail := workflowDetail{workflow: base}
	var graphText string
	var sample *string
	if err := s.db.QueryRow(`SELECT v.graph, w.sample_input FROM workflows w JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = w.current_version
		WHERE w.id = ?`, id).Scan(&graphText, &sample); err != nil {
		return nil, err
	}
	detail.Graph, detail.SampleInput = json.RawMessage(graphText), rawOrNull(sample)
	recent, err := s.runs(id, "", 1)
	if err != nil {
		return nil, err
	}
	if len(recent) > 0 {
		detail.LastRun = &recent[0]
	}
	return &detail, nil
}

func cleanName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", bad("A workflow needs a name.")
	}
	if utf8.RuneCountInString(name) > maxName {
		return "", bad("A workflow name can have %d characters at most.", maxName)
	}
	return name, nil
}

func cleanDescription(value string) (string, error) {
	description := strings.TrimSpace(value)
	if utf8.RuneCountInString(description) > maxDescription {
		return "", bad("A workflow description can have %d characters at most.", maxDescription)
	}
	return description, nil
}

func cleanSample(raw json.RawMessage) any {
	var sample struct {
		Text string `json:"text"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &sample) != nil || sample.Text == "" {
		return nil
	}
	return encode(map[string]string{"text": cutRunes(sample.Text, maxInputText)})
}

func (s *Service) chooseApp(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name != "" {
		app, err := s.deps.Store.AppByName(name)
		if err != nil {
			return "", err
		}
		if app == nil {
			return "", bad("Spndr has no app with the name %q.", name)
		}
		return name, nil
	}
	var done string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = 'default_app_created'").Scan(&done)
	if err == nil {
		return defaultApp, nil
	}
	if !notFound(err) {
		return "", err
	}
	app, err := s.deps.Store.AppByName(defaultApp)
	if err != nil {
		return "", err
	}
	now := time.Now()
	if app == nil {
		_, _, err := s.deps.Store.CreateApp(defaultApp, now)
		if err != nil && core.CodeOf(err) != "app_exists" {
			return "", err
		}
		if err == nil {
			s.publish(map[string]any{"type": "app.changed", "at": core.ISO(now), "app": defaultApp, "action": "created"})
		}
	}
	_, err = s.db.Exec("INSERT INTO settings (key, value) VALUES ('default_app_created', ?) ON CONFLICT(key) DO NOTHING", core.ISO(now))
	return defaultApp, err
}

type newWorkflow struct {
	name        string
	description string
	app         string
	example     bool
	sample      any
	graph       json.RawMessage
	source      map[string]any
}

func (s *Service) insertWorkflow(input newWorkflow) (*workflowDetail, error) {
	parsed, err := parseGraph(input.graph)
	if err != nil {
		return nil, err
	}
	id, now := core.NewID(), core.ISO(time.Now())
	err = s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO workflows (id, name, description, app, example, sample_input, current_version, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`, id, input.name, input.description, input.app, input.example, input.sample, now, now); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO workflow_versions (workflow_id, version, graph, created_at) VALUES (?, 1, ?, ?)", id, string(input.graph), now); err != nil {
			return err
		}
		if err := applySchedule(tx, id, parsed); err != nil {
			return err
		}
		return audit(tx, "", "workflow.created", id, input.source)
	})
	if err != nil {
		return nil, err
	}
	s.workflowChanged(id, "created")
	return s.workflow(id)
}

func (s *Service) workflowChanged(id, action string) {
	s.publish(map[string]any{"type": "workflow.changed", "at": core.ISO(time.Now()), "workflowId": id, "action": action})
}

type importFile struct {
	Format      *string         `json:"format"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	SampleInput json.RawMessage `json:"sampleInput"`
	Graph       json.RawMessage `json:"graph"`
}

type createRequest struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	App         string          `json:"app"`
	Template    string          `json:"template"`
	Import      json.RawMessage `json:"import"`
}

func (s *Service) createWorkflow(ctx context.Context, request createRequest) (*workflowDetail, []string, error) {
	input := newWorkflow{graph: json.RawMessage(blankGraph), source: map[string]any{"blank": true}}
	warnings := []string{}
	var err error
	switch {
	case request.Template != "":
		var found *template
		for index := range templates {
			if templates[index].Slug == request.Template {
				found = &templates[index]
			}
		}
		if found == nil {
			return nil, nil, missing("Template")
		}
		input.name, input.description, input.graph = found.Name, found.Description, found.Graph
		if strings.TrimSpace(request.Name) != "" {
			if input.name, err = cleanName(request.Name); err != nil {
				return nil, nil, err
			}
		}
		input.sample, input.example, input.source = cleanSample(found.SampleInput), true, map[string]any{"template": found.Slug}
	case len(request.Import) > 0 && string(request.Import) != "null":
		var file importFile
		if decode(request.Import, &file) != nil {
			return nil, nil, bad("The file is not a workflow export.")
		}
		if file.Format != nil && *file.Format != workflowsFile {
			return nil, nil, bad("The file is not a Switchyard workflow export. The format must be %q.", workflowsFile)
		}
		if input.name, err = cleanName(file.Name); err != nil {
			return nil, nil, err
		}
		if input.description, err = cleanDescription(file.Description); err != nil {
			return nil, nil, err
		}
		known, err := s.connectionIDs()
		if err != nil {
			return nil, nil, err
		}
		adapted, changes := adaptImport(file.Graph, known)
		normal, notes, err := s.checkGraph(ctx, "", adapted, false, true)
		if err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, changes...)
		for _, note := range notes {
			warnings = append(warnings, note)
		}
		input.graph, input.sample, input.source = normal, cleanSample(file.SampleInput), map[string]any{"imported": true}
	default:
		if input.name, err = cleanName(request.Name); err != nil {
			return nil, nil, err
		}
		if input.description, err = cleanDescription(request.Description); err != nil {
			return nil, nil, err
		}
	}
	if input.app, err = s.chooseApp(request.App); err != nil {
		return nil, nil, err
	}
	created, err := s.insertWorkflow(input)
	return created, warnings, err
}

func (s *Service) checkGraph(ctx context.Context, workflowID string, raw json.RawMessage, example, importing bool) (json.RawMessage, []string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, bad("Invalid workflow: the graph is missing.")
	}
	normal, err := s.engine.check(ctx, raw)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseGraph(normal)
	if err != nil {
		return nil, nil, err
	}
	if n := parsed.schedule(); n != nil {
		if _, err := nextTimes(n.Config.Cron, n.Config.Timezone, time.Now(), 1); err != nil {
			return nil, nil, bad("Invalid schedule %q in %s: %s.", n.Config.Cron, n.Config.Timezone, err)
		}
	}
	warnings := []string{}
	known, err := s.connectionIDs()
	if err != nil {
		return nil, nil, err
	}
	all, err := collect(s.db, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	}, "SELECT id FROM workflows")
	if err != nil {
		return nil, nil, err
	}
	present := map[string]bool{}
	for _, id := range all {
		present[id] = true
	}
	for _, n := range parsed.Nodes {
		switch n.Type {
		case "http":
			if n.Config.ConnectionID != "" && !known[n.Config.ConnectionID] {
				return nil, nil, bad("The node %q uses a connection that does not exist.", n.Name)
			}
		case "code":
			for _, secret := range n.Config.Secrets {
				if secret.Kind == "connection" && !known[secret.ID] {
					return nil, nil, bad("The node %q uses a connection that does not exist for the secret %s.", n.Name, secret.Name)
				}
			}
		case "subworkflow":
			if workflowID != "" && n.Config.WorkflowID == workflowID {
				return nil, nil, bad("The node %q cannot run its own workflow.", n.Name)
			}
			if !present[n.Config.WorkflowID] {
				if !importing {
					return nil, nil, bad("The node %q uses a workflow that does not exist.", n.Name)
				}
				warnings = append(warnings, fmt.Sprintf("The node %q uses a workflow that is not here. Select a workflow in the node settings.", n.Name))
			}
		}
	}
	if !example {
		warnings = append(warnings, parsed.exampleProblems()...)
	}
	warnings = append(warnings, parsed.modelProblems()...)
	if parsed.hasCode() && !s.deps.Config().Switchyard.CodeNodes {
		warnings = append(warnings, codeNodesOff)
	}
	for _, n := range parsed.Nodes {
		for _, choice := range n.models() {
			if provider, err := core.ParseProvider(choice.Model); err == nil && choice.ModelName == "" && defaultModel(core.Info(provider)) == "" {
				warnings = append(warnings, fmt.Sprintf("The node %q needs a model name for %s. Type the name in the node settings.", n.Name, core.Info(provider).Label))
				break
			}
		}
	}
	return normal, warnings, nil
}

func (s *Service) saveWorkflow(ctx context.Context, id string, raw json.RawMessage, note string) (*workflowDetail, []string, error) {
	if utf8.RuneCountInString(note) > maxNote {
		return nil, nil, bad("A version note can have %d characters at most.", maxNote)
	}
	current, err := s.workflow(id)
	if err != nil {
		return nil, nil, err
	}
	normal, warnings, err := s.checkGraph(ctx, id, raw, current.Example, false)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseGraph(normal)
	if err != nil {
		return nil, nil, err
	}
	if sameJSON(normal, current.Graph) {
		return current, warnings, nil
	}
	now := core.ISO(time.Now())
	err = s.tx(func(tx *sql.Tx) error {
		var version int64
		err := tx.QueryRow("UPDATE workflows SET current_version = current_version + 1, updated_at = ? WHERE id = ? RETURNING current_version", now, id).Scan(&version)
		if notFound(err) {
			return missing("Workflow")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO workflow_versions (workflow_id, version, graph, note, created_at) VALUES (?, ?, ?, ?, ?)",
			id, version, string(normal), strings.TrimSpace(note), now); err != nil {
			return err
		}
		if err := applySchedule(tx, id, parsed); err != nil {
			return err
		}
		return audit(tx, "", "workflow.version_saved", id, map[string]any{"version": version})
	})
	if err != nil {
		return nil, nil, err
	}
	s.workflowChanged(id, "saved")
	saved, err := s.workflow(id)
	return saved, warnings, err
}

type patchRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	App         *string `json:"app"`
}

func (s *Service) patchWorkflow(id string, request patchRequest) (*workflowDetail, error) {
	current, err := s.workflow(id)
	if err != nil {
		return nil, err
	}
	name, description, app := current.Name, current.Description, current.App
	if request.Name != nil {
		if name, err = cleanName(*request.Name); err != nil {
			return nil, err
		}
	}
	if request.Description != nil {
		if description, err = cleanDescription(*request.Description); err != nil {
			return nil, err
		}
	}
	if request.App != nil && *request.App != current.App {
		if strings.TrimSpace(*request.App) == "" {
			return nil, bad("Select an app for this workflow.")
		}
		if app, err = s.chooseApp(*request.App); err != nil {
			return nil, err
		}
	}
	err = s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE workflows SET name = ?, description = ?, app = ?, updated_at = ? WHERE id = ?",
			name, description, app, core.ISO(time.Now()), id); err != nil {
			return err
		}
		if app != current.App {
			if err := audit(tx, "", "workflow.app_changed", id, map[string]any{"app": app}); err != nil {
				return err
			}
		}
		if name == current.Name && description == current.Description {
			return nil
		}
		return audit(tx, "", "workflow.renamed", id, map[string]any{"name": name})
	})
	if err != nil {
		return nil, err
	}
	s.workflowChanged(id, "saved")
	return s.workflow(id)
}

func (s *Service) deleteWorkflow(id string) error {
	var hook string
	err := s.tx(func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRow("SELECT name FROM workflows WHERE id = ?", id).Scan(&name)
		if notFound(err) {
			return missing("Workflow")
		}
		if err != nil {
			return err
		}
		busy, err := exists(tx, "SELECT 1 FROM runs WHERE workflow_id = ? AND status IN "+activeStatuses, id)
		if err != nil {
			return err
		}
		if busy {
			return conflict("This workflow has a run in progress. Cancel the run or wait until it stops, then delete the workflow.")
		}
		type other struct{ name, graph string }
		others, err := collect(tx, func(row scanner) (other, error) {
			var o other
			return o, row.Scan(&o.name, &o.graph)
		}, `SELECT w.name, v.graph FROM workflows w JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = w.current_version
			WHERE w.id != ? AND instr(v.graph, ?) > 0 ORDER BY w.name`, id, id)
		if err != nil {
			return err
		}
		var users []string
		for _, o := range others {
			parsed, err := parseGraph([]byte(o.graph))
			if err != nil {
				return err
			}
			for _, child := range parsed.subworkflows() {
				if child == id {
					users = append(users, fmt.Sprintf("%q", o.name))
					break
				}
			}
		}
		if len(users) > 0 {
			names := strings.Join(users[:min(len(users), 3)], ", ")
			if len(users) > 3 {
				names += " and other workflows"
			}
			return conflict("A sub-workflow node in %s runs this workflow. Remove that node first, then delete the workflow.", names)
		}
		if err := tx.QueryRow("SELECT id FROM webhooks WHERE workflow_id = ?", id).Scan(&hook); err != nil && !notFound(err) {
			return err
		}
		if _, err := tx.Exec("DELETE FROM workflows WHERE id = ?", id); err != nil {
			return err
		}
		return audit(tx, "", "workflow.deleted", id, map[string]any{"name": name})
	})
	if err != nil {
		return err
	}
	if hook != "" {
		s.forgetSecret(webhookAccount(hook))
	}
	s.workflowChanged(id, "removed")
	return nil
}

func (s *Service) duplicateWorkflow(id string) (*workflowDetail, error) {
	source, err := s.workflow(id)
	if err != nil {
		return nil, err
	}
	names, err := collect(s.db, func(row scanner) (string, error) {
		var name string
		return name, row.Scan(&name)
	}, "SELECT name FROM workflows")
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, name := range names {
		taken[name] = true
	}
	var sample any
	if string(source.SampleInput) != "null" {
		sample = string(source.SampleInput)
	}
	return s.insertWorkflow(newWorkflow{
		name: copyName(source.Name, taken), description: source.Description, app: source.App, example: source.Example, sample: sample,
		graph: source.Graph, source: map[string]any{"duplicateOf": id},
	})
}

func copyName(name string, taken map[string]bool) string {
	base := name
	if open := strings.LastIndex(name, " (copy"); open >= 0 && strings.HasSuffix(name, ")") {
		middle := strings.TrimSpace(name[open+len(" (copy") : len(name)-1])
		if strings.Trim(middle, "0123456789") == "" {
			base = name[:open]
		}
	}
	for count := 1; ; count++ {
		suffix := " (copy)"
		if count > 1 {
			suffix = fmt.Sprintf(" (copy %d)", count)
		}
		if candidate := cutRunes(base, maxName-len(suffix)) + suffix; !taken[candidate] {
			return candidate
		}
	}
}

type versionRow struct {
	Version   int64  `json:"version"`
	CreatedAt string `json:"createdAt"`
	Note      string `json:"note"`
	Nodes     int64  `json:"nodes"`
}

func (s *Service) versions(id string) ([]versionRow, error) {
	if found, err := exists(s.db, "SELECT 1 FROM workflows WHERE id = ?", id); err != nil || !found {
		if err == nil {
			err = missing("Workflow")
		}
		return nil, err
	}
	return collect(s.db, func(row scanner) (versionRow, error) {
		var v versionRow
		return v, row.Scan(&v.Version, &v.CreatedAt, &v.Note, &v.Nodes)
	}, "SELECT version, created_at, note, json_array_length(graph, '$.nodes') FROM workflow_versions WHERE workflow_id = ? ORDER BY version DESC LIMIT ?", id, maxVersions)
}

func (s *Service) version(id string, version int64) (map[string]any, error) {
	var graphText, created string
	err := s.db.QueryRow("SELECT graph, created_at FROM workflow_versions WHERE workflow_id = ? AND version = ?", id, version).Scan(&graphText, &created)
	if notFound(err) {
		return nil, missing("Version")
	}
	return map[string]any{"version": version, "graph": json.RawMessage(graphText), "createdAt": created}, err
}

func applySchedule(q queryer, id string, parsed graph) error {
	n := parsed.schedule()
	if n == nil {
		_, err := q.Exec("DELETE FROM schedules WHERE workflow_id = ?", id)
		return err
	}
	var next any
	if times, err := nextTimes(n.Config.Cron, n.Config.Timezone, time.Now(), 1); err == nil {
		next = core.ISO(times[0])
	}
	_, err := q.Exec(`INSERT INTO schedules (workflow_id, cron, timezone, next_run_at) VALUES (?, ?, ?, ?) ON CONFLICT(workflow_id) DO UPDATE SET
		next_run_at = CASE WHEN cron = excluded.cron AND timezone = excluded.timezone THEN next_run_at ELSE excluded.next_run_at END,
		cron = excluded.cron, timezone = excluded.timezone`, id, n.Config.Cron, n.Config.Timezone, next)
	return err
}

type dueSchedule struct {
	id, cron, zone string
}

func (s *Service) runSchedules(now time.Time) {
	if !s.enabled() {
		return
	}
	due, err := collect(s.db, func(row scanner) (dueSchedule, error) {
		var d dueSchedule
		return d, row.Scan(&d.id, &d.cron, &d.zone)
	}, "SELECT workflow_id, cron, timezone FROM schedules WHERE next_run_at IS NOT NULL AND next_run_at <= ?", core.ISO(now))
	if err != nil {
		if s.ctx.Err() == nil {
			s.log("error", "Switchyard could not read the schedules: "+err.Error())
		}
		return
	}
	for _, d := range due {
		var next any
		if times, err := nextTimes(d.cron, d.zone, now, 1); err == nil {
			next = core.ISO(times[0])
		}
		if _, err := s.db.Exec("UPDATE schedules SET next_run_at = ? WHERE workflow_id = ?", next, d.id); err != nil {
			s.log("error", "Switchyard could not set the next time of a schedule: "+err.Error())
			continue
		}
		if err := s.startScheduled(d.id); err != nil {
			s.log("warn", "Switchyard schedule of workflow "+d.id+" did not start a run: "+err.Error())
			_ = audit(s.db, originSchedule, "schedule.failed", d.id, map[string]any{"error": err.Error()})
		}
	}
}

func (s *Service) startScheduled(id string) error {
	var text string
	if err := s.db.QueryRow(`SELECT v.graph FROM workflows w JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = w.current_version
		WHERE w.id = ?`, id).Scan(&text); err != nil {
		return err
	}
	parsed, err := parseGraph([]byte(text))
	if err != nil {
		return err
	}
	n := parsed.schedule()
	if n == nil {
		return nil
	}
	input := n.Config.Input
	if len(input) == 0 {
		input = json.RawMessage(`{"text":""}`)
	}
	_, err = s.requestRun(id, originSchedule, runRequest{Input: input})
	return err
}

func (s *Service) resetSchedules() error {
	rows, err := collect(s.db, func(row scanner) (dueSchedule, error) {
		var d dueSchedule
		return d, row.Scan(&d.id, &d.cron, &d.zone)
	}, "SELECT workflow_id, cron, timezone FROM schedules")
	if err != nil {
		return err
	}
	for _, d := range rows {
		var next any
		if times, err := nextTimes(d.cron, d.zone, time.Now(), 1); err == nil {
			next = core.ISO(times[0])
		}
		if _, err := s.db.Exec("UPDATE schedules SET next_run_at = ? WHERE workflow_id = ?", next, d.id); err != nil {
			return err
		}
	}
	return nil
}
