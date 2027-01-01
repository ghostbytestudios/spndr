package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const (
	secretPrompt = "SECRET_PROMPT_DO_NOT_LOG"
	secretReply  = "SECRET_REPLY_DO_NOT_LOG"
	chatPath     = "/openai/v1/chat/completions"
)

type captured struct {
	method string
	url    string
	host   string
	header http.Header
	body   string
}

type mock struct {
	*httptest.Server
	mu       sync.Mutex
	requests []captured
}

func (m *mock) all() []captured {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]captured(nil), m.requests...)
}

func (m *mock) count() int { return len(m.all()) }

func newMock(t *testing.T, handle http.HandlerFunc) *mock {
	t.Helper()
	m := &mock{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.requests = append(m.requests, captured{r.Method, r.URL.RequestURI(), r.Host, r.Header.Clone(), string(raw)})
		m.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		handle(w, r)
	}))
	t.Cleanup(func() {
		m.CloseClientConnections()
		m.Close()
	})
	return m
}

func say(w http.ResponseWriter, kind string, chunks ...string) {
	w.Header().Set("Content-Type", kind)
	for _, chunk := range chunks {
		io.WriteString(w, chunk)
		w.(http.Flusher).Flush()
	}
}

func sse(value string) string { return "data: " + value + "\n\n" }

func standardReply(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(raw, &body)
	if body.Stream {
		say(w, "text/event-stream", sse(`{"choices":[{"delta":{"content":"`+secretReply+`"}}]}`),
			sse(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":7}}`), "data: [DONE]\n\n")
		return
	}
	say(w, "application/json", `{"choices":[{"message":{"content":"`+secretReply+`"}}],"usage":{"prompt_tokens":11,"completion_tokens":13}}`)
}

func untilGone(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

type fixture struct {
	t     *testing.T
	home  string
	d     *Daemon
	token string
	mock  *mock
}

type setup struct {
	dailyUSD float64
	handle   http.HandlerFunc
	options  Options
}

func start(t *testing.T, given setup) *fixture {
	t.Helper()
	if given.handle == nil {
		given.handle = standardReply
	}
	f := &fixture{t: t, home: t.TempDir(), mock: newMock(t, given.handle)}
	port := 0
	options := given.options
	options.Home, options.Port = f.home, &port
	if options.Keys == nil {
		options.Keys = keystore.NewMemory(map[string]string{
			"openai": "sk-provider-test-key", "anthropic": "sk-ant-provider-test", "openrouter": "sk-or-provider-test-key",
			"gemini": "AIza-provider-test-key", "groq": "gsk_provider-test-key",
		})
	}
	options.Upstreams = map[core.Provider]string{}
	for _, info := range core.Providers {
		if info.ID != core.Custom {
			options.Upstreams[info.ID] = f.mock.URL
		}
	}
	d, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	f.d = d
	t.Cleanup(func() { d.Close() })
	_, token, err := d.store.CreateApp("demo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.token = token
	if given.dailyUSD > 0 {
		if err := d.store.SetCap("demo", core.Daily, given.dailyUSD, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

type reply struct {
	status int
	header http.Header
	body   string
}

func (r reply) kind() string {
	var body struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.body), &body)
	return body.Error.Type
}

func (r reply) field(t *testing.T, name string) any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(r.body), &body); err != nil {
		t.Fatalf("not JSON: %s", r.body)
	}
	return body[name]
}

func (f *fixture) do(method, path string, body any, header map[string]string) reply {
	f.t.Helper()
	response, err := f.open(context.Background(), method, path, body, header)
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatalf("read %s %s: %v", method, path, err)
	}
	return reply{response.StatusCode, response.Header, string(raw)}
}

func (f *fixture) open(ctx context.Context, method, path string, body any, header map[string]string) (*http.Response, error) {
	var payload io.Reader
	switch typed := body.(type) {
	case nil:
	case string:
		payload = strings.NewReader(typed)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, f.d.URL()+path, payload)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range header {
		if name == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(name, value)
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client.Do(request)
}

func (f *fixture) app() map[string]string {
	return map[string]string{"Authorization": "Bearer " + f.token}
}

func (f *fixture) proxy(path string, body any) reply {
	f.t.Helper()
	return f.do("POST", path, body, f.app())
}

func (f *fixture) control(method, path string, body any) reply {
	f.t.Helper()
	return f.do(method, "/api/v1"+path, body, map[string]string{"Authorization": "Bearer " + ReadAdminToken(f.home)})
}

func (f *fixture) want(got reply, status int) reply {
	f.t.Helper()
	if got.status != status {
		f.t.Fatalf("status %d, want %d: %s", got.status, status, got.body)
	}
	return got
}

func (f *fixture) rows() []store.Usage {
	f.t.Helper()
	rows, err := f.d.store.Usage(store.UsageFilter{Limit: 100})
	if err != nil {
		f.t.Fatal(err)
	}
	return rows
}

func (f *fixture) row() store.Usage {
	f.t.Helper()
	f.eventually("one usage row", func() bool { return len(f.rows()) == 1 })
	return f.rows()[0]
}

func (f *fixture) eventually(what string, ready func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *fixture) noReservations() {
	f.t.Helper()
	db, err := store.OpenDatabase(core.DatabaseFile(f.home))
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	count := 0
	if err := db.QueryRow("SELECT COUNT(*) FROM reservations").Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	if count != 0 {
		f.t.Fatalf("%d reservations are left", count)
	}
}

func (f *fixture) price(provider core.Provider, model string, input, output int64) int64 {
	return f.d.pricing().Price(provider, model, input, output, core.CacheTokens{})
}

func (f *fixture) persisted() string {
	f.t.Helper()
	var all strings.Builder
	for _, file := range []string{core.DatabaseFile(f.home), core.DatabaseFile(f.home) + "-wal", core.DaemonLogFile(f.home)} {
		raw, err := os.ReadFile(file)
		if err != nil {
			f.t.Fatal(err)
		}
		all.Write(raw)
	}
	return all.String()
}

func (f *fixture) logText() string {
	f.t.Helper()
	raw, err := os.ReadFile(core.DaemonLogFile(f.home))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

func (f *fixture) rule(aboveUSD float64, seconds int) {
	f.t.Helper()
	f.want(f.control("PUT", "/apps/demo/approval", map[string]any{"aboveUsd": aboveUSD, "timeoutSeconds": seconds}), 200)
}

func (f *fixture) held() string {
	f.t.Helper()
	id := ""
	f.eventually("a held request", func() bool {
		rows, err := f.d.store.Approvals("pending")
		if err == nil && len(rows) > 0 {
			id = rows[0].ID
		}
		return id != ""
	})
	return id
}

func chat(extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]%s}`, extra)
}

func sent(t *testing.T, request captured) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(request.body), &body); err != nil {
		t.Fatalf("the upstream body is not JSON: %s", request.body)
	}
	return body
}

func number(t *testing.T, body map[string]any, name string) int64 {
	t.Helper()
	value, ok := body[name].(float64)
	if !ok {
		t.Fatalf("%s is missing in %v", name, body)
	}
	return int64(value)
}
