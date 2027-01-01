package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/httpx"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const (
	apiPrefix        = "/api/v1"
	switchyardPrefix = apiPrefix + "/switchyard"
	pingEvery        = 15 * time.Second
	eventWriteLimit  = 30 * time.Second
)

type health struct {
	OK             bool   `json:"ok"`
	Service        string `json:"service"`
	Version        string `json:"version"`
	APIVersion     int    `json:"apiVersion,omitempty"`
	PricingVersion int    `json:"pricingVersion"`
	UptimeSeconds  int64  `json:"uptimeSeconds"`
	PID            int    `json:"pid"`
	Nonce          string `json:"nonce"`
}

type status struct {
	health
	Port       int              `json:"port"`
	Host       string           `json:"host"`
	Switchyard switchyardStatus `json:"switchyard"`
}

type switchyardStatus struct {
	Enabled bool `json:"enabled"`
}

type appView struct {
	Name       string   `json:"name"`
	TokenHint  string   `json:"tokenHint"`
	DailyUSD   *float64 `json:"dailyUsd"`
	MonthlyUSD *float64 `json:"monthlyUsd"`
	CreatedAt  string   `json:"createdAt"`
}

type capsView struct {
	OK         bool     `json:"ok"`
	App        string   `json:"app"`
	DailyUSD   *float64 `json:"dailyUsd"`
	MonthlyUSD *float64 `json:"monthlyUsd"`
}

type UsageView struct {
	ID           string  `json:"id"`
	CreatedAt    string  `json:"createdAt"`
	App          string  `json:"app"`
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostMicros   int64   `json:"costMicros"`
	CostUSD      float64 `json:"costUsd"`
	CostSource   string  `json:"costSource"`
	Status       string  `json:"status"`
	HTTPStatus   int     `json:"httpStatus"`
	RequestID    string  `json:"requestId"`
	Known        bool    `json:"known"`
	RunID        string  `json:"runId"`
}

type approvalView struct {
	ID          string  `json:"id"`
	App         string  `json:"app"`
	Provider    string  `json:"provider"`
	Model       string  `json:"model"`
	EstimateUSD float64 `json:"estimateUsd"`
	Status      string  `json:"status"`
	CreatedAt   string  `json:"createdAt"`
	ExpiresAt   string  `json:"expiresAt"`
	Known       bool    `json:"known"`
}

type ruleView struct {
	AboveUSD  float64 `json:"aboveUsd"`
	TimeoutMS int64   `json:"timeoutMs"`
}

type optionalUSD struct {
	present bool
	value   *float64
}

func (o *optionalUSD) UnmarshalJSON(raw []byte) error {
	o.present = true
	if string(raw) == "null" {
		return nil
	}
	var value float64
	if json.Unmarshal(raw, &value) != nil {
		return core.Errorf("bad_request", "A dollar amount must be a number or null.")
	}
	if math.IsNaN(value) || value < 0 || value > 1_000_000 {
		return core.Errorf("bad_request", "A dollar amount must be between 0 and 1000000.")
	}
	o.value = &value
	return nil
}

func usd(micros *int64) *float64 {
	if micros == nil {
		return nil
	}
	value := core.MicrosToUSD(*micros)
	return &value
}

type apiCall struct {
	d       *Daemon
	w       http.ResponseWriter
	r       *http.Request
	path    string
	parts   []string
	query   url.Values
	browser bool
}

func (d *Daemon) serveAPI(w http.ResponseWriter, r *http.Request, path string) {
	path = strings.TrimPrefix(path, apiPrefix)
	if path == "" {
		path = "/"
	}
	if !allowedAPIRequest(r, d.port) {
		httpx.Fail(w, http.StatusForbidden, "forbidden_origin", "Spndr only accepts this API from its own loopback origin.")
		return
	}
	call := &apiCall{d: d, w: w, r: r, path: path, query: r.URL.Query()}
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		decoded, err := url.PathUnescape(part)
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "bad_request", "The path is not valid.")
			return
		}
		call.parts = append(call.parts, decoded)
	}
	if err := call.route(); err != nil {
		call.failWith(err)
	}
}

func (c *apiCall) failWith(err error) {
	var coded *core.Error
	switch {
	case errors.Is(err, httpx.ErrTooLarge):
		httpx.Fail(c.w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
	case errors.As(err, &coded):
		code, kind := http.StatusBadRequest, coded.Code
		switch coded.Code {
		case "app_exists":
			code = http.StatusConflict
		case "unknown_app":
			code = http.StatusNotFound
		case "app_name":
			kind = "bad_request"
		}
		httpx.Fail(c.w, code, kind, core.Redact(coded.Message))
	default:
		c.d.logger.Errorf("%s", err)
		httpx.Fail(c.w, http.StatusInternalServerError, "internal", "Spndr hit an internal error.")
	}
}

func (c *apiCall) reply(status int, body any) error {
	httpx.JSON(c.w, status, body)
	return nil
}

func (c *apiCall) is(method, pattern string) bool {
	if c.r.Method != method {
		return false
	}
	wanted := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(wanted) != len(c.parts) || (strings.HasSuffix(c.path, "/") && c.path != "/") {
		return false
	}
	for i, part := range wanted {
		if part == "*" {
			if c.parts[i] == "" {
				return false
			}
			continue
		}
		if part != c.parts[i] {
			return false
		}
	}
	return true
}

func (c *apiCall) authenticate() (bool, *Session) {
	if values, ok := c.r.Header["Authorization"]; ok {
		kind, token, _ := strings.Cut(strings.TrimSpace(values[0]), " ")
		token = strings.TrimSpace(token)
		valid := len(values) == 1 && strings.EqualFold(kind, "Bearer") && !strings.ContainsAny(token, " \t")
		return valid && token != "" && bearerMatchesAdmin(token, c.d.adminToken), nil
	}
	session := readSession(c.d.home, c.r, time.Now())
	return session != nil, session
}

func (c *apiCall) csrfSatisfied(session *Session) bool {
	values := c.r.Header.Values("X-Csrf-Token")
	if len(values) > 1 {
		return false
	}
	header := ""
	if len(values) == 1 {
		header = values[0]
	}
	if header == "" && (c.r.Method == http.MethodGet || c.r.Method == http.MethodHead) {
		if c.path == "/session" || c.path == "/events" || c.runEvents() {
			return true
		}
	}
	return session.csrfMatches(header)
}

func (c *apiCall) runEvents() bool {
	return len(c.parts) == 4 && c.parts[0] == "switchyard" && c.parts[1] == "runs" && c.parts[3] == "events"
}

func (c *apiCall) route() error {
	d := c.d
	if c.is("POST", "/session/pair") {
		return c.pair()
	}
	ok, session := c.authenticate()
	if !ok {
		httpx.Fail(c.w, http.StatusUnauthorized, "unauthorized",
			"This API needs the local admin token or a paired dashboard session.")
		return nil
	}
	c.browser = session != nil
	if session != nil && !c.csrfSatisfied(session) {
		httpx.Fail(c.w, http.StatusForbidden, "csrf", "Missing or wrong CSRF token.")
		return nil
	}
	if c.parts[0] == "switchyard" {
		if d.switchyard == nil {
			httpx.Fail(c.w, http.StatusServiceUnavailable, "switchyard_unavailable", d.switchyardProblem)
			return nil
		}
		d.switchyard.Control().ServeHTTP(c.w, c.r)
		return nil
	}
	switch {
	case c.is("GET", "/session"):
		if session == nil {
			return c.reply(200, struct {
				OK            bool   `json:"ok"`
				Authenticated string `json:"authenticated"`
			}{true, "admin"})
		}
		return c.reply(200, struct {
			OK   bool   `json:"ok"`
			CSRF string `json:"csrfToken"`
		}{true, session.CSRF})
	case c.is("POST", "/session/pairing"):
		code, err := CreatePairingCode(d.home, time.Now())
		if err != nil {
			return err
		}
		return c.reply(200, struct {
			OK   bool   `json:"ok"`
			Code string `json:"code"`
		}{true, code})
	case c.is("GET", "/health"):
		return c.reply(200, d.health(true))
	case c.is("GET", "/status"):
		return c.reply(200, status{
			health: d.health(true), Port: d.port, Host: core.DefaultHost,
			Switchyard: switchyardStatus{Enabled: d.config().Switchyard.Enabled},
		})
	case c.is("GET", "/pricing"):
		pricing := d.pricing()
		return c.reply(200, struct {
			OK      bool   `json:"ok"`
			Version int    `json:"version"`
			Updated string `json:"updated"`
			Source  string `json:"source"`
		}{true, pricing.Version, pricing.Updated, pricing.Source})
	case c.is("GET", "/events"):
		c.streamEvents()
		return nil
	case c.is("GET", "/keys"):
		return c.listKeys()
	case c.is("POST", "/keys/*"), c.is("DELETE", "/keys/*"):
		return c.writeKey(c.parts[1])
	case c.is("GET", "/providers/custom"):
		return c.reply(200, customReply{true, d.config().Custom})
	case c.is("PUT", "/providers/custom"), c.is("DELETE", "/providers/custom"):
		return c.writeCustom()
	case c.is("GET", "/apps"):
		apps, err := d.store.Apps()
		if err != nil {
			return err
		}
		views := make([]appView, len(apps))
		for i, app := range apps {
			views[i] = appView{app.Name, "spndr_····" + app.TokenHint, usd(app.DailyMicros), usd(app.MonthlyMicros), app.CreatedAt}
		}
		return c.reply(200, struct {
			OK   bool      `json:"ok"`
			Apps []appView `json:"apps"`
		}{true, views})
	case c.is("POST", "/apps"):
		return c.createApp()
	case c.is("DELETE", "/apps/*"):
		return c.removeApp(c.parts[1])
	case c.is("GET", "/apps/*/caps"):
		return c.replyCaps(c.parts[1])
	case c.is("PUT", "/apps/*/caps"):
		return c.writeCaps(c.parts[1])
	case c.is("GET", "/apps/*/approval"):
		return c.replyRule(c.parts[1])
	case c.is("PUT", "/apps/*/approval"):
		return c.writeRule(c.parts[1])
	case c.is("GET", "/log"):
		return c.log()
	case c.is("GET", "/usage"):
		return c.usage()
	case c.is("GET", "/approvals"):
		return c.listApprovals()
	case c.is("POST", "/approvals/*"):
		return c.decide(c.parts[1])
	}
	httpx.Fail(c.w, http.StatusNotFound, "not_found", fmt.Sprintf("No API route %s %s.", c.r.Method, c.path))
	return nil
}

func (c *apiCall) pair() error {
	var body struct {
		Code string `json:"code"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	code := strings.TrimSpace(body.Code)
	if length := utf8.RuneCountInString(code); length < 4 || length > 32 {
		return core.Errorf("bad_request", "A pairing code has between 4 and 32 characters.")
	}
	result, err := pair(c.d.home, code, time.Now())
	if err != nil {
		return err
	}
	if result.reason == "locked" {
		httpx.Fail(c.w, http.StatusTooManyRequests, "pairing_backoff",
			"Too many pairing attempts. Wait a moment, then try again.",
			httpx.Extra{"retryAfterMs": result.retryAfter.Milliseconds()})
		return nil
	}
	if !result.ok {
		httpx.Fail(c.w, http.StatusUnauthorized, "pairing_failed", "That pairing code is not valid.")
		return nil
	}
	c.w.Header().Set("Set-Cookie", sessionCookieHeader(result.session.ID))
	return c.reply(200, struct {
		OK   bool   `json:"ok"`
		CSRF string `json:"csrfToken"`
	}{true, result.session.CSRF})
}

func (c *apiCall) listKeys() error {
	keys, err := keystore.List(c.d.keys, c.d.config().Custom != nil)
	if err != nil {
		return err
	}
	if !c.browser {
		return c.reply(200, struct {
			OK   bool                 `json:"ok"`
			Keys []keystore.KeyStatus `json:"keys"`
		}{true, keys})
	}
	type safe struct {
		Provider   core.Provider `json:"provider"`
		Required   bool          `json:"required"`
		Set        bool          `json:"set"`
		Label      string        `json:"label"`
		Configured bool          `json:"configured"`
	}
	views := make([]safe, len(keys))
	for i, key := range keys {
		views[i] = safe{key.Provider, key.Required, key.Set, key.Label, key.Configured}
	}
	return c.reply(200, struct {
		OK   bool   `json:"ok"`
		Keys []safe `json:"keys"`
	}{true, views})
}

func (c *apiCall) writeKey(name string) error {
	provider, err := core.ParseProvider(name)
	if err != nil {
		return err
	}
	changed := keyChanged{Type: "key.changed", At: core.ISO(time.Now()), Provider: string(provider)}
	if c.r.Method == http.MethodDelete {
		removed, err := c.d.keys.Delete(string(provider))
		if err != nil {
			return err
		}
		changed.Action = "removed"
		c.d.events.Publish(changed)
		return c.reply(200, struct {
			OK       bool          `json:"ok"`
			Provider core.Provider `json:"provider"`
			Removed  bool          `json:"removed"`
		}{true, provider, removed})
	}
	if info := core.Info(provider); info.Auth == core.AuthNone {
		return core.Errorf("invalid_key", "%s does not use a provider key.", info.Label)
	}
	var body struct {
		Key *string `json:"key"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	if body.Key == nil {
		return core.Errorf("bad_request", "The key is required.")
	}
	secret, err := keystore.ValidateProviderKey(*body.Key)
	if err != nil {
		return err
	}
	if err := c.d.keys.Set(string(provider), secret); err != nil {
		return err
	}
	changed.Action = "set"
	c.d.events.Publish(changed)
	return c.reply(200, struct {
		OK       bool          `json:"ok"`
		Provider core.Provider `json:"provider"`
		Backend  string        `json:"backend"`
	}{true, provider, c.d.keys.Backend()})
}

type customReply struct {
	OK     bool                 `json:"ok"`
	Custom *core.CustomProvider `json:"custom"`
}

func (c *apiCall) writeCustom() error {
	var custom *core.CustomProvider
	action := "removed"
	if c.r.Method == http.MethodPut {
		var body struct {
			BaseURL string   `json:"baseUrl"`
			Input   *float64 `json:"inputPerMillion"`
			Output  *float64 `json:"outputPerMillion"`
		}
		if err := httpx.Decode(c.r, &body); err != nil {
			return err
		}
		if body.Input == nil || body.Output == nil {
			return core.Errorf("bad_request", "Set the input price and the output price per million tokens.")
		}
		custom = &core.CustomProvider{BaseURL: strings.TrimSpace(body.BaseURL), InputPerMillion: *body.Input, OutputPerMillion: *body.Output}
		if err := custom.Validate(); err != nil {
			return err
		}
		action = "set"
	}
	if err := c.d.saveConfig(func(config *core.Config) { config.Custom = custom }); err != nil {
		return err
	}
	c.d.events.Publish(keyChanged{Type: "provider.changed", At: core.ISO(time.Now()), Provider: string(core.Custom), Action: action})
	return c.reply(200, customReply{true, custom})
}

func (c *apiCall) createApp() error {
	var body struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	app, token, err := c.d.store.CreateApp(body.Name, time.Now())
	if err != nil {
		return err
	}
	c.d.events.Publish(appChanged{Type: "app.changed", At: core.ISO(time.Now()), App: app.Name, Action: "created"})
	return c.reply(201, struct {
		OK       bool       `json:"ok"`
		App      string     `json:"app"`
		Token    string     `json:"token"`
		BaseURLs orderedMap `json:"baseUrls"`
	}{true, app.Name, token, baseURLs(c.d.port)})
}

type orderedMap []field

func (m orderedMap) MarshalJSON() ([]byte, error) {
	out := object{positions: map[string]int{}}
	for _, item := range m {
		out.set(item.name, item.value)
	}
	return out.bytes(), nil
}

func baseURLs(port int) orderedMap {
	urls := core.ProxyBaseURLs(port)
	out := make(orderedMap, 0, len(urls))
	for _, info := range core.Providers {
		out = append(out, field{name: string(info.ID), value: quote(urls[string(info.ID)])})
	}
	return out
}

func unknownApp(name string) error {
	return core.Errorf("unknown_app", "No app named %q.", name)
}

func (c *apiCall) removeApp(name string) error {
	removed, err := c.d.store.RemoveApp(name)
	if err != nil {
		return err
	}
	if !removed {
		return unknownApp(name)
	}
	c.d.events.Publish(appChanged{Type: "app.changed", At: core.ISO(time.Now()), App: name, Action: "removed"})
	return c.reply(200, struct {
		OK      bool   `json:"ok"`
		App     string `json:"app"`
		Removed bool   `json:"removed"`
	}{true, name, true})
}

func (c *apiCall) replyCaps(name string) error {
	app, err := c.d.store.AppByName(name)
	if err != nil {
		return err
	}
	if app == nil {
		return unknownApp(name)
	}
	return c.reply(200, capsView{true, app.Name, usd(app.DailyMicros), usd(app.MonthlyMicros)})
}

func (c *apiCall) writeCaps(name string) error {
	var body struct {
		Daily   optionalUSD `json:"dailyUsd"`
		Monthly optionalUSD `json:"monthlyUsd"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	for _, change := range []struct {
		period core.CapPeriod
		amount optionalUSD
	}{{core.Daily, body.Daily}, {core.Monthly, body.Monthly}} {
		if !change.amount.present {
			continue
		}
		var err error
		if change.amount.value == nil {
			err = c.d.store.ClearCap(name, change.period)
		} else {
			err = c.d.store.SetCap(name, change.period, *change.amount.value, time.Now())
		}
		if err != nil {
			return err
		}
	}
	app, err := c.d.store.AppByName(name)
	if err != nil {
		return err
	}
	if app == nil {
		return unknownApp(name)
	}
	c.d.events.Publish(appChanged{Type: "cap.changed", At: core.ISO(time.Now()), App: name})
	return c.reply(200, capsView{true, app.Name, usd(app.DailyMicros), usd(app.MonthlyMicros)})
}

func (c *apiCall) replyRule(name string) error {
	rule, err := c.d.store.ApprovalRuleByName(name)
	if err != nil {
		return err
	}
	var view *ruleView
	if rule != nil {
		view = &ruleView{core.MicrosToUSD(rule.AboveMicros), rule.TimeoutMS}
	}
	return c.reply(200, struct {
		OK   bool      `json:"ok"`
		App  string    `json:"app"`
		Rule *ruleView `json:"rule"`
	}{true, name, view})
}

func (c *apiCall) writeRule(name string) error {
	var body struct {
		Above   optionalUSD `json:"aboveUsd"`
		Timeout *int64      `json:"timeoutSeconds"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	if !body.Above.present {
		return core.Errorf("bad_request", "aboveUsd is required. Use null to clear the rule.")
	}
	seconds := int64(120)
	if body.Timeout != nil {
		seconds = *body.Timeout
	}
	if seconds < 1 || seconds > 86_400 {
		return core.Errorf("bad_request", "timeoutSeconds must be between 1 and 86400.")
	}
	var err error
	if body.Above.value == nil {
		err = c.d.store.ClearApprovalRule(name)
	} else {
		err = c.d.store.SetApprovalRule(name, *body.Above.value, seconds*1000)
	}
	if err != nil {
		return err
	}
	return c.replyRule(name)
}

func (c *apiCall) filter() (store.UsageFilter, error) {
	limit := 50
	if tail, err := strconv.Atoi(c.query.Get("tail")); err == nil && tail > 0 {
		limit = min(tail, 1000)
	}
	filter := store.UsageFilter{
		App: c.query.Get("app"), Provider: c.query.Get("provider"), Model: c.query.Get("model"),
		Status: c.query.Get("status"), Since: c.query.Get("since"), Until: c.query.Get("until"),
		RunID: c.query.Get("run"), Limit: limit,
	}
	if filter.Provider != "" {
		if _, err := core.ParseProvider(filter.Provider); err != nil {
			return filter, err
		}
	}
	switch filter.Status {
	case "", "ok", "error", "rejected":
		return filter, nil
	}
	return filter, core.Errorf("bad_request", "status must be ok, error, or rejected.")
}

func (c *apiCall) log() error {
	filter, err := c.filter()
	if err != nil {
		return err
	}
	var rows []store.Usage
	if after := c.query.Get("after"); c.query.Get("order") == "asc" && after != "" {
		rows, err = c.d.store.UsageAfter(filter, after, c.query.Get("afterId"))
	} else if rows, err = c.d.store.Usage(filter); err == nil {
		for left, right := 0, len(rows)-1; left < right; left, right = left+1, right-1 {
			rows[left], rows[right] = rows[right], rows[left]
		}
	}
	if err != nil {
		return err
	}
	pricing := c.d.pricing()
	entries := make([]UsageView, len(rows))
	for i, row := range rows {
		entries[i] = UsageView{
			ID: row.ID, CreatedAt: row.CreatedAt, App: row.AppName, Provider: string(row.Provider), Model: row.Model,
			InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CostMicros: row.CostMicros,
			CostUSD: core.MicrosToUSD(row.CostMicros), CostSource: row.CostSource, Status: row.Status,
			HTTPStatus: row.HTTPStatus, RequestID: row.RequestID,
			Known: pricing.Known(string(row.Provider), row.Model), RunID: row.RunID,
		}
	}
	return c.reply(200, struct {
		OK      bool        `json:"ok"`
		Entries []UsageView `json:"entries"`
	}{true, entries})
}

func (c *apiCall) usage() error {
	by := c.query.Get("by")
	if by == "" {
		by = "app"
	}
	filter, err := c.filter()
	if err != nil {
		return err
	}
	groups, err := c.d.store.Summarize(by, filter)
	if err != nil {
		return err
	}
	return c.reply(200, struct {
		OK     bool               `json:"ok"`
		By     string             `json:"by"`
		Groups []store.UsageGroup `json:"groups"`
	}{true, by, groups})
}

func (c *apiCall) listApprovals() error {
	wanted := c.query.Get("status")
	switch wanted {
	case "pending", allowed, denied, expired:
	default:
		wanted = ""
	}
	rows, err := c.d.store.Approvals(wanted)
	if err != nil {
		return err
	}
	pricing := c.d.pricing()
	views := make([]approvalView, len(rows))
	for i, row := range rows {
		views[i] = approvalView{
			ID: row.ID, App: row.AppName, Provider: row.Provider, Model: row.Model,
			EstimateUSD: core.MicrosToUSD(row.EstimateMicros), Status: row.Status, CreatedAt: row.CreatedAt,
			ExpiresAt: row.ExpiresAt, Known: pricing.Known(row.Provider, row.Model),
		}
	}
	return c.reply(200, struct {
		OK        bool           `json:"ok"`
		Approvals []approvalView `json:"approvals"`
	}{true, views})
}

func (c *apiCall) decide(id string) error {
	var body struct {
		Decision string `json:"decision"`
	}
	if err := httpx.Decode(c.r, &body); err != nil {
		return err
	}
	decision, ok := map[string]string{"allow": allowed, "deny": denied}[body.Decision]
	if !ok {
		return core.Errorf("bad_request", "The decision is allow or deny.")
	}
	if !c.d.approvals.Decide(id, decision) {
		httpx.Fail(c.w, http.StatusNotFound, "approval_missing", "That request is not waiting. It may have timed out.")
		return nil
	}
	return c.reply(200, struct {
		OK       bool   `json:"ok"`
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}{true, id, decision})
}

func (c *apiCall) streamEvents() {
	sub := c.d.events.subscribe()
	defer c.d.events.unsubscribe(sub)
	header := c.w.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Accel-Buffering", "no")
	c.w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(c.w)
	send := func(text string) bool {
		_ = control.SetWriteDeadline(time.Now().Add(eventWriteLimit))
		if _, err := c.w.Write([]byte(text)); err != nil {
			return false
		}
		return control.Flush() == nil
	}
	if !send(fmt.Sprintf("event: hello\ndata: {\"service\":\"spndr\",\"version\":%q}\n\n", core.Version)) {
		return
	}
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-c.r.Context().Done():
			return
		case <-ping.C:
			if !send(": ping\n\n") {
				return
			}
		case event, open := <-sub.messages:
			if !open || !send(fmt.Sprintf("event: %s\ndata: %s\n\n", event.kind, event.data)) {
				return
			}
		}
	}
}

func (d *Daemon) health(api bool) health {
	body := health{
		OK: true, Service: "spndr", Version: core.Version, PricingVersion: d.pricing().Version,
		UptimeSeconds: int64(time.Since(d.startedAt).Round(time.Second) / time.Second),
		PID:           os.Getpid(), Nonce: d.Nonce,
	}
	if api {
		body.APIVersion = 1
	}
	return body
}
