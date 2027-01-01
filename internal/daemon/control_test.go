package daemon

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

type eventReader struct {
	t     *testing.T
	lines chan string
	text  strings.Builder
}

func (f *fixture) events(header map[string]string) *eventReader {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	if header == nil {
		header = map[string]string{"Authorization": "Bearer " + ReadAdminToken(f.home)}
	}
	response, err := f.open(ctx, "GET", "/api/v1/events", nil, header)
	if err != nil {
		f.t.Fatal(err)
	}
	if response.StatusCode != 200 || !strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		f.t.Fatalf("got %d %s", response.StatusCode, response.Header.Get("Content-Type"))
	}
	reader := &eventReader{t: f.t, lines: make(chan string, 256)}
	go func() {
		defer close(reader.lines)
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			reader.lines <- scanner.Text()
		}
	}()
	return reader
}

func (r *eventReader) until(wanted string) string {
	r.t.Helper()
	limit := time.After(5 * time.Second)
	for !strings.Contains(r.text.String(), wanted) {
		select {
		case line, open := <-r.lines:
			if !open {
				r.t.Fatalf("the event stream ended before %q: %s", wanted, r.text.String())
			}
			r.text.WriteString(line + "\n")
		case <-limit:
			r.t.Fatalf("the event stream has no %q: %s", wanted, r.text.String())
		}
	}
	return r.text.String()
}

func TestHealthPricingAndEvents(t *testing.T) {
	f := start(t, setup{})
	health := f.want(f.control("GET", "/health", nil), 200)
	if health.field(t, "apiVersion") != 1.0 || health.field(t, "pricingVersion") != 2.0 || health.field(t, "nonce") != f.d.Nonce {
		t.Fatalf("got %s", health.body)
	}
	f.want(f.do("GET", "/health", nil, nil), 200)
	status := f.want(f.control("GET", "/status", nil), 200)
	if !strings.Contains(status.body, `"switchyard":{"enabled":true}`) {
		t.Fatalf("got %s", status.body)
	}
	events := f.events(nil)
	events.until("event: hello")
	created := f.want(f.control("POST", "/apps", map[string]string{"name": "cursor"}), 201)
	token := created.field(t, "token").(string)
	if text := events.until("app.changed"); !strings.HasPrefix(token, "spndr_") || strings.Contains(text, token) {
		t.Fatalf("got %s", text)
	}
}

func TestControlNeedsTheAdminToken(t *testing.T) {
	f := start(t, setup{})
	for _, row := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/apps/demo/caps", map[string]any{"dailyUsd": 9}}, {"POST", "/apps", map[string]string{"name": "curl-app"}},
		{"POST", "/session/pairing", nil}, {"POST", "/approvals/x", map[string]string{"decision": "allow"}},
		{"POST", "/keys/openai", map[string]string{"key": "sk-should-not-land"}}, {"GET", "/events", nil}, {"GET", "/health", nil},
		{"GET", "/switchyard/summary", nil}, {"PUT", "/providers/custom", map[string]any{"baseUrl": "http://x"}},
	} {
		for _, header := range []map[string]string{nil, f.app(), {"Authorization": "Bearer " + ReadAdminToken(f.home) + "nope"}} {
			got := f.want(f.do(row.method, "/api/v1"+row.path, row.body, header), 401)
			if got.kind() != "unauthorized" || !strings.Contains(got.header.Get("Content-Type"), "application/json") {
				t.Fatalf("%s: got %s", row.path, got.body)
			}
		}
	}
	apps := f.want(f.control("GET", "/apps", nil), 200)
	if strings.Contains(apps.body, "curl-app") || !strings.Contains(apps.body, `"dailyUsd":null`) {
		t.Fatalf("got %s", apps.body)
	}
	admin := "Bearer " + ReadAdminToken(f.home)
	for _, header := range []map[string]string{{"Origin": "http://evil.example"}, {"Origin": "http://127.0.0.1:9"}, {"Sec-Fetch-Site": "cross-site"}} {
		header["Authorization"] = admin
		f.want(f.do("GET", "/api/v1/apps", nil, header), 403)
	}
	f.want(f.do("GET", "/api/v1/apps", nil, map[string]string{"Authorization": admin, "Origin": f.d.URL()}), 200)
	f.want(f.do("GET", "/api/v1/x/../apps", nil, nil), 401)
	f.want(f.proxy(chatPath, chat("")), 200)
}

func TestControlRejectsBadInput(t *testing.T) {
	f := start(t, setup{})
	for _, row := range []struct {
		method, path string
		body         any
		status       int
	}{
		{"POST", "/apps", "{", 400}, {"POST", "/apps", map[string]string{"name": "BAD"}, 400}, {"POST", "/apps", map[string]string{"name": "demo"}, 409},
		{"POST", "/apps", map[string]any{"name": "x", "extra": 1}, 400}, {"DELETE", "/apps/none", nil, 404},
		{"PUT", "/apps/demo/caps", map[string]any{"dailyUsd": -1}, 400}, {"PUT", "/apps/demo/caps", map[string]any{"dailyUsd": "5"}, 400},
		{"PUT", "/apps/none/caps", map[string]any{"dailyUsd": 1}, 404}, {"PUT", "/apps/demo/approval", map[string]any{}, 400},
		{"PUT", "/apps/demo/approval", map[string]any{"aboveUsd": 1, "timeoutSeconds": 0}, 400}, {"POST", "/approvals/x", map[string]string{"decision": "maybe"}, 400},
		{"POST", "/keys/ollama", map[string]string{"key": "sk-abcdefgh"}, 400}, {"POST", "/keys/openai", map[string]string{"key": "spndr_abcdefgh"}, 400},
		{"GET", "/log?status=bad", nil, 400}, {"GET", "/usage?by=x", nil, 400}, {"GET", "/nothing", nil, 404}, {"POST", "/session/pair", map[string]string{"code": "x"}, 400},
	} {
		f.want(f.control(row.method, row.path, row.body), row.status)
	}
}

func TestApprovalExpires(t *testing.T) {
	f := start(t, setup{dailyUSD: 20})
	events := f.events(nil)
	events.until("hello")
	f.rule(0, 1)
	got := f.want(f.proxy(chatPath, `{"model":"gpt-4o-mini","max_tokens":20,"messages":[{"role":"user","content":"`+secretPrompt+`"}]}`), 403)
	if got.kind() != "approval_expired" || f.mock.count() != 0 {
		t.Fatalf("got %s", got.body)
	}
	if text := events.until("approval.resolved"); !strings.Contains(text, "approval.requested") || strings.Contains(text, "SECRET") || strings.Contains(f.persisted(), "SECRET") {
		t.Fatal("the prompt left the process")
	}
	f.noReservations()
}

func (f *fixture) background(path, body string) <-chan reply {
	done := make(chan reply, 1)
	go func() {
		response, err := f.open(context.Background(), "POST", path, body, f.app())
		if err != nil {
			done <- reply{body: err.Error()}
			return
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		done <- reply{response.StatusCode, response.Header, string(raw)}
	}()
	return done
}

func TestApprovalAllowsAndDenies(t *testing.T) {
	f := start(t, setup{dailyUSD: 20})
	f.rule(0, 30)
	body := `{"model":"gpt-4o-mini","max_tokens":20,"messages":[{"role":"user","content":"` + secretPrompt + `"}]}`
	waiting := f.background(chatPath, body)
	f.want(f.control("POST", "/approvals/"+f.held(), map[string]string{"decision": "allow"}), 200)
	f.want(<-waiting, 200)
	if f.mock.count() != 1 || !strings.Contains(f.mock.all()[0].body, secretPrompt) || strings.Contains(f.persisted(), "SECRET") {
		t.Fatal("the allowed request is wrong")
	}
	waiting = f.background(chatPath, body)
	f.want(f.control("POST", "/approvals/"+f.held(), map[string]string{"decision": "deny"}), 200)
	if got := f.want(<-waiting, 403); got.kind() != "approval_denied" || f.mock.count() != 1 {
		t.Fatalf("got %s", got.body)
	}
	f.noReservations()
}

func TestClientLeavesAHeldRequest(t *testing.T) {
	f := start(t, setup{dailyUSD: 20})
	f.rule(0, 30)
	conn := f.openSocket(chat(`"max_tokens":20`), 0)
	id := f.held()
	conn.Close()
	row := f.row()
	if row.Status != "rejected" || row.HTTPStatus != 499 || row.CostMicros != 0 || row.CostSource != "none" || f.mock.count() != 0 {
		t.Fatalf("got %+v", row)
	}
	f.want(f.control("POST", "/approvals/"+id, map[string]string{"decision": "allow"}), 404)
	if got := f.control("GET", "/approvals?status=denied", nil); !strings.Contains(got.body, id) {
		t.Fatalf("got %s", got.body)
	}
	f.noReservations()
}

func TestRestartExpiresApprovalsAndDropsReservations(t *testing.T) {
	home, port := t.TempDir(), 0
	data, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	app, _, err := data.CreateApp("demo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pending, err := data.CreateApproval(store.Approval{AppID: app.ID, AppName: "demo", Provider: "openai", Model: "gpt-4o-mini"}, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := data.SetCap("demo", core.Daily, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if reservation, err := data.Reserve(app.ID, 900_000, time.Now(), nil); err != nil || !reservation.OK {
		t.Fatal(err)
	}
	data.Close()
	d, err := New(Options{Home: home, Port: &port, Keys: keystore.NewMemory(nil)})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	f := &fixture{t: t, home: home, d: d}
	if got := f.control("GET", "/approvals?status=pending", nil); !strings.Contains(got.body, `"approvals":[]`) {
		t.Fatalf("got %s", got.body)
	}
	f.want(f.control("POST", "/approvals/"+pending.ID, map[string]string{"decision": "allow"}), 404)
	if reservation, err := d.store.Reserve(app.ID, 900_000, time.Now(), nil); err != nil || !reservation.OK {
		t.Fatalf("an old reservation counts: %+v %v", reservation, err)
	}
}

func TestOverCapIsRejected(t *testing.T) {
	f := start(t, setup{dailyUSD: 0.01})
	got := f.want(f.proxy(chatPath, `{"model":"gpt-4o","messages":[{"role":"user","content":"`+strings.Repeat("x", 20_000)+`"}]}`), 402)
	if got.kind() != "spend_cap_exceeded" || !strings.Contains(got.body, `"period":"daily"`) || !strings.Contains(got.body, `"capUsd":0.01`) ||
		!strings.Contains(got.body, "daily spend cap") || f.mock.count() != 0 {
		t.Fatalf("got %s", got.body)
	}
	if row := f.row(); row.Status != "rejected" || row.HTTPStatus != 402 || row.CostMicros != 0 {
		t.Fatalf("got %+v", row)
	}
}

func TestCapSetsAnOutputLimit(t *testing.T) {
	f := start(t, setup{dailyUSD: 1})
	f.want(f.proxy(chatPath, `{"model":"unlisted-200k","messages":[{"role":"user","content":"hi"}]}`), 200)
	limit := number(t, sent(t, f.mock.all()[0]), "max_completion_tokens")
	if limit <= 1024 || limit >= 200_000 || f.price(core.OpenAI, "unlisted-200k", 1, limit) > 1_000_000 || f.price(core.OpenAI, "unlisted-200k", 1, 200_000) <= 1_000_000 {
		t.Fatalf("got limit %d", limit)
	}
	f.want(f.proxy("/anthropic/v1/messages", `{"model":"claude-3-5-haiku-latest","messages":[]}`), 200)
	f.want(f.proxy("/openai/v1/responses", `{"model":"gpt-4o","input":"hi"}`), 200)
	f.want(f.proxy("/ollama/api/chat", `{"model":"llama3.1","messages":[]}`), 200)
	requests := f.mock.all()
	if number(t, sent(t, requests[1]), "max_tokens") <= 0 || number(t, sent(t, requests[2]), "max_output_tokens") <= 0 || strings.Contains(requests[3].body, "num_predict") {
		t.Fatal("a limit is wrong")
	}
}

func TestCapLowersAHighLimit(t *testing.T) {
	f := start(t, setup{dailyUSD: 0.5})
	f.want(f.proxy(chatPath, `{"model":"gpt-4o","max_tokens":100000,"messages":[]}`), 200)
	if limit := number(t, sent(t, f.mock.all()[0]), "max_tokens"); limit <= 0 || limit >= 100_000 || f.price(core.OpenAI, "gpt-4o", 0, limit) > 500_000 {
		t.Fatalf("got %d", limit)
	}
	f.want(f.proxy(chatPath, chat(`"max_tokens":10`)), 200)
	if limit := number(t, sent(t, f.mock.all()[1]), "max_tokens"); limit != 10 {
		t.Fatalf("got %d", limit)
	}
}

func TestInFlightRequestCountsAgainstTheCap(t *testing.T) {
	release := make(chan struct{})
	first := make(chan struct{}, 1)
	first <- struct{}{}
	f := start(t, setup{dailyUSD: 1, handle: func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-first:
			<-release
		default:
		}
		standardReply(w, r)
	}})
	waiting := f.background(chatPath, `{"model":"gpt-4o","max_tokens":90000,"messages":[]}`)
	f.eventually("the first call", func() bool { return f.mock.count() == 1 })
	f.want(f.proxy(chatPath, `{"model":"gpt-4o","max_tokens":90000,"messages":[]}`), 200)
	requests := f.mock.all()
	one, two := number(t, sent(t, requests[0]), "max_tokens"), number(t, sent(t, requests[1]), "max_tokens")
	if one != 90_000 || two >= 90_000 || f.price(core.OpenAI, "gpt-4o", 0, one)+f.price(core.OpenAI, "gpt-4o", 0, two) > 1_000_000 {
		t.Fatalf("got %d and %d", one, two)
	}
	f.want(f.proxy(chatPath, `{"model":"gpt-4o","messages":[{"role":"user","content":"`+strings.Repeat("x", 200_000)+`"}]}`), 402)
	close(release)
	f.want(<-waiting, 200)
}

func TestUnpricedPaths(t *testing.T) {
	f := start(t, setup{dailyUSD: 5})
	paths := []string{"/v1/images/generations", "/v1/audio/transcriptions", "/v1/fine_tuning/jobs", "/v1/batches", "/v1/files", "/v1/chat%2Fcompletions"}
	for _, path := range paths {
		if got := f.want(f.proxy("/openai"+path, `{"model":"dall-e-3","prompt":"a cat"}`), 403); got.kind() != "endpoint_not_priceable" || !strings.Contains(got.body, path) {
			t.Fatalf("got %s", got.body)
		}
	}
	if f.mock.count() != 0 {
		t.Fatal("an unpriced call went upstream")
	}
	f.want(f.do("GET", "/openai/v1/models", nil, f.app()), 200)
	free, refused := 0, 0
	for _, row := range f.rows() {
		if row.HTTPStatus == 200 && row.CostMicros == 0 && row.CostSource == "none" && row.InputTokens == 0 && row.Status == "ok" {
			free++
		}
		if row.HTTPStatus == 403 {
			refused++
		}
	}
	if free != 1 || refused != len(paths) {
		t.Fatalf("got %d free and %d refused", free, refused)
	}
}

func TestRuleHoldsUnpricedPathsAndUnknownModels(t *testing.T) {
	f := start(t, setup{dailyUSD: 50})
	f.rule(1000, 1)
	f.want(f.proxy(chatPath, chat(`"max_tokens":16`)), 200)
	if got := f.want(f.proxy("/openai/v1/images/generations", `{"prompt":"a cat"}`), 403); got.kind() != "approval_expired" || !strings.Contains(got.body, `"reason":"unpriced_endpoint"`) {
		t.Fatalf("got %s", got.body)
	}
	if got := f.want(f.proxy(chatPath, `{"model":"not-a-real-model","max_tokens":16,"messages":[]}`), 403); !strings.Contains(got.body, `"reason":"unknown_model"`) {
		t.Fatalf("got %s", got.body)
	}
	if f.mock.count() != 1 {
		t.Fatal("a held call went upstream")
	}
	f.rule(1000, 30)
	waiting := f.background("/openai/v1/images/generations", `{"prompt":"a cat"}`)
	f.want(f.control("POST", "/approvals/"+f.held(), map[string]string{"decision": "allow"}), 200)
	f.want(<-waiting, 200)
	if got := f.mock.all()[1].url; got != "/v1/images/generations" {
		t.Fatal(got)
	}
}

func TestOpenRouterCostAndAnthropicCache(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			say(w, "application/json", `{"usage":{"input_tokens":100,"output_tokens":50,"cache_creation_input_tokens":1000,"cache_read_input_tokens":2000}}`)
			return
		}
		say(w, "application/json", `{"usage":{"prompt_tokens":100,"completion_tokens":40,"cost":0.42}}`)
	}})
	f.want(f.proxy("/openrouter/v1/chat/completions", `{"model":"openai/gpt-4o-mini","messages":[]}`), 200)
	f.want(f.proxy("/anthropic/v1/messages", `{"model":"claude-3-5-haiku-latest","max_tokens":16,"messages":[]}`), 200)
	claude := f.d.pricing().Price(core.Anthropic, "claude-3-5-haiku-latest", 100, 50, core.CacheTokens{Creation: 1000, Read: 2000})
	for _, row := range f.rows() {
		want := int64(420_000)
		if row.Provider == core.Anthropic {
			want = claude
		}
		if row.CostMicros != want || row.InputTokens != 100 {
			t.Fatalf("got %+v, want %d", row, want)
		}
	}
}

func TestUnknownModelUsesTheHighestRate(t *testing.T) {
	f := start(t, setup{dailyUSD: 20})
	f.want(f.proxy(chatPath, `{"model":"not-a-real-model","max_tokens":16,"messages":[]}`), 200)
	if row := f.row(); row.CostMicros != 11*150+13*600 {
		t.Fatalf("got %+v", row)
	}
}

func TestCloseIsFastWithAnEventStream(t *testing.T) {
	f := start(t, setup{})
	f.events(nil).until("hello")
	started := time.Now()
	if err := f.d.Close(); err != nil || time.Since(started) > time.Second {
		t.Fatalf("close took %s: %v", time.Since(started), err)
	}
}

func TestCloseDeniesHoldsAndStopsUpstreamCalls(t *testing.T) {
	held, busy := start(t, setup{dailyUSD: 20}), start(t, setup{dailyUSD: 20, handle: untilGone})
	held.rule(0, 30)
	waiting := held.background(chatPath, chat(`"max_tokens":20`))
	id := held.held()
	stalled := busy.background(chatPath, chat(`"max_tokens":20`))
	busy.eventually("the upstream call", func() bool { return busy.mock.count() == 1 })
	started := time.Now()
	held.d.Close()
	busy.d.Close()
	if time.Since(started) > 2*time.Second {
		t.Fatalf("close took %s", time.Since(started))
	}
	if got := held.want(<-waiting, 403); got.kind() != "approval_denied" {
		t.Fatalf("got %s", got.body)
	}
	busy.want(<-stalled, 502)
	for _, f := range []*fixture{held, busy} {
		data, err := store.Open(f.home)
		if err != nil {
			t.Fatal(err)
		}
		f.d.store = data
		f.noReservations()
		rows := f.rows()
		approvals, _ := data.Approvals("denied")
		data.Close()
		if len(rows) != 1 || f == busy && (rows[0].Status != "error" || rows[0].CostMicros <= 0) || f == held && (len(approvals) != 1 || approvals[0].ID != id) {
			t.Fatalf("got %+v %+v", rows, approvals)
		}
	}
}

func TestDashboardFiles(t *testing.T) {
	f := start(t, setup{})
	dir := t.TempDir()
	t.Setenv("SPNDR_UI_DIR", dir)
	for name, text := range map[string]string{"index.html": "<!doctype html><title>Spndr</title>", "app.js": "1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.want(f.do("GET", "/ui", nil, nil), 302); got.header.Get("Location") != "/ui/" {
		t.Fatalf("got %v", got.header)
	}
	for _, path := range []string{"/ui/", "/ui/apps", "/ui/../../../etc/passwd", "/ui/%2e%2e/%2e%2e/etc/passwd"} {
		got := f.do("GET", path, nil, nil)
		if got.status == 200 && !strings.Contains(got.body, "<title>Spndr</title>") {
			t.Fatalf("%s: got %s", path, got.body)
		}
	}
	page := f.want(f.do("GET", "/ui/deep/link", nil, nil), 200)
	if policy := page.header.Get("Content-Security-Policy"); !strings.Contains(policy, "script-src 'self'") || !strings.Contains(policy, "frame-ancestors 'none'") {
		t.Fatalf("got %q", policy)
	}
	if got := f.want(f.do("GET", "/ui/app.js", nil, nil), 200); got.header.Get("Content-Type") != "text/javascript; charset=utf-8" || got.body != "1" {
		t.Fatalf("got %+v", got)
	}
}
