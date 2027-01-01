package switchyard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	maxInputText    = 20_000
	maxComment      = 2000
	maxPreview      = 2000
	stoppedMessage  = "Spndr stopped while this run was in progress. Start the run again."
	noChaos         = `{"failureRate":0,"malformedRate":0,"latencyMs":[0,0]}`
	activeStatuses  = "('queued', 'running', 'waiting')"
	maxRunsListed   = 200
	defaultRunsList = 50
)

type runSummary struct {
	ID           string  `json:"id"`
	WorkflowID   string  `json:"workflowId"`
	WorkflowName string  `json:"workflowName"`
	Status       string  `json:"status"`
	Trigger      string  `json:"trigger"`
	Tokens       int64   `json:"tokens"`
	CostMicros   int64   `json:"costMicros"`
	CreatedAt    string  `json:"createdAt"`
	StartedAt    *string `json:"startedAt"`
	FinishedAt   *string `json:"finishedAt"`
}

type decision struct {
	NodeID    string `json:"nodeId"`
	Decision  string `json:"decision"`
	Comment   string `json:"comment"`
	CreatedAt string `json:"createdAt"`
	iteration int64
}

type waitingApproval struct {
	RunID        string  `json:"runId"`
	WorkflowID   string  `json:"workflowId"`
	WorkflowName string  `json:"workflowName"`
	NodeID       string  `json:"nodeId"`
	Name         string  `json:"name"`
	Message      string  `json:"message"`
	Since        string  `json:"since"`
	CostMicros   int64   `json:"costMicros"`
	Text         *string `json:"text"`
}

type runDetail struct {
	runSummary
	Version   int64             `json:"version"`
	Graph     json.RawMessage   `json:"graph"`
	Input     json.RawMessage   `json:"input"`
	Output    json.RawMessage   `json:"output"`
	Error     *string           `json:"error"`
	Seed      int64             `json:"seed"`
	Approvals []waitingApproval `json:"approvals"`
	Decisions []decision        `json:"decisions"`

	snapshot  *string
	waitingAt *string
	chaos     string
}

type runEvent map[string]any

const runColumns = `SELECT r.id, r.workflow_id, w.name, r.status, r.origin, r.tokens, r.cost_micros, r.created_at, r.started_at, r.finished_at
  FROM runs r JOIN workflows w ON w.id = r.workflow_id`

func scanRun(row scanner) (runSummary, error) {
	var r runSummary
	err := row.Scan(&r.ID, &r.WorkflowID, &r.WorkflowName, &r.Status, &r.Trigger, &r.Tokens, &r.CostMicros, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	return r, err
}

func finished(status string) bool {
	return status == "succeeded" || status == "failed" || status == "cancelled"
}

func (s *Service) liveCost(run *runSummary) {
	if run.Status != "running" {
		return
	}
	_, tokens, cost, err := s.deps.Store.RunTotals(run.ID)
	if err == nil {
		run.CostMicros = max(run.CostMicros, cost)
		run.Tokens = max(run.Tokens, tokens)
	}
}

func (s *Service) runs(workflowID, status string, limit int) ([]runSummary, error) {
	query, args := runColumns+" WHERE 1 = 1", []any{}
	if workflowID != "" {
		query += " AND r.workflow_id = ?"
		args = append(args, workflowID)
	}
	if status != "" {
		query += " AND r.status = ?"
		args = append(args, status)
	}
	if limit <= 0 {
		limit = defaultRunsList
	}
	out, err := collect(s.db, scanRun, query+" ORDER BY r.created_at DESC, r.rowid DESC LIMIT ?", append(args, min(limit, maxRunsListed))...)
	for index := range out {
		s.liveCost(&out[index])
	}
	return out, err
}

func (s *Service) runByID(id string) (runSummary, error) {
	run, err := scanRun(s.db.QueryRow(runColumns+" WHERE r.id = ?", id))
	if notFound(err) {
		return run, missing("Run")
	}
	if err == nil {
		s.liveCost(&run)
	}
	return run, err
}

func (s *Service) runDetail(id string) (*runDetail, error) {
	summary, err := s.runByID(id)
	if err != nil {
		return nil, err
	}
	run := runDetail{runSummary: summary, Approvals: []waitingApproval{}}
	var graphText, input string
	var output *string
	err = s.db.QueryRow(`SELECT r.version, v.graph, r.input, r.output, r.error, r.seed, r.chaos, r.snapshot, r.waiting_at FROM runs r
		JOIN workflow_versions v ON v.workflow_id = r.workflow_id AND v.version = r.version WHERE r.id = ?`, id).
		Scan(&run.Version, &graphText, &input, &output, &run.Error, &run.Seed, &run.chaos, &run.snapshot, &run.waitingAt)
	if err != nil {
		return nil, err
	}
	run.Graph, run.Input, run.Output = json.RawMessage(graphText), json.RawMessage(input), rawOrNull(output)
	run.Decisions, err = s.decisions(id)
	if err != nil {
		return nil, err
	}
	if run.Status == "waiting" {
		run.Approvals = waitingOf(&run)
	}
	return &run, nil
}

func (s *Service) decisions(runID string) ([]decision, error) {
	return collect(s.db, func(row scanner) (decision, error) {
		var d decision
		err := row.Scan(&d.NodeID, &d.Decision, &d.Comment, &d.CreatedAt, &d.iteration)
		return d, err
	}, "SELECT node_id, decision, comment, created_at, iteration FROM approvals WHERE run_id = ? ORDER BY created_at, rowid", runID)
}

type snapshot struct {
	Nodes map[string]struct {
		Status string          `json:"status"`
		Output json.RawMessage `json:"output"`
	} `json:"nodes"`
	Revisions map[string]int64 `json:"revisions"`
}

func readSnapshot(text *string) snapshot {
	var snap snapshot
	if text != nil {
		_ = json.Unmarshal([]byte(*text), &snap)
	}
	return snap
}

func waitingOf(run *runDetail) []waitingApproval {
	snap := readSnapshot(run.snapshot)
	parsed, _ := parseGraph(run.Graph)
	since := run.CreatedAt
	if run.waitingAt != nil {
		since = *run.waitingAt
	}
	out := []waitingApproval{}
	add := func(id, name, message string) {
		out = append(out, waitingApproval{
			RunID: run.ID, WorkflowID: run.WorkflowID, WorkflowName: run.WorkflowName, NodeID: id, Name: name, Message: message,
			Since: since, CostMicros: run.CostMicros, Text: textBefore(parsed, snap, id),
		})
	}
	known := map[string]bool{}
	for _, n := range parsed.Nodes {
		known[n.ID] = true
		if snap.Nodes[n.ID].Status == "waiting" {
			add(n.ID, n.Name, n.Config.Message)
		}
	}
	var rest []string
	for id, record := range snap.Nodes {
		if record.Status == "waiting" && !known[id] {
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	for _, id := range rest {
		add(id, id, "")
	}
	return out
}

func textBefore(parsed graph, snap snapshot, id string) *string {
	seen := map[string]bool{id: true}
	level := []string{id}
	for len(level) > 0 {
		var before []string
		for _, target := range level {
			for _, link := range parsed.Edges {
				if link.Target == target && !link.Loop && !seen[link.Source] {
					seen[link.Source] = true
					before = append(before, link.Source)
				}
			}
		}
		for _, source := range before {
			n := parsed.find(source)
			if n == nil || n.Type == "trigger" || n.Type == "schedule" || n.Type == "router" {
				continue
			}
			if text := outputText(snap.Nodes[source].Output); text != "" {
				cut := cutRunes(text, maxPreview)
				return &cut
			}
		}
		level = before
	}
	return nil
}

func outputText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) == nil {
		for _, key := range []string{"text", "draft", "reply", "message", "summary"} {
			if value, ok := fields[key].(string); ok && value != "" {
				return value
			}
		}
	}
	return string(raw)
}

func (s *Service) waiting() ([]waitingApproval, error) {
	ids, err := collect(s.db, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	}, "SELECT id FROM runs WHERE status = 'waiting' ORDER BY waiting_at LIMIT 100")
	if err != nil {
		return nil, err
	}
	out := []waitingApproval{}
	for _, id := range ids {
		run, err := s.runDetail(id)
		var known *problem
		if errors.As(err, &known) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, run.Approvals...)
	}
	return out, nil
}

type chaos struct {
	FailureRate   float64  `json:"failureRate"`
	MalformedRate float64  `json:"malformedRate"`
	LatencyMs     [2]int64 `json:"latencyMs"`
}

func (c chaos) valid() bool {
	return c.FailureRate >= 0 && c.FailureRate <= 0.9 && c.MalformedRate >= 0 && c.MalformedRate <= 0.9 &&
		c.LatencyMs[0] >= 0 && c.LatencyMs[1] >= 0 && c.LatencyMs[0] <= 60_000 && c.LatencyMs[1] <= 60_000
}

type runRequest struct {
	Input json.RawMessage `json:"input"`
	Seed  *json.Number    `json:"seed"`
	Chaos *chaos          `json:"chaos"`
}

func (r runRequest) input() (map[string]any, error) {
	var input map[string]any
	if len(r.Input) == 0 || decode(r.Input, &input) != nil || input == nil {
		return nil, bad("Invalid run request: the input must be an object with a text field.")
	}
	text, ok := input["text"].(string)
	if !ok {
		return nil, bad("Invalid run request: the input needs a text field.")
	}
	if utf8.RuneCountInString(text) > maxInputText {
		return nil, bad("Invalid run request: the input text can have %d characters at most.", maxInputText)
	}
	return input, nil
}

func (r runRequest) seed() (int64, error) {
	if r.Seed == nil {
		return int64(rand.Int32N(1<<31-2)) + 1, nil
	}
	seed, err := r.Seed.Int64()
	if err != nil {
		return 0, bad("Invalid run request: the seed must be a whole number.")
	}
	return seed, nil
}

type newRun struct {
	workflowID string
	input      map[string]any
	seed       int64
	chaos      *chaos
	origin     string
	delivery   *delivery
}

type delivery struct {
	webhookID string
	key       string
	duplicate bool
}

func (s *Service) requestRun(workflowID, origin string, request runRequest) (runSummary, error) {
	input, err := request.input()
	if err != nil {
		return runSummary{}, err
	}
	seed, err := request.seed()
	if err != nil {
		return runSummary{}, err
	}
	if request.Chaos != nil && !request.Chaos.valid() {
		return runSummary{}, bad("Invalid run request: the fault settings are out of range.")
	}
	return s.startRun(newRun{workflowID: workflowID, input: input, seed: seed, chaos: request.Chaos, origin: origin})
}

func (s *Service) startRun(request newRun) (runSummary, error) {
	if !s.enabled() {
		return runSummary{}, conflict("%s", switchedOff)
	}
	plan, err := s.plan(request.workflowID, 0)
	if err != nil {
		return runSummary{}, err
	}
	settings := noChaos
	if request.chaos != nil && plan.example {
		settings = encode(request.chaos)
	}
	id, now := core.NewID(), core.ISO(time.Now())
	err = s.tx(func(tx *sql.Tx) error {
		if d := request.delivery; d != nil {
			fresh, err := affected(tx.Exec("INSERT INTO webhook_deliveries (webhook_id, delivery, run_id, received_at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING",
				d.webhookID, d.key, id, now))
			if err != nil {
				return err
			}
			if !fresh {
				d.duplicate = true
				return tx.QueryRow("SELECT run_id FROM webhook_deliveries WHERE webhook_id = ? AND delivery = ?", d.webhookID, d.key).Scan(&id)
			}
		}
		if _, err := tx.Exec(`INSERT INTO runs (id, workflow_id, version, status, origin, input, seed, chaos, created_at, queued_at)
			VALUES (?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?)`,
			id, request.workflowID, plan.version, request.origin, encode(request.input), request.seed, settings, now, now); err != nil {
			return err
		}
		return audit(tx, request.origin, "run.started", id, map[string]any{"workflowId": request.workflowID, "seed": request.seed})
	})
	if err != nil {
		return runSummary{}, err
	}
	if request.delivery != nil && request.delivery.duplicate {
		return runSummary{ID: id, WorkflowID: request.workflowID}, nil
	}
	run, err := s.runByID(id)
	if err == nil {
		s.changed(run)
		s.poke()
	}
	return run, err
}

func (s *Service) changed(run runSummary) {
	s.signal.send(run.ID)
	s.publish(map[string]any{
		"type": "run.changed", "at": core.ISO(time.Now()), "runId": run.ID, "workflowId": run.WorkflowID, "workflowName": run.WorkflowName, "status": run.Status,
	})
}

func (s *Service) announce(id string) {
	if run, err := s.runByID(id); err == nil {
		s.changed(run)
	}
}

func appendEvent(q queryer, runID string, event runEvent) error {
	_, err := q.Exec(`INSERT INTO run_events (run_id, seq, body)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ? FROM run_events WHERE run_id = ?`, runID, encode(event), runID)
	return err
}

func completedEvent(status string, tokens, cost, at int64) runEvent {
	return runEvent{"type": "run.completed", "status": status, "tokens": tokens, "costMicros": cost, "costUsd": core.MicrosToUSD(cost), "t": at}
}

func (s *Service) cancelRun(id, via string) error {
	now := core.ISO(time.Now())
	running := false
	err := s.tx(func(tx *sql.Tx) error {
		var status string
		var tokens, cost int64
		err := tx.QueryRow("SELECT status, tokens, cost_micros FROM runs WHERE id = ?", id).Scan(&status, &tokens, &cost)
		if notFound(err) {
			return missing("Run")
		}
		if err != nil {
			return err
		}
		if finished(status) {
			return conflict("The run already %s.", map[string]string{"succeeded": "succeeded", "failed": "failed", "cancelled": "stopped"}[status])
		}
		running = status == "running"
		if _, err := tx.Exec("UPDATE runs SET status = 'cancelled', finished_at = ?, waiting_at = NULL WHERE id = ?", now, id); err != nil {
			return err
		}
		if !running {
			if err := appendEvent(tx, id, completedEvent("cancelled", tokens, cost, 0)); err != nil {
				return err
			}
		}
		return audit(tx, via, "run.cancelled", id, nil)
	})
	if err != nil {
		return err
	}
	if running {
		s.mu.Lock()
		cancel := s.active[id]
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	s.announce(id)
	return nil
}

func (s *Service) deleteRun(id string) error {
	return s.tx(func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRow("SELECT status FROM runs WHERE id = ?", id).Scan(&status)
		if notFound(err) {
			return missing("Run")
		}
		if err != nil {
			return err
		}
		if !finished(status) {
			return conflict("This run is in progress. Cancel the run first, then delete it.")
		}
		if _, err := tx.Exec("DELETE FROM runs WHERE id = ?", id); err != nil {
			return err
		}
		return audit(tx, "", "run.deleted", id, nil)
	})
}

type approvalRequest struct {
	NodeID   string `json:"nodeId"`
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
}

func (s *Service) decide(id, via string, request approvalRequest) error {
	if request.NodeID == "" {
		return bad("nodeId is necessary.")
	}
	if request.Decision != "approved" && request.Decision != "rejected" {
		return bad(`decision must be "approved" or "rejected".`)
	}
	if utf8.RuneCountInString(request.Comment) > maxComment {
		return bad("A comment can have %d characters at most.", maxComment)
	}
	if !s.enabled() {
		return conflict("%s", switchedOff)
	}
	now := core.ISO(time.Now())
	err := s.tx(func(tx *sql.Tx) error {
		var status string
		var text *string
		err := tx.QueryRow("SELECT status, snapshot FROM runs WHERE id = ?", id).Scan(&status, &text)
		if notFound(err) {
			return missing("Run")
		}
		if err != nil {
			return err
		}
		if status != "waiting" {
			return conflict("This run is not waiting for approval.")
		}
		snap := readSnapshot(text)
		if snap.Nodes[request.NodeID].Status != "waiting" {
			return conflict("That step is not waiting for approval.")
		}
		if _, err := tx.Exec("INSERT INTO approvals (id, run_id, node_id, iteration, decision, comment, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			core.NewID(), id, request.NodeID, snap.Revisions[request.NodeID], request.Decision, request.Comment, now); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE runs SET status = 'queued', queued_at = ?, waiting_at = NULL WHERE id = ?", now, id); err != nil {
			return err
		}
		return audit(tx, via, "approval."+request.Decision, id, map[string]any{"nodeId": request.NodeID, "comment": request.Comment})
	})
	if err != nil {
		return err
	}
	s.announce(id)
	s.poke()
	return nil
}

func (s *Service) recoverRuns() error {
	ids, err := collect(s.db, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	}, "SELECT id FROM runs WHERE status = 'running'")
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.finish(id, &engineResult{Status: "failed", Error: text(stoppedMessage)}, 0)
	}
	if len(ids) > 0 {
		s.log("warn", fmt.Sprintf("Switchyard marked %d interrupted runs as failed.", len(ids)))
	}
	return nil
}

func text(value string) *string { return &value }

func (s *Service) claim() (string, error) {
	var id string
	err := s.db.QueryRow(`UPDATE runs SET status = 'running', started_at = COALESCE(started_at, ?)
		WHERE id = (SELECT id FROM runs WHERE status = 'queued' ORDER BY queued_at, rowid LIMIT 1) RETURNING id`, core.ISO(time.Now())).Scan(&id)
	if notFound(err) {
		return "", nil
	}
	return id, err
}

func (s *Service) process(id string) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.mu.Lock()
	s.active[id] = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
	}()
	s.announce(id)
	if run, err := s.runByID(id); err == nil && run.Status == "cancelled" {
		s.finish(id, &engineResult{Status: "cancelled"}, 0)
		return
	}
	var last int64
	result, err := s.execute(ctx, id, &last)
	if err != nil {
		message := err.Error()
		var known *problem
		if !errors.As(err, &known) && !errors.Is(err, errNoResult) && !errors.Is(err, errTooMuchOutput) {
			s.log("error", "Switchyard run "+id+": "+message)
			message = "Spndr could not run this workflow. The daemon log has the cause."
		}
		result = &engineResult{Status: "failed", Error: &message}
	}
	if s.ctx.Err() != nil && result.Status == "cancelled" {
		result = &engineResult{Status: "failed", Error: text(stoppedMessage), Snapshot: result.Snapshot, Tokens: result.Tokens}
	}
	s.finish(id, result, last)
}

func (s *Service) finish(id string, result *engineResult, at int64) {
	_, usageTokens, cost, err := s.deps.Store.RunTotals(id)
	if err != nil {
		s.log("error", "Switchyard could not read the cost of a run: "+err.Error())
	}
	tokens := result.Tokens
	if tokens == 0 {
		tokens = usageTokens
	}
	now := core.ISO(time.Now())
	optional := func(raw json.RawMessage) any {
		if len(raw) == 0 || string(raw) == "null" {
			return nil
		}
		return string(raw)
	}
	if !finished(result.Status) && result.Status != "waiting" {
		result = &engineResult{Status: "failed", Error: text("The workflow engine gave a result that Spndr does not know.")}
	}
	err = s.tx(func(tx *sql.Tx) error {
		var status string
		if err := tx.QueryRow("SELECT status FROM runs WHERE id = ?", id).Scan(&status); err != nil {
			return err
		}
		if status == "cancelled" {
			if _, err := tx.Exec("UPDATE runs SET tokens = ?, cost_micros = ? WHERE id = ?", tokens, cost, id); err != nil {
				return err
			}
			return appendEvent(tx, id, completedEvent("cancelled", tokens, cost, at))
		}
		var waitingAt, finishedAt any = nil, now
		if result.Status == "waiting" {
			waitingAt, finishedAt = now, nil
		}
		if _, err := tx.Exec(`UPDATE runs SET status = ?, snapshot = COALESCE(?, snapshot), output = ?, error = ?, tokens = ?, cost_micros = ?,
			waiting_at = ?, finished_at = ? WHERE id = ?`,
			result.Status, optional(result.Snapshot), optional(result.Output), result.Error, tokens, cost, waitingAt, finishedAt, id); err != nil {
			return err
		}
		event := completedEvent(result.Status, tokens, cost, at)
		if output := optional(result.Output); output != nil {
			event["output"] = result.Output
		}
		if result.Error != nil {
			event["error"] = *result.Error
		}
		return appendEvent(tx, id, event)
	})
	if err != nil {
		s.log("error", "Switchyard could not store the result of a run: "+err.Error())
		return
	}
	s.announce(id)
	s.background(func() {
		select {
		case <-time.After(costDelay):
		case <-s.ctx.Done():
			return
		}
		_, _, late, err := s.deps.Store.RunTotals(id)
		if err != nil || late == cost {
			return
		}
		if changed, err := affected(s.db.Exec("UPDATE runs SET cost_micros = ? WHERE id = ? AND status != 'running' AND cost_micros < ?", late, id, late)); err == nil && changed {
			s.announce(id)
		}
	})
}

type plan struct {
	name      string
	version   int64
	example   bool
	app       string
	graph     json.RawMessage
	parsed    graph
	workflows map[string]json.RawMessage
	children  []graph
	appID     string
}

func (p *plan) all() graph {
	whole := graph{Nodes: slices.Clone(p.parsed.Nodes)}
	for _, child := range p.children {
		whole.Nodes = append(whole.Nodes, child.Nodes...)
	}
	return whole
}

func (s *Service) plan(workflowID string, version int64) (*plan, error) {
	p := plan{workflows: map[string]json.RawMessage{}}
	var text string
	err := s.db.QueryRow(`SELECT w.name, v.version, w.example, w.app, v.graph FROM workflows w
		JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = CASE WHEN ?2 > 0 THEN ?2 ELSE w.current_version END WHERE w.id = ?1`, workflowID, version).
		Scan(&p.name, &p.version, &p.example, &p.app, &text)
	if notFound(err) {
		return nil, missing("Workflow")
	}
	if err != nil {
		return nil, err
	}
	p.graph = json.RawMessage(text)
	if p.parsed, err = parseGraph(p.graph); err != nil {
		return nil, err
	}
	wanted := p.parsed.subworkflows()
	for range maxDepth {
		var following []string
		for _, id := range wanted {
			if _, known := p.workflows[id]; known || len(p.workflows) >= maxWorkflows {
				continue
			}
			var child string
			err := s.db.QueryRow(`SELECT v.graph FROM workflows w JOIN workflow_versions v ON v.workflow_id = w.id AND v.version = w.current_version
				WHERE w.id = ?`, id).Scan(&child)
			if notFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			parsed, err := parseGraph([]byte(child))
			if err != nil {
				return nil, err
			}
			p.workflows[id] = json.RawMessage(child)
			p.children = append(p.children, parsed)
			following = append(following, parsed.subworkflows()...)
		}
		wanted = following
	}
	whole := p.all()
	if !p.example {
		if problems := whole.exampleProblems(); len(problems) > 0 {
			return nil, bad("%s", problems[0])
		}
	}
	if problems := whole.modelProblems(); len(problems) > 0 {
		return nil, bad("%s", problems[0])
	}
	if whole.hasCode() && !s.deps.Config().Switchyard.CodeNodes {
		return nil, conflict("%s", codeNodesOff)
	}
	if len(whole.providers()) > 0 {
		app, err := s.deps.Store.AppByName(p.app)
		if err != nil {
			return nil, err
		}
		if app == nil {
			return nil, conflict("Spndr has no app with the name %q. Select an app for this workflow. Its caps and approvals apply to the model calls.", p.app)
		}
		p.appID = app.ID
	}
	return &p, nil
}

const codeNodesOff = "Code nodes are off. Turn them on in the Switchyard settings."

func (s *Service) execute(ctx context.Context, id string, last *int64) (*engineResult, error) {
	run, err := s.runDetail(id)
	if err != nil {
		return nil, err
	}
	p, err := s.plan(run.WorkflowID, run.Version)
	if err != nil {
		return nil, err
	}
	request, cleanup, err := s.engineRequest(run, p)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	store := func(events []json.RawMessage) error {
		err := s.tx(func(tx *sql.Tx) error {
			var seq int64
			if err := tx.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM run_events WHERE run_id = ?", id).Scan(&seq); err != nil {
				return err
			}
			for _, event := range events {
				var head struct {
					Type string `json:"type"`
					T    int64  `json:"t"`
				}
				if json.Unmarshal(event, &head) != nil || head.Type == "" {
					continue
				}
				*last = max(*last, head.T)
				if head.Type == "run.completed" {
					continue
				}
				seq++
				if _, err := tx.Exec("INSERT INTO run_events (run_id, seq, body) VALUES (?, ?, ?)", id, seq, string(event)); err != nil {
					return err
				}
			}
			return nil
		})
		s.signal.send(id)
		return err
	}
	return s.engine.run(ctx, request, store, s.log)
}

type engineModel struct {
	Kind         string `json:"kind"`
	BaseURL      string `json:"baseUrl"`
	Token        string `json:"token"`
	DefaultModel string `json:"defaultModel"`
}

type engineConnection struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Host   string `json:"host"`
	Param  string `json:"param"`
	Secret string `json:"secret"`
}

func (s *Service) engineRequest(run *runDetail, p *plan) (map[string]any, func(), error) {
	settings := s.deps.Config().Switchyard
	whole := p.all()

	variables, err := s.variables()
	if err != nil {
		return nil, nil, err
	}
	vars := map[string]string{}
	for _, v := range variables {
		vars[v.Name] = v.Value
	}

	used := map[string]bool{}
	prefixes := map[string]bool{}
	for _, n := range whole.Nodes {
		for _, name := range n.tools() {
			used[name] = true
			prefix, _, _ := strings.Cut(name, ".")
			prefixes[prefix] = true
		}
	}
	wanted := whole.connections()
	allTools, err := s.customTools()
	if err != nil {
		return nil, nil, err
	}
	custom := []customTool{}
	for _, tool := range allTools {
		if used[tool.Name] {
			custom = append(custom, tool)
			if tool.ConnectionID != nil {
				wanted = append(wanted, *tool.ConnectionID)
			}
		}
	}
	allServers, err := s.mcpServers()
	if err != nil {
		return nil, nil, err
	}
	servers := []map[string]any{}
	for _, server := range allServers {
		if prefixes[server.Name] {
			servers = append(servers, map[string]any{
				"id": server.ID, "name": server.Name, "url": server.URL, "connectionId": server.ConnectionID, "tools": server.stored,
			})
			if server.ConnectionID != nil {
				wanted = append(wanted, *server.ConnectionID)
			}
		}
	}
	connections := map[string]engineConnection{}
	for _, id := range wanted {
		if _, done := connections[id]; done {
			continue
		}
		open, err := s.openConnection(id)
		if err != nil {
			return nil, nil, err
		}
		if open != nil {
			connections[id] = *open
		}
	}

	decisions := []map[string]any{}
	latest := map[string]decision{}
	for _, d := range run.Decisions {
		if before, ok := latest[d.NodeID]; !ok || before.iteration < d.iteration {
			latest[d.NodeID] = d
		}
	}
	for _, d := range run.Decisions {
		if latest[d.NodeID] == d {
			decisions = append(decisions, map[string]any{"nodeId": d.NodeID, "decision": d.Decision, "comment": d.Comment, "iteration": d.iteration})
		}
	}

	models := map[string]engineModel{}
	cleanup := func() {}
	if providers := whole.providers(); len(providers) > 0 {
		token := s.deps.Tokens.Issue(p.appID, run.ID)
		cleanup = func() { s.deps.Tokens.Revoke(token) }
		for _, provider := range providers {
			models[string(provider)] = s.engineModel(provider, token)
		}
	}
	folder := filepath.Join(s.deps.Home, "code")
	return map[string]any{
		"graph": p.graph, "input": run.Input, "vars": vars, "snapshot": rawOrNull(run.snapshot), "seed": run.Seed, "example": p.example,
		"chaos": json.RawMessage(run.chaos), "approvals": decisions, "workflows": p.workflows, "models": models,
		"tools":       map[string]any{"custom": custom, "mcp": servers},
		"connections": connections,
		"net":         map[string]any{"allowPrivate": settings.PrivateHosts},
		"code":        map[string]any{"enabled": settings.CodeNodes, "workDir": filepath.Join(folder, "work"), "cacheDir": filepath.Join(folder, "cache")},
	}, cleanup, nil
}

func (s *Service) engineModel(provider core.Provider, token string) engineModel {
	info := core.Info(provider)
	base := fmt.Sprintf("http://127.0.0.1:%d/%s", s.deps.Port(), provider)
	if info.Wire == "openai" {
		base += info.SDKPath
	}
	return engineModel{Kind: info.Wire, BaseURL: base, Token: token, DefaultModel: defaultModel(info)}
}

func defaultModel(info core.ProviderInfo) string {
	if info.DefaultModel != "" {
		return info.DefaultModel
	}
	if info.ID == core.Ollama || info.ID == core.Custom {
		return ""
	}
	return info.ModelHint
}

type storedEvent struct {
	id   int64
	seq  int64
	body map[string]any
}

func (s *Service) events(runID string, after int64, limit int) ([]storedEvent, error) {
	return collect(s.db, func(row scanner) (storedEvent, error) {
		var event storedEvent
		var body string
		if err := row.Scan(&event.id, &event.seq, &body); err != nil {
			return event, err
		}
		if err := decode([]byte(body), &event.body); err != nil {
			return event, err
		}
		event.body["id"], event.body["seq"] = event.id, event.seq
		return event, nil
	}, "SELECT id, seq, body FROM run_events WHERE run_id = ? AND id > ? ORDER BY id LIMIT ?", runID, after, limit)
}
