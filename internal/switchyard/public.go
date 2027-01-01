package switchyard

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
)

const (
	publicRoot     = "/switchyard/api"
	maxWaitSeconds = 300
	eventPage      = 500
	streamFor      = 20 * time.Second
	keepAliveEvery = 10 * time.Second
)

//go:embed assets/openapi.json
var openAPI []byte

type publicApproval struct {
	NodeID  string `json:"nodeId"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

type publicRun struct {
	ID         string           `json:"id"`
	WorkflowID string           `json:"workflowId"`
	Status     string           `json:"status"`
	Input      json.RawMessage  `json:"input"`
	Output     json.RawMessage  `json:"output"`
	Error      *string          `json:"error"`
	Tokens     int64            `json:"tokens"`
	CostUSD    float64          `json:"costUsd"`
	CreatedAt  string           `json:"createdAt"`
	StartedAt  *string          `json:"startedAt"`
	FinishedAt *string          `json:"finishedAt"`
	Approvals  []publicApproval `json:"approvals"`
}

func (s *Service) publicRoutes() http.Handler {
	mux := http.NewServeMux()
	guard := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.enabled() {
				s.writePublicError(w, fail(http.StatusServiceUnavailable, "%s", switchedOff))
				return
			}
			fn(w, r)
		}
	}
	handle := func(route string, fn func(r *http.Request) (any, error)) {
		method, path, _ := strings.Cut(route, " ")
		mux.HandleFunc(method+" "+publicRoot+path, guard(func(w http.ResponseWriter, r *http.Request) {
			if err := s.useKey(bearer(r)); err != nil {
				s.writePublicError(w, err)
				return
			}
			body, err := fn(r)
			if err != nil {
				s.writePublicError(w, err)
				return
			}
			if answer, ok := body.(reply); ok {
				httpx.JSON(w, answer.status, answer.body)
				return
			}
			httpx.JSON(w, http.StatusOK, body)
		}))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		s.writePublicError(w, fail(http.StatusNotFound, "Switchyard has no such address."))
	})
	mux.HandleFunc("GET "+publicRoot+"/v1/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		body := bytes.ReplaceAll(openAPI, []byte("__PORT__"), []byte(strconv.Itoa(s.deps.Port())))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(body)
	})
	handle("GET /v1/workflows", func(*http.Request) (any, error) {
		list, err := s.workflows()
		out := make([]map[string]any, 0, len(list))
		for _, w := range list {
			out = append(out, map[string]any{"id": w.ID, "name": w.Name, "description": w.Description, "version": w.Version, "updatedAt": w.UpdatedAt})
		}
		return map[string]any{"workflows": out}, err
	})
	handle("GET /v1/workflows/{id}/runs", s.publicRuns)
	handle("POST /v1/workflows/{id}/runs", s.publicStart)
	handle("GET /v1/runs/{id}", func(r *http.Request) (any, error) {
		seconds, _, err := number(r, "wait")
		if err != nil {
			return nil, err
		}
		return s.awaitRun(r, r.PathValue("id"), seconds)
	})
	handle("POST /v1/runs/{id}/cancel", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if err := s.cancelRun(id, originAPI); err != nil {
			return nil, err
		}
		return s.publicRun(id)
	})
	handle("POST /v1/runs/{id}/approvals", func(r *http.Request) (any, error) {
		var request approvalRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		if err := s.decide(id, originAPI, request); err != nil {
			return nil, err
		}
		return s.publicRun(id)
	})
	mux.HandleFunc("GET "+publicRoot+"/v1/runs/{id}/events", guard(func(w http.ResponseWriter, r *http.Request) {
		if err := s.useKey(bearer(r)); err != nil {
			s.writePublicError(w, err)
			return
		}
		s.serveEvents(w, r, streamFor, s.writePublicError)
	}))
	mux.HandleFunc("POST "+publicRoot+"/v1/hooks/{id}", guard(func(w http.ResponseWriter, r *http.Request) {
		body, err := httpx.Body(r, maxPublicBody)
		if err != nil {
			s.writePublicError(w, fail(http.StatusRequestEntityTooLarge, "The request body is larger than 256 KB."))
			return
		}
		run, err := s.receiveWebhook(r.PathValue("id"), body, r.Header, time.Now())
		if err != nil {
			s.writePublicError(w, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, map[string]string{"id": run})
	}))
	mux.HandleFunc("POST "+publicRoot+"/hooks/{id}", guard(func(w http.ResponseWriter, r *http.Request) {
		plain := func(err error) {
			status, message := s.explain(err)
			httpx.JSON(w, status, map[string]string{"error": message})
		}
		if err := s.useKey(bearer(r)); err != nil {
			plain(err)
			return
		}
		var request runRequest
		if err := readBody(r, maxPublicBody, &request); err != nil {
			plain(err)
			return
		}
		run, err := s.requestRun(r.PathValue("id"), originWebhook, runRequest{Input: request.Input, Seed: request.Seed})
		if err != nil {
			plain(err)
			return
		}
		detail, err := s.runDetail(run.ID)
		if err != nil {
			plain(err)
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"id": run.ID, "seed": detail.Seed})
	}))
	return mux
}

func bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		return header[7:]
	}
	return ""
}

func (s *Service) publicRun(id string) (*publicRun, error) {
	run, err := s.runDetail(id)
	if err != nil {
		return nil, err
	}
	out := publicRun{
		ID: run.ID, WorkflowID: run.WorkflowID, Status: run.Status, Input: run.Input, Output: run.Output, Error: run.Error, Tokens: run.Tokens,
		CostUSD: core.MicrosToUSD(run.CostMicros), CreatedAt: run.CreatedAt, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Approvals: []publicApproval{},
	}
	for _, approval := range run.Approvals {
		out.Approvals = append(out.Approvals, publicApproval{approval.NodeID, approval.Name, approval.Message})
	}
	return &out, nil
}

func (s *Service) publicRuns(r *http.Request) (any, error) {
	limit := 20
	if value, set, err := number(r, "limit"); err != nil {
		return nil, err
	} else if set && int(value) != 0 {
		limit = min(max(int(value), 1), 100)
	}
	id := r.PathValue("id")
	if found, err := exists(s.db, "SELECT 1 FROM workflows WHERE id = ?", id); err != nil || !found {
		if err == nil {
			err = missing("Workflow")
		}
		return nil, err
	}
	list, err := s.runs(id, "", limit)
	out := make([]map[string]any, 0, len(list))
	for _, run := range list {
		out = append(out, map[string]any{
			"id": run.ID, "status": run.Status, "tokens": run.Tokens, "costUsd": core.MicrosToUSD(run.CostMicros), "createdAt": run.CreatedAt, "finishedAt": run.FinishedAt,
		})
	}
	return map[string]any{"runs": out}, err
}

func (s *Service) publicStart(r *http.Request) (any, error) {
	var request struct {
		Input json.RawMessage `json:"input"`
		Seed  *json.Number    `json:"seed"`
		Wait  any             `json:"wait"`
	}
	if err := readBody(r, maxPublicBody, &request); err != nil {
		return nil, err
	}
	seconds := 0.0
	if request.Wait != nil {
		value, ok := request.Wait.(json.Number)
		if ok {
			var err error
			seconds, err = value.Float64()
			ok = err == nil
		}
		switch {
		case !ok:
			return nil, bad("Invalid run request: wait must be a number of seconds.")
		case seconds < 0:
			return nil, bad("Invalid run request: wait cannot be less than 0.")
		case seconds > maxWaitSeconds:
			return nil, bad("Invalid run request: wait cannot be more than %d.", maxWaitSeconds)
		}
	}
	input, err := publicInput(request.Input)
	if err != nil {
		return nil, err
	}
	run, err := s.requestRun(r.PathValue("id"), originAPI, runRequest{Input: input, Seed: request.Seed})
	if err != nil {
		return nil, err
	}
	result, err := s.awaitRun(r, run.ID, seconds)
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if result.Status == "queued" || result.Status == "running" {
		status = http.StatusAccepted
	}
	return reply{status: status, body: result}, nil
}

func publicInput(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(`{"text":""}`), nil
	}
	var value any
	if err := decode(raw, &value); err != nil {
		return nil, bad("The request body must be JSON.")
	}
	switch typed := value.(type) {
	case string:
		return json.RawMessage(encode(map[string]string{"text": typed})), nil
	case map[string]any:
		if _, ok := typed["text"].(string); !ok {
			typed["text"] = ""
		}
		return json.RawMessage(encode(typed)), nil
	}
	return nil, bad("Invalid run request: the input must be text or an object.")
}

func (s *Service) awaitRun(r *http.Request, id string, seconds float64) (*publicRun, error) {
	changed, stop := s.signal.listen(id)
	defer stop()
	deadline := time.NewTimer(time.Duration(min(max(seconds, 0), maxWaitSeconds) * float64(time.Second)))
	defer deadline.Stop()
	for {
		run, err := s.publicRun(id)
		if err != nil || seconds <= 0 || (run.Status != "queued" && run.Status != "running") {
			return run, err
		}
		select {
		case <-changed:
		case <-deadline.C:
			return s.publicRun(id)
		case <-r.Context().Done():
			return run, nil
		case <-s.ctx.Done():
			return run, nil
		}
	}
}

func wantsStream(r *http.Request) bool {
	if values, set := r.URL.Query()["stream"]; set && len(values) > 0 {
		return values[0] != "0" && values[0] != "false"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

func (s *Service) serveEvents(w http.ResponseWriter, r *http.Request, limit time.Duration, refuse func(http.ResponseWriter, error)) {
	id := r.PathValue("id")
	run, err := s.runByID(id)
	if err != nil {
		refuse(w, err)
		return
	}
	start, _, err := number(r, "after")
	if err != nil {
		refuse(w, err)
		return
	}
	after := int64(max(start, 0))
	if !wantsStream(r) {
		size := eventPage
		if value, set, err := number(r, "limit"); err != nil {
			refuse(w, err)
			return
		} else if set && int(value) != 0 {
			size = min(max(int(value), 1), eventPage)
		}
		events, err := s.events(id, after, size)
		if err != nil {
			refuse(w, err)
			return
		}
		next, bodies := after, make([]map[string]any, 0, len(events))
		for _, event := range events {
			next = event.id
			bodies = append(bodies, event.body)
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"events": bodies, "next": next, "done": finished(run.Status) && !s.running(id) && len(events) < size})
		return
	}

	if last, err := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64); err == nil && last > 0 {
		after = last
	}
	changed, stop := s.signal.listen(id)
	defer stop()
	header := w.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-cache, no-transform")
	header.Set("X-Content-Type-Options", "nosniff")
	controller := http.NewResponseController(w)
	if _, err := fmt.Fprint(w, "retry: 500\n\n"); err != nil {
		return
	}
	_ = controller.Flush()
	var deadline <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		deadline = timer.C
	}
	beat := time.NewTicker(keepAliveEvery)
	defer beat.Stop()
	for {
		events, err := s.events(id, after, eventPage)
		if err != nil {
			return
		}
		ended := false
		for _, event := range events {
			after = event.id
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.id, encode(event.body)); err != nil {
				return
			}
			ended = event.body["type"] == "run.completed" && event.body["status"] != "waiting"
		}
		if len(events) > 0 && controller.Flush() != nil {
			return
		}
		if ended {
			return
		}
		if len(events) == eventPage {
			continue
		}
		if len(events) == 0 {
			if run, err := s.runByID(id); err != nil || (finished(run.Status) && !s.running(id)) {
				return
			}
		}
		select {
		case <-changed:
		case <-beat.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil || controller.Flush() != nil {
				return
			}
		case <-deadline:
			return
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Service) running(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, active := s.active[id]
	return active
}
