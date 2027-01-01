package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const (
	bodyReadLimit   = time.Minute
	maxTailForUsage = 8 * 1024 * 1024
)

type Timeouts struct {
	RequestIdle time.Duration
	StreamIdle  time.Duration
	RequestHard time.Duration
	StreamHard  time.Duration
}

func (t Timeouts) withDefaults() Timeouts {
	pick := func(value, fallback time.Duration) time.Duration {
		if value > 0 {
			return value
		}
		return fallback
	}
	return Timeouts{
		RequestIdle: pick(t.RequestIdle, 2*time.Minute),
		StreamIdle:  pick(t.StreamIdle, 10*time.Minute),
		RequestHard: pick(t.RequestHard, 10*time.Minute),
		StreamHard:  pick(t.StreamHard, 30*time.Minute),
	}
}

var (
	errClientLeft   = errors.New("the client disconnected")
	errTimedOut     = errors.New("the upstream call timed out")
	errShuttingDown = errors.New("Spndr stopped before the response finished")
	bearerPrefix    = regexp.MustCompile(`(?i)^bearer\s+`)
)

var responseDrop = map[string]bool{
	"connection": true, "keep-alive": true, "te": true, "trailer": true, "transfer-encoding": true,
	"upgrade": true, "content-length": true,
}

var requestDrop = map[string]bool{
	"connection": true, "keep-alive": true, "te": true, "trailer": true, "transfer-encoding": true,
	"upgrade": true, "expect": true, "host": true, "content-length": true, "accept-encoding": true,
	"cookie": true, "origin": true, "referer": true,
	"authorization": true, "x-api-key": true, "x-goog-api-key": true,
}

var ollamaStreams = map[string]bool{"/api/chat": true, "/api/generate": true}

type proxy struct {
	store     *store.Store
	keys      keystore.Store
	pricing   func() *core.Pricing
	upstream  func(core.Provider) string
	logger    *Logger
	events    *EventHub
	approvals *ApprovalQueue
	runs      *RunTokens
	client    *http.Client
	timeouts  Timeouts
	now       func() time.Time

	mu       sync.Mutex
	inflight map[*exchange]struct{}
}

func newTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 16
	return transport
}

type exchange struct {
	proxy     *proxy
	w         http.ResponseWriter
	r         *http.Request
	control   *http.ResponseController
	route     providerRoute
	info      core.ProviderInfo
	pricing   *core.Pricing
	endpoint  core.EndpointKind
	app       *store.App
	runID     string
	requestID string
	estimate  core.Estimate
	streaming bool
	reserved  string

	ctx     context.Context
	cancel  context.CancelCauseFunc
	idle    *time.Timer
	idleFor time.Duration

	writeMu     sync.Mutex
	writing     bool
	headersSent bool
	outputBytes int64
	usage       *core.TokenUsage
}

type settled struct {
	input  int64
	output int64
	cost   int64
	source string
}

func (p *proxy) serve(w http.ResponseWriter, r *http.Request, route providerRoute) {
	x := &exchange{
		proxy:     p,
		w:         w,
		r:         r,
		control:   http.NewResponseController(w),
		route:     route,
		info:      core.Info(route.provider),
		pricing:   p.pricing(),
		requestID: core.NewID(),
	}
	w.Header().Set("X-Spndr-Request-Id", x.requestID)
	if !x.authenticate() {
		return
	}
	body, ok := x.readBody()
	if !ok {
		return
	}
	key, ok := x.check(body)
	if !ok {
		return
	}
	if !x.reserve(&body) {
		return
	}
	if !x.hold() {
		return
	}
	x.forward(body, key)
}

func appToken(header http.Header) string {
	if value := header.Get("Authorization"); bearerPrefix.MatchString(value) {
		return strings.TrimSpace(bearerPrefix.ReplaceAllString(value, ""))
	}
	for _, name := range []string{"X-Api-Key", "X-Goog-Api-Key"} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			return value
		}
	}
	return ""
}

func (x *exchange) fail(status int, kind, message string, extra ...httpx.Extra) {
	httpx.Fail(x.w, status, kind, message, extra...)
}

func (x *exchange) internal(err error) {
	x.proxy.logger.Errorf("request=%s %s", x.requestID, err)
	x.fail(http.StatusInternalServerError, "internal", "Spndr hit an internal error.")
}

func (x *exchange) authenticate() bool {
	token := appToken(x.r.Header)
	if token == "" {
		x.fail(http.StatusUnauthorized, "unauthorized",
			"Missing Spndr app token. Send Authorization: Bearer spndr_... (or x-api-key).")
		return false
	}
	var err error
	if strings.HasPrefix(token, core.RunTokenPrefix) {
		if grant, ok := x.proxy.runs.lookup(token); ok {
			x.runID = grant.runID
			x.app, err = x.proxy.store.AppByID(grant.appID)
		}
	} else {
		x.app, err = x.proxy.store.AppByToken(token)
	}
	if err != nil {
		x.internal(err)
		return false
	}
	if x.app == nil {
		x.fail(http.StatusUnauthorized, "unauthorized",
			"Unknown Spndr app token. Create one with: spndr apps add <name>")
		return false
	}
	return true
}

func (x *exchange) readBody() (preparedBody, bool) {
	_ = x.control.SetReadDeadline(time.Now().Add(bodyReadLimit))
	raw, err := httpx.Body(x.r, httpx.MaxBody)
	_ = x.control.SetReadDeadline(time.Time{})
	if errors.Is(err, httpx.ErrTooLarge) {
		x.w.Header().Set("Connection", "close")
		x.fail(http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
		return preparedBody{}, false
	}
	if err != nil {
		x.fail(http.StatusBadRequest, "bad_request", "The request body could not be read.")
		return preparedBody{}, false
	}
	return prepareBody(x.route.provider, raw, x.r.Header.Get("Content-Type"), x.route.rest), true
}

func (x *exchange) check(body preparedBody) (string, bool) {
	provider := x.route.provider
	x.endpoint = core.ClassifyEndpoint(provider, x.r.Method, x.route.rest)
	draft := core.EstimateRequest(provider, x.route.rest, body.json, len(body.raw), x.pricing)
	x.estimate = draft
	if x.endpoint == core.ReadOnly {
		x.estimate = core.Estimate{Model: draft.Model}
	}
	if x.proxy.upstream(provider) == "" {
		x.record(http.StatusNotFound, "rejected", settled{source: "none"})
		x.fail(http.StatusNotFound, "provider_not_configured",
			"The custom provider has no base URL. Set one with: spndr providers custom --url <url>",
			httpx.Extra{"provider": provider})
		return "", false
	}
	if x.endpoint == core.Unpriced {
		rule, err := x.proxy.store.ApprovalRule(x.app.ID)
		if err != nil {
			x.internal(err)
			return "", false
		}
		if rule == nil {
			x.refuseUnpriced()
			return "", false
		}
	}
	if x.info.Auth == core.AuthNone {
		return "", true
	}
	key, err := x.proxy.keys.Get(string(provider))
	if err != nil {
		x.proxy.logger.Errorf("request=%s %s", x.requestID, err)
		x.fail(http.StatusInternalServerError, "keychain", core.Redact(err.Error()))
		return "", false
	}
	if key == "" && x.info.Auth != core.AuthOptional {
		x.record(http.StatusUnauthorized, "rejected", settled{source: "none"})
		x.fail(http.StatusUnauthorized, "provider_key_missing",
			fmt.Sprintf("No %s key is stored in the OS keychain. Run: spndr keys add %s", x.info.Label, provider))
		return "", false
	}
	return key, true
}

func (x *exchange) refuseUnpriced() {
	provider, method, path := x.route.provider, x.r.Method, x.route.rest
	x.record(http.StatusForbidden, "rejected", settled{source: "none"})
	x.proxy.logger.Infof("rejected provider=%s app=%s path=%s reason=endpoint_not_priceable request=%s",
		provider, x.app.Name, path, x.requestID)
	x.rejected("endpoint_not_priceable")
	x.fail(http.StatusForbidden, "endpoint_not_priceable",
		fmt.Sprintf("Spndr does not price %s %s for %s. Priced calls are chat completions, responses, and embeddings (Ollama chat, generate, and embeddings too). This request was refused. Set an approval rule to hold paths like this for review. Read-only GETs such as /models stay allowed.",
			method, path, x.info.Label),
		httpx.Extra{"method": method, "path": path, "provider": provider})
}

func (x *exchange) rejected(reason string) {
	x.proxy.events.Publish(requestRejected{
		Type: "request.rejected", At: core.ISO(time.Now()), App: x.app.Name,
		Provider: string(x.route.provider), Reason: reason, RequestID: x.requestID,
	})
}

func (x *exchange) usageRow(httpStatus int, status string, amount settled) store.Usage {
	return store.Usage{
		AppID: x.app.ID, AppName: x.app.Name, Provider: x.route.provider, Model: x.estimate.Model,
		InputTokens: amount.input, OutputTokens: amount.output, CostMicros: amount.cost, CostSource: amount.source,
		Status: status, HTTPStatus: httpStatus, RequestID: x.requestID, RunID: x.runID,
	}
}

func (x *exchange) record(httpStatus int, status string, amount settled) {
	if err := x.proxy.store.InsertUsage(x.usageRow(httpStatus, status, amount)); err != nil {
		x.proxy.logger.Errorf("request=%s the usage row was not stored: %s", x.requestID, err)
	}
}

func (x *exchange) reserve(body *preparedBody) bool {
	provider := x.route.provider
	generation := x.endpoint == core.Priced && isGeneration(x.route.rest, body.record)
	planned := x.estimate
	var quote func(int64) store.Quote
	if x.app.Capped() && generation {
		if body.record != nil {
			quote = quoteCapped(x.pricing, provider, body.record, planned)
		} else {
			planned.OutputTokens = x.pricing.MaxOutputFor(provider, planned.Model)
			planned.CostMicros = x.pricing.Price(provider, planned.Model, planned.InputTokens, planned.OutputTokens, core.CacheTokens{})
		}
	}
	reservation, err := x.proxy.store.Reserve(x.app.ID, planned.CostMicros, x.proxy.now(), quote)
	if err != nil {
		x.internal(err)
		return false
	}
	x.estimate.OutputTokens = planned.OutputTokens
	if reservation.Quoted {
		x.estimate.OutputTokens = reservation.OutputTokens
	}
	x.estimate.CostMicros = reservation.Estimate
	if !reservation.OK {
		x.refuseCap(reservation.CapDecision)
		return false
	}
	x.reserved = reservation.ID
	if reservation.Rewrite {
		applyOutputLimit(provider, x.route.rest, body.object, body.record, reservation.OutputTokens)
		body.raw = body.object.bytes()
	}
	x.streaming = requestStreams(x.route, *body)
	return true
}

func (x *exchange) refuseCap(decision core.CapDecision) {
	x.record(http.StatusPaymentRequired, "rejected",
		settled{input: x.estimate.InputTokens, output: x.estimate.OutputTokens, source: "none"})
	x.proxy.logger.Infof("rejected provider=%s app=%s period=%s request=%s",
		x.route.provider, x.app.Name, decision.Period, x.requestID)
	x.rejected("spend_cap_exceeded")
	x.fail(http.StatusPaymentRequired, "spend_cap_exceeded",
		fmt.Sprintf("This request would exceed the %s spend cap for %s. Cap %s, already used %s (including in-flight requests), this request estimates %s.",
			decision.Period, x.app.Name, core.FormatUSD(decision.Cap), core.FormatUSD(decision.Spent), core.FormatUSD(decision.Estimate)),
		httpx.Extra{
			"app": x.app.Name, "period": decision.Period, "capUsd": core.MicrosToUSD(decision.Cap),
			"spentUsd": core.MicrosToUSD(decision.Spent), "estimateUsd": core.MicrosToUSD(decision.Estimate),
		})
}

func (x *exchange) release() {
	if err := x.proxy.store.Release(x.reserved); err != nil {
		x.proxy.logger.Errorf("request=%s the reservation was not released: %s", x.requestID, err)
	}
}

func (x *exchange) abandon() {
	x.release()
	x.record(499, "rejected", settled{source: "none"})
	panic(http.ErrAbortHandler)
}

func holdReason(endpoint core.EndpointKind, known bool, estimate int64, rule *store.ApprovalRule) string {
	switch {
	case rule == nil:
		return ""
	case endpoint == core.Unpriced:
		return "unpriced_endpoint"
	case endpoint == core.Priced && !known:
		return "unknown_model"
	case estimate > rule.AboveMicros:
		return "over_threshold"
	}
	return ""
}

func (x *exchange) hold() bool {
	p := x.proxy
	rule, err := p.store.ApprovalRule(x.app.ID)
	if err != nil {
		x.release()
		x.internal(err)
		return false
	}
	if rule == nil && x.endpoint == core.Unpriced {
		x.release()
		x.refuseUnpriced()
		return false
	}
	known := x.pricing.RateFor(x.route.provider, x.estimate.Model).Known
	reason := holdReason(x.endpoint, known, x.estimate.CostMicros, rule)
	if reason == "" {
		if x.r.Context().Err() != nil {
			x.abandon()
		}
		return true
	}
	timeout := time.Duration(rule.TimeoutMS) * time.Millisecond
	approval, err := p.store.CreateApproval(store.Approval{
		AppID: x.app.ID, AppName: x.app.Name, Provider: string(x.route.provider),
		Model: x.estimate.Model, EstimateMicros: x.estimate.CostMicros,
	}, timeout, p.now())
	if err != nil {
		x.release()
		x.internal(err)
		return false
	}
	answer := p.approvals.open(approval.ID)
	p.events.Publish(approvalRequested{
		Type: "approval.requested", At: approval.CreatedAt, ID: approval.ID, App: x.app.Name,
		Provider: string(x.route.provider), Model: x.estimate.Model, EstimateMicros: x.estimate.CostMicros,
		ExpiresAt: approval.ExpiresAt, Known: known, RunID: x.runID,
	})
	decision := p.approvals.wait(x.r.Context(), approval.ID, answer, timeout)
	status := decision
	if decision == clientGone {
		status = denied
	}
	if err := p.store.ResolveApproval(approval.ID, status); err != nil {
		p.logger.Errorf("request=%s the approval was not stored: %s", x.requestID, err)
	}
	p.events.Publish(approvalResolved{
		Type: "approval.resolved", At: core.ISO(time.Now()), ID: approval.ID, App: x.app.Name, Decision: status,
	})
	switch decision {
	case allowed:
		return true
	case clientGone:
		x.abandon()
	}
	x.release()
	x.record(http.StatusForbidden, "rejected", settled{source: "none"})
	kind := "approval_denied"
	if decision == expired {
		kind = "approval_expired"
	}
	x.fail(http.StatusForbidden, kind, denialMessage(decision == expired, reason, x.info.Label, x.estimate.Model, x.route.rest),
		httpx.Extra{"approvalId": approval.ID, "app": x.app.Name, "reason": reason})
	return false
}

func denialMessage(late bool, reason, label, model, path string) string {
	switch {
	case reason == "unpriced_endpoint" && late:
		return fmt.Sprintf("No one approved this unpriced %s call to %s before the timeout, so Spndr denied it.", label, path)
	case reason == "unpriced_endpoint":
		return fmt.Sprintf("This unpriced %s call to %s was denied.", label, path)
	case reason == "unknown_model" && late:
		return fmt.Sprintf("No one approved the unknown model %s before the timeout, so Spndr denied it. Unknown models are priced at the most expensive known rate until then.", model)
	case reason == "unknown_model":
		return fmt.Sprintf("The unknown model %s was denied.", model)
	case late:
		return fmt.Sprintf("No one approved this %s request before the timeout, so Spndr denied it.", label)
	}
	return fmt.Sprintf("This %s request was denied.", label)
}

func (x *exchange) forward(body preparedBody, key string) {
	p := x.proxy
	x.ctx, x.cancel = context.WithCancelCause(context.Background())
	defer x.cancel(nil)
	if !p.track(x) {
		x.release()
		x.record(http.StatusServiceUnavailable, "rejected", settled{source: "none"})
		x.fail(http.StatusServiceUnavailable, "shutting_down", "Spndr is shutting down.")
		return
	}
	defer p.untrack(x)
	stopWatch := context.AfterFunc(x.r.Context(), func() { x.abort(errClientLeft) })
	defer stopWatch()
	hardFor := p.timeouts.RequestHard
	x.idleFor = p.timeouts.RequestIdle
	if x.streaming {
		hardFor, x.idleFor = p.timeouts.StreamHard, p.timeouts.StreamIdle
	}
	hard := time.AfterFunc(hardFor, func() { x.abort(errTimedOut) })
	defer hard.Stop()
	x.idle = time.AfterFunc(x.idleFor, func() { x.abort(errTimedOut) })
	defer x.idle.Stop()

	request, err := x.upstreamRequest(body, key)
	if err != nil {
		x.release()
		x.internal(err)
		return
	}
	response, err := p.client.Do(request)
	if err != nil {
		x.interrupted(err)
		return
	}
	defer response.Body.Close()
	x.touch()
	x.deliver(response)
}

func (p *proxy) track(x *exchange) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight == nil {
		return false
	}
	p.inflight[x] = struct{}{}
	return true
}

func (p *proxy) untrack(x *exchange) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inflight, x)
}

func (p *proxy) abortAll() {
	p.mu.Lock()
	active := p.inflight
	p.inflight = nil
	p.mu.Unlock()
	for x := range active {
		x.abort(errShuttingDown)
	}
}

func (x *exchange) abort(cause error) {
	x.cancel(cause)
	x.writeMu.Lock()
	defer x.writeMu.Unlock()
	if x.writing {
		_ = x.control.SetWriteDeadline(time.Now())
	}
}

func (x *exchange) touch() {
	if x.ctx.Err() == nil {
		x.idle.Reset(x.idleFor)
	}
}

func (x *exchange) upstreamRequest(body preparedBody, key string) (*http.Request, error) {
	query := x.r.URL.RawQuery
	if x.route.provider == core.Gemini {
		query = withoutQueryKey(query, "key")
	}
	target := joinUpstream(x.proxy.upstream(x.route.provider), x.route.rest, query)
	var reader io.Reader
	if x.r.Method != http.MethodGet && x.r.Method != http.MethodHead {
		reader = bytes.NewReader(body.raw)
	}
	request, err := http.NewRequestWithContext(x.ctx, x.r.Method, target, reader)
	if err != nil {
		return nil, err
	}
	request.Header = upstreamHeaders(x.r.Header, x.route, key)
	return request, nil
}

func upstreamHeaders(from http.Header, route providerRoute, key string) http.Header {
	provider := route.provider
	auth := core.Info(provider).Auth
	if auth == core.AuthGoogle && strings.Contains(route.rest, "/openai/") {
		auth = core.AuthBearer
	}
	listed := connectionTargets(from)
	out := http.Header{}
	for name, values := range from {
		lower := strings.ToLower(name)
		if requestDrop[lower] || listed[lower] || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "sec-fetch-") {
			continue
		}
		out[name] = append([]string(nil), values...)
	}
	if key != "" {
		switch auth {
		case core.AuthXAPIKey:
			out.Set("X-Api-Key", key)
		case core.AuthGoogle:
			out.Set("X-Goog-Api-Key", key)
		default:
			out.Set("Authorization", "Bearer "+key)
		}
	}
	if provider == core.Anthropic && out.Get("Anthropic-Version") == "" {
		out.Set("Anthropic-Version", "2023-06-01")
	}
	if _, ok := out["User-Agent"]; !ok {
		out["User-Agent"] = []string{""}
	}
	return out
}

func connectionTargets(header http.Header) map[string]bool {
	targets := map[string]bool{}
	for _, line := range header.Values("Connection") {
		for _, name := range strings.Split(line, ",") {
			if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
				targets[name] = true
			}
		}
	}
	return targets
}

func requestStreams(route providerRoute, body preparedBody) bool {
	if body.stream {
		return true
	}
	path := core.NormalizePath(route.rest)
	if route.provider == core.Gemini {
		return strings.HasSuffix(path, ":streamGenerateContent")
	}
	return route.provider == core.Ollama && body.record != nil && body.record["stream"] != false && ollamaStreams[path]
}

func contentStreams(contentType string) bool {
	lower := strings.ToLower(contentType)
	return strings.Contains(lower, "text/event-stream") ||
		strings.Contains(lower, "application/x-ndjson") || strings.Contains(lower, "application/ndjson")
}

func (x *exchange) copyHeaders(from http.Header) {
	listed := connectionTargets(from)
	out := x.w.Header()
	for name, values := range from {
		lower := strings.ToLower(name)
		if responseDrop[lower] || listed[lower] || strings.HasPrefix(lower, "proxy-") {
			continue
		}
		if lower == "content-encoding" && strings.EqualFold(strings.TrimSpace(strings.Join(values, ",")), "identity") {
			continue
		}
		out[name] = append([]string(nil), values...)
	}
	if _, ok := out["Content-Type"]; !ok {
		out["Content-Type"] = nil
	}
}

func (x *exchange) deliver(response *http.Response) {
	if x.streaming || contentStreams(response.Header.Get("Content-Type")) {
		x.stream(response)
		return
	}
	var body bytes.Buffer
	chunk := make([]byte, 32*1024)
	for {
		read, err := response.Body.Read(chunk)
		if read > 0 {
			x.touch()
			x.outputBytes += int64(read)
			body.Write(chunk[:read])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			x.interrupted(err)
			return
		}
	}
	x.usage = usageFromBody(body.Bytes())
	x.finish(response.StatusCode)
	x.copyHeaders(response.Header)
	if x.r.Method == http.MethodHead {
		if length := response.Header.Get("Content-Length"); length != "" {
			x.w.Header().Set("Content-Length", length)
		}
	} else if bodyAllowed(response.StatusCode) {
		x.w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	}
	x.w.WriteHeader(response.StatusCode)
	if body.Len() > 0 && bodyAllowed(response.StatusCode) {
		_, _ = x.w.Write(body.Bytes())
	}
}

func bodyAllowed(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

func (x *exchange) stream(response *http.Response) {
	x.copyHeaders(response.Header)
	x.w.WriteHeader(response.StatusCode)
	x.headersSent = true
	if err := x.control.Flush(); err != nil {
		x.abort(errClientLeft)
	}
	var accumulator core.UsageAccumulator
	var tail []byte
	wholeJSON := x.route.provider == core.Gemini && !contentStreams(response.Header.Get("Content-Type"))
	collect := func() {
		x.usage = accumulator.Finish()
		if x.usage == nil && wholeJSON {
			x.usage = usageFromBody(tail)
		}
	}
	chunk := make([]byte, 32*1024)
	for {
		read, err := response.Body.Read(chunk)
		if read > 0 {
			x.touch()
			x.outputBytes += int64(read)
			accumulator.Push(chunk[:read])
			if wholeJSON && len(tail)+read <= maxTailForUsage {
				tail = append(tail, chunk[:read]...)
			}
			if writeErr := x.write(chunk[:read]); writeErr != nil {
				x.cancel(errClientLeft)
				collect()
				x.interrupted(writeErr)
				return
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			collect()
			x.interrupted(err)
			return
		}
	}
	collect()
	x.finish(response.StatusCode)
}

func (x *exchange) write(chunk []byte) error {
	x.writeMu.Lock()
	if x.ctx.Err() != nil {
		x.writeMu.Unlock()
		return context.Cause(x.ctx)
	}
	x.writing = true
	x.writeMu.Unlock()
	x.idle.Stop()
	_, err := x.w.Write(chunk)
	if err == nil {
		err = x.control.Flush()
	}
	x.writeMu.Lock()
	x.writing = false
	x.writeMu.Unlock()
	x.touch()
	return err
}

func (x *exchange) finish(httpStatus int) {
	status := "ok"
	if httpStatus >= 400 {
		status = "error"
	}
	amount := settled{source: "none"}
	switch {
	case x.endpoint == core.ReadOnly:
	case x.usage != nil:
		amount = x.observed()
	case httpStatus < 400:
		amount = settled{input: x.estimate.InputTokens, output: x.estimate.OutputTokens, cost: x.estimate.CostMicros, source: "estimate"}
	}
	x.settle(httpStatus, status, amount)
	x.proxy.logger.Infof("proxy provider=%s app=%s model=%s status=%d costMicros=%d request=%s",
		x.route.provider, x.app.Name, x.estimate.Model, httpStatus, amount.cost, x.requestID)
}

func (x *exchange) settle(httpStatus int, status string, amount settled) {
	if err := x.proxy.store.Settle(x.reserved, x.usageRow(httpStatus, status, amount)); err != nil {
		x.proxy.logger.Errorf("request=%s the usage row was not stored: %s", x.requestID, err)
	}
	x.proxy.events.Publish(usageRecorded{
		Type: "usage.recorded", At: core.ISO(time.Now()), App: x.app.Name, Provider: string(x.route.provider),
		Model: x.estimate.Model, InputTokens: amount.input, OutputTokens: amount.output, CostMicros: amount.cost,
		Status: status, HTTPStatus: httpStatus, RequestID: x.requestID,
		Known: x.pricing.RateFor(x.route.provider, x.estimate.Model).Known, RunID: x.runID,
	})
}

func (x *exchange) observed() settled {
	cost := x.pricing.Price(x.route.provider, x.estimate.Model, x.usage.Input, x.usage.Output,
		core.CacheTokens{Creation: x.usage.CacheCreation, Read: x.usage.CacheRead})
	if x.route.provider == core.OpenRouter && x.usage.CostUSD != nil {
		if micros, err := core.USDToMicros(*x.usage.CostUSD); err == nil && micros >= 0 {
			cost = micros
		}
	}
	return settled{input: x.usage.Input, output: x.usage.Output, cost: cost, source: "usage"}
}

func (x *exchange) interrupted(err error) {
	cause := context.Cause(x.ctx)
	if cause == nil && x.r.Context().Err() != nil {
		cause = errClientLeft
	}
	httpStatus, kind := http.StatusBadGateway, "upstream_unreachable"
	var text string
	switch {
	case errors.Is(cause, errClientLeft):
		httpStatus = 499
		text = fmt.Sprintf("Client abort (499) before the %s response finished.", x.info.Label)
	case errors.Is(cause, errTimedOut):
		httpStatus, kind = http.StatusGatewayTimeout, "upstream_timeout"
		text = fmt.Sprintf("The %s request timed out.", x.info.Label)
	case cause != nil:
		text = cause.Error()
	default:
		var wrapped *url.Error
		if errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		text = fmt.Sprintf("Spndr could not reach %s: %s", x.info.Label, err)
	}
	text = core.Redact(text)
	amount := settled{source: "none"}
	if x.endpoint != core.ReadOnly {
		amount = x.partial()
	}
	x.settle(httpStatus, "error", amount)
	level := "error"
	if httpStatus == 499 {
		level = "info"
	}
	x.proxy.logger.Log(level, fmt.Sprintf("proxy provider=%s app=%s model=%s status=%d costMicros=%d request=%s %s",
		x.route.provider, x.app.Name, x.estimate.Model, httpStatus, amount.cost, x.requestID, text))
	if httpStatus == 499 {
		panic(http.ErrAbortHandler)
	}
	if !x.headersSent {
		x.fail(httpStatus, kind, text, httpx.Extra{"provider": x.route.provider})
	}
}

func (x *exchange) partial() settled {
	if x.usage.Seen() {
		return x.observed()
	}
	output := max(x.estimate.OutputTokens, (x.outputBytes+3)/4)
	priced := x.pricing.Price(x.route.provider, x.estimate.Model, x.estimate.InputTokens, output, core.CacheTokens{})
	return settled{input: x.estimate.InputTokens, output: output, cost: max(x.estimate.CostMicros, priced), source: "estimate"}
}

func usageFromBody(raw []byte) *core.TokenUsage {
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return nil
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return core.ExtractUsage(value)
}
