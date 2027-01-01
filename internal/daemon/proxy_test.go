package daemon

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/keystore"
)

func TestEachProviderGetsItsKey(t *testing.T) {
	f := start(t, setup{})
	for i, row := range []struct {
		path, body, header, value, upstream string
	}{
		{chatPath, chat(""), "Authorization", "Bearer sk-provider-test-key", "/v1/chat/completions"},
		{"/anthropic/v1/messages", `{"model":"claude-3-5-haiku-latest","max_tokens":16,"messages":[]}`, "X-Api-Key", "sk-ant-provider-test", "/v1/messages"},
		{"/openrouter/v1/chat/completions?a=1", chat(""), "Authorization", "Bearer sk-or-provider-test-key", "/v1/chat/completions?a=1"},
		{"/ollama/api/chat", `{"model":"llama3.1","messages":[]}`, "Authorization", "", "/api/chat"},
		{"/gemini/v1beta/models/gemini-3.8-flash:generateContent?key=leak&b=1", `{"contents":[]}`, "X-Goog-Api-Key", "AIza-provider-test-key", "/v1beta/models/gemini-3.8-flash:generateContent?b=1"},
		{"/gemini/v1beta/openai/chat/completions", `{"model":"gemini-3.8-flash"}`, "Authorization", "Bearer AIza-provider-test-key", "/v1beta/openai/chat/completions"},
		{"/groq/v1/chat/completions", chat(""), "Authorization", "Bearer gsk_provider-test-key", "/v1/chat/completions"},
	} {
		f.want(f.proxy(row.path, row.body), 200)
		got := f.mock.all()[i]
		if got.header.Get(row.header) != row.value || got.url != row.upstream {
			t.Fatalf("%s: got %s with %q", row.path, got.url, got.header.Get(row.header))
		}
	}
	if got := f.mock.all()[1].header.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Fatalf("got version %q", got)
	}
}

func TestEveryTokenHeaderWorks(t *testing.T) {
	f := start(t, setup{})
	for _, header := range []string{"X-Api-Key", "X-Goog-Api-Key"} {
		f.want(f.do("POST", chatPath, chat(""), map[string]string{header: f.token}), 200)
	}
	f.want(f.do("POST", chatPath, chat(""), map[string]string{"Authorization": "bearer   " + f.token}), 200)
	for _, request := range f.mock.all() {
		if strings.Contains(fmt.Sprint(request.header), f.token) {
			t.Fatal("the app token went to the provider")
		}
	}
}

func TestStreamSettlesFinalUsage(t *testing.T) {
	f := start(t, setup{dailyUSD: 5})
	got := f.want(f.proxy(chatPath, chat(`"stream":true`)), 200)
	if !strings.Contains(got.body, secretReply) || !strings.Contains(got.body, "[DONE]") || got.header.Get("X-Spndr-Request-Id") == "" {
		t.Fatalf("got %s", got.body)
	}
	if !strings.Contains(f.mock.all()[0].body, `"include_usage":true`) {
		t.Fatal("usage was not asked for")
	}
	row := f.row()
	if row.InputTokens != 5 || row.OutputTokens != 7 || row.Status != "ok" || row.HTTPStatus != 200 || row.CostSource != "usage" ||
		row.CostMicros != f.price(core.OpenAI, "gpt-4o-mini", 5, 7) || row.CostMicros <= 0 {
		t.Fatalf("got %+v", row)
	}
	f.noReservations()
}

func TestBadTokenAndMissingKeyStopBeforeUpstream(t *testing.T) {
	f := start(t, setup{options: Options{Keys: keystore.NewMemory(nil)}})
	f.want(f.do("POST", chatPath, "{}", nil), 401)
	f.want(f.do("POST", chatPath, "{}", map[string]string{"Authorization": "Bearer spndr_not-a-real-token-value"}), 401)
	f.want(f.do("POST", chatPath, "{}", map[string]string{"Authorization": "Bearer spndr_run_not-a-real-token"}), 401)
	if got := f.want(f.proxy(chatPath, chat("")), 401); got.kind() != "provider_key_missing" {
		t.Fatalf("got %s", got.body)
	}
	if f.mock.count() != 0 {
		t.Fatal("a refused request went upstream")
	}
}

func TestOnlyLoopback(t *testing.T) {
	f := start(t, setup{})
	if got := f.want(f.do("GET", "/health", nil, map[string]string{"Host": "evil.example"}), 403); got.kind() != "forbidden_host" {
		t.Fatalf("got %s", got.body)
	}
	if _, err := New(Options{Home: t.TempDir(), Host: "0.0.0.0"}); core.CodeOf(err) != "host" {
		t.Fatalf("got %v", err)
	}
	port := f.d.Port()
	if _, err := New(Options{Home: t.TempDir(), Port: &port}); core.CodeOf(err) != "port_in_use" {
		t.Fatalf("got %v", err)
	}
}

func rawRequest(t *testing.T, port int, text string) *http.Response {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	for {
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusContinue {
			return response
		}
	}
}

func TestHopByHopHeadersStayHere(t *testing.T) {
	f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		body := `{"usage":{"prompt_tokens":3,"completion_tokens":4}}`
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: keep-alive, x-hop\r\n"+
			"Keep-Alive: timeout=42\r\nUpgrade: h2c\r\nTe: trailers\r\nProxy-Authenticate: Basic\r\nProxy-Connection: keep-alive\r\n"+
			"X-Hop: hop-secret\r\nX-Provider-Marker: kept\r\nContent-Encoding: identity\r\n\r\n%s", len(body), body)
	}})
	payload := chat(`"stream":true`)
	response := rawRequest(t, f.d.Port(), fmt.Sprintf("POST %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAuthorization: Bearer %s\r\nX-Api-Key: %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\nConnection: keep-alive, x-hop\r\nKeep-Alive: timeout=5\r\nUpgrade: websocket\r\n"+
		"Expect: 100-continue\r\nTe: trailers\r\nProxy-Connection: keep-alive\r\nProxy-Authorization: Basic abc\r\nCookie: spndr_session=session-secret\r\n"+
		"Origin: http://evil.example\r\nReferer: http://evil.example/page\r\nSec-Fetch-Site: cross-site\r\nSec-Fetch-Mode: websocket\r\n"+
		"X-Hop: hop-secret\r\nX-Request-Id: trace-1\r\n\r\n%s", chatPath, f.d.Port(), f.token, f.token, len(payload), payload))
	if response.StatusCode != 200 || response.Header.Get("X-Provider-Marker") != "kept" {
		t.Fatalf("got %d %v", response.StatusCode, response.Header)
	}
	for _, name := range []string{"X-Hop", "Upgrade", "Te", "Keep-Alive", "Proxy-Authenticate", "Proxy-Connection", "Content-Encoding"} {
		if value := response.Header.Get(name); value != "" {
			t.Fatalf("the client got %s: %s", name, value)
		}
	}
	got := f.mock.all()[0]
	if got.header.Get("X-Request-Id") != "trace-1" || got.header.Get("Authorization") != "Bearer sk-provider-test-key" ||
		"http://"+got.host != f.mock.URL || got.header.Get("Content-Length") != fmt.Sprint(len(got.body)) {
		t.Fatalf("got %+v", got)
	}
	for _, name := range []string{"X-Api-Key", "Cookie", "Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Keep-Alive", "Upgrade", "Expect", "Te", "Proxy-Connection", "Proxy-Authorization", "X-Hop"} {
		if value := got.header.Get(name); value != "" {
			t.Fatalf("the provider got %s: %s", name, value)
		}
	}
	all := fmt.Sprint(got.header)
	for _, leak := range []string{f.token, "session-secret", "hop-secret", "evil.example"} {
		if strings.Contains(all, leak) {
			t.Fatalf("the provider got %s", leak)
		}
	}
}

func timed(t *testing.T, response *http.Response) (first, all string, gap time.Duration) {
	t.Helper()
	defer response.Body.Close()
	buffer := make([]byte, 64*1024)
	n, err := response.Body.Read(buffer)
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	seen := time.Now()
	rest, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(buffer[:n]), string(buffer[:n]) + string(rest), time.Since(seen)
}

const streamGap = 300 * time.Millisecond

func TestOllamaStreamsWithoutAStreamField(t *testing.T) {
	for path, kind := range map[string]string{"/api/chat": "application/x-ndjson", "/api/generate": "application/json"} {
		f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
			say(w, kind, `{"message":{"content":"Hello"},"done":false}`+"\n")
			time.Sleep(streamGap)
			say(w, kind, `{"done":true,"prompt_eval_count":9,"eval_count":5}`+"\n")
		}})
		response, err := f.open(context.Background(), "POST", "/ollama"+path, `{"model":"llama3.1","messages":[]}`, f.app())
		if err != nil {
			t.Fatal(err)
		}
		first, all, gap := timed(t, response)
		if !strings.Contains(first, "Hello") || strings.Contains(first, "eval_count") || gap < 200*time.Millisecond || !strings.Contains(all, `"eval_count":5`) {
			t.Fatalf("%s: first %q gap %s", path, first, gap)
		}
		if response.Header.Get("Content-Type") != kind || strings.Contains(f.mock.all()[0].body, `"stream"`) {
			t.Fatalf("%s: got %s", path, response.Header.Get("Content-Type"))
		}
		if row := f.row(); row.InputTokens != 9 || row.OutputTokens != 5 || row.CostSource != "usage" || row.Status != "ok" {
			t.Fatalf("%s: got %+v", path, row)
		}
	}
}

func TestOllamaBuffersWhenStreamIsFalse(t *testing.T) {
	f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
		say(w, "application/json", `{"message":{"content":"once"},`)
		time.Sleep(streamGap)
		say(w, "application/json", `"prompt_eval_count":2,"eval_count":3}`)
	}})
	response, err := f.open(context.Background(), "POST", "/ollama/api/generate", `{"model":"llama3.1","prompt":"hi","stream":false}`, f.app())
	if err != nil {
		t.Fatal(err)
	}
	if _, all, gap := timed(t, response); gap > 150*time.Millisecond || !strings.Contains(all, "once") {
		t.Fatalf("gap %s: %s", gap, all)
	}
	if row := f.row(); row.InputTokens != 2 || row.OutputTokens != 3 || row.CostSource != "usage" {
		t.Fatalf("got %+v", row)
	}
}

func TestNDJSONPassesBeforeTheEnd(t *testing.T) {
	f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
		say(w, "application/x-ndjson", `{"choices":[{"delta":{"content":"Hello"}}]}`+"\n")
		time.Sleep(streamGap)
		say(w, "application/x-ndjson", `{"usage":{"prompt_tokens":8,"completion_tokens":2}}`+"\n")
	}})
	response, err := f.open(context.Background(), "POST", chatPath, chat(""), f.app())
	if err != nil {
		t.Fatal(err)
	}
	if first, _, gap := timed(t, response); !strings.Contains(first, "Hello") || gap < 200*time.Millisecond {
		t.Fatalf("first %q gap %s", first, gap)
	}
	if row := f.row(); row.InputTokens != 8 || row.OutputTokens != 2 {
		t.Fatalf("got %+v", row)
	}
}

func TestGeminiStreams(t *testing.T) {
	f := start(t, setup{dailyUSD: 5, handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "alt=sse") {
			say(w, "text/event-stream", sse(`{"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":6}}`))
			return
		}
		say(w, "application/json", "[{\n  \"candidates\": []\n}\n,\n", "{\n  \"usageMetadata\": {\n    \"promptTokenCount\": 4,\n    \"candidatesTokenCount\": 6\n  }\n}\n]")
	}})
	for _, query := range []string{"?alt=sse", ""} {
		f.want(f.proxy("/gemini/v1beta/models/gemini-3.8-flash:streamGenerateContent"+query, `{"contents":[{"parts":[{"text":"hi"}]}]}`), 200)
	}
	for i, row := range f.rows() {
		if row.InputTokens != 4 || row.OutputTokens != 6 || row.CostSource != "usage" || row.Model != "gemini-3.8-flash" {
			t.Fatalf("row %d: got %+v", i, row)
		}
	}
	config, ok := sent(t, f.mock.all()[0])["generationConfig"].(map[string]any)
	if !ok || number(t, config, "maxOutputTokens") <= 0 {
		t.Fatalf("there is no output limit: %s", f.mock.all()[0].body)
	}
}

func TestGzipAnswersAreDecoded(t *testing.T) {
	f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("got %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zipped := gzip.NewWriter(w)
		io.WriteString(zipped, `{"usage":{"prompt_tokens":3,"completion_tokens":4}}`)
		zipped.Close()
	}})
	header := f.app()
	header["Accept-Encoding"] = "br, zstd"
	got := f.want(f.do("POST", chatPath, chat(""), header), 200)
	if got.header.Get("Content-Encoding") != "" || !strings.Contains(got.body, "prompt_tokens") || f.row().OutputTokens != 4 {
		t.Fatalf("got %v %q", got.header, got.body)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	f := start(t, setup{handle: func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/steal", http.StatusTemporaryRedirect)
	}})
	if got := f.want(f.do("GET", "/openai/v1/models", nil, f.app()), 307); got.header.Get("Location") != "http://127.0.0.1:1/steal" || f.mock.count() != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestProviderErrorCostsNothing(t *testing.T) {
	f := start(t, setup{dailyUSD: 5, handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"slow down"}}`)
	}})
	if got := f.want(f.proxy(chatPath, chat("")), 429); got.header.Get("Retry-After") != "3" || !strings.Contains(got.body, "slow down") {
		t.Fatalf("got %+v", got)
	}
	if row := f.row(); row.CostMicros != 0 || row.CostSource != "none" || row.Status != "error" || row.HTTPStatus != 429 {
		t.Fatalf("got %+v", row)
	}
	f.noReservations()
}

func TestUnreachableProvider(t *testing.T) {
	f := start(t, setup{dailyUSD: 5, handle: func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }})
	got := f.want(f.proxy(chatPath, chat(`"max_tokens":32`)), 502)
	if got.kind() != "upstream_unreachable" || strings.Contains(got.body, f.mock.URL) {
		t.Fatalf("got %s", got.body)
	}
	if row := f.row(); row.HTTPStatus != 502 || row.CostSource != "estimate" || row.CostMicros <= 0 {
		t.Fatalf("got %+v", row)
	}
}

func TestBodyOverTenMegabytes(t *testing.T) {
	f := start(t, setup{})
	if got := f.want(f.proxy(chatPath, strings.Repeat("a", 10*1024*1024+1)), 413); got.kind() != "request_too_large" {
		t.Fatalf("got %s", got.body)
	}
}

func (f *fixture) cancelAfterFirstChunk(body string) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	response, err := f.open(ctx, "POST", chatPath, body, f.app())
	if err != nil {
		f.t.Fatal(err)
	}
	if n, err := response.Body.Read(make([]byte, 1024)); n == 0 {
		f.t.Fatalf("no chunk arrived: %v", err)
	}
	cancel()
	response.Body.Close()
}

func (f *fixture) estimate(body string) core.Estimate {
	var value any
	_ = json.Unmarshal([]byte(body), &value)
	return core.EstimateRequest(core.OpenAI, "/v1/chat/completions", value, len(body), f.d.pricing())
}

func TestClientAbortSettlesPartialUsage(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: func(w http.ResponseWriter, r *http.Request) {
		say(w, "text/event-stream", sse(`{"usage":{"prompt_tokens":12,"completion_tokens":51000}}`))
		untilGone(w, r)
	}})
	f.cancelAfterFirstChunk(chat(`"stream":true`))
	row := f.row()
	if row.Status != "error" || row.HTTPStatus != 499 || row.CostSource != "usage" || row.OutputTokens != 51_000 ||
		row.CostMicros != f.price(core.OpenAI, "gpt-4o-mini", 12, 51_000) {
		t.Fatalf("got %+v", row)
	}
	f.noReservations()
	f.eventually("the log line", func() bool { return strings.Contains(f.logText(), "Client abort (499)") })
	if strings.Contains(f.logText(), "timed out") {
		t.Fatal("the log calls it a timeout")
	}
}

func TestClientAbortChargesStreamedBytes(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: func(w http.ResponseWriter, r *http.Request) {
		say(w, "text/event-stream", sse(strings.Repeat("y", 8000)))
		untilGone(w, r)
	}})
	body := chat(`"stream":true,"max_tokens":16`)
	f.cancelAfterFirstChunk(body)
	row, estimate := f.row(), f.estimate(body)
	if row.HTTPStatus != 499 || row.CostSource != "estimate" || row.OutputTokens <= estimate.OutputTokens || row.CostMicros <= estimate.CostMicros {
		t.Fatalf("got %+v, estimate %+v", row, estimate)
	}
	f.noReservations()
}

func (f *fixture) openSocket(body string, buffer int) net.Conn {
	f.t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", f.d.Port()))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.Close() })
	if buffer > 0 {
		_ = conn.(*net.TCPConn).SetReadBuffer(buffer)
	}
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		chatPath, f.token, len(body), body)
	return conn
}

func TestDisconnectDuringBackpressure(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: func(w http.ResponseWriter, r *http.Request) {
		chunk := sse(strings.Repeat("z", 64*1024))
		w.Header().Set("Content-Type", "text/event-stream")
		for range 400 {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
		untilGone(w, r)
	}})
	body := chat(`"stream":true,"max_tokens":8`)
	conn := f.openSocket(body, 4096)
	f.eventually("the upstream call", func() bool { return f.mock.count() == 1 })
	time.Sleep(150 * time.Millisecond)
	if len(f.rows()) != 0 {
		t.Fatal("the stream ended before the client left")
	}
	started := time.Now()
	conn.Close()
	row, estimate := f.row(), f.estimate(body)
	if time.Since(started) > 3*time.Second || row.HTTPStatus != 499 || row.CostMicros <= estimate.CostMicros || row.OutputTokens <= estimate.OutputTokens {
		t.Fatalf("got %+v after %s", row, time.Since(started))
	}
	f.noReservations()
}

func TestHardLimitStopsABlockedClient(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, options: Options{Timeouts: Timeouts{StreamIdle: 30 * time.Second, StreamHard: 400 * time.Millisecond}},
		handle: func(w http.ResponseWriter, r *http.Request) {
			chunk := sse(strings.Repeat("z", 64*1024))
			w.Header().Set("Content-Type", "text/event-stream")
			for {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
		}})
	f.openSocket(chat(`"stream":true,"max_tokens":8`), 4096)
	if row := f.row(); row.HTTPStatus != 504 || row.Status != "error" || row.CostMicros <= 0 {
		t.Fatalf("got %+v", row)
	}
}

func TestSlowReaderGetsTheWholeStream(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, options: Options{Timeouts: Timeouts{StreamIdle: 200 * time.Millisecond}},
		handle: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for range 200 {
				io.WriteString(w, sse(strings.Repeat("q", 64*1024)))
			}
			io.WriteString(w, sse(`{"usage":{"prompt_tokens":3,"completion_tokens":9}}`)+"data: [DONE]\n\n")
		}})
	conn := f.openSocket(chat(`"stream":true`), 0)
	time.Sleep(600 * time.Millisecond)
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	if err != nil || !strings.HasSuffix(string(raw), "data: [DONE]\n\n") {
		t.Fatalf("read %d bytes: %v", len(raw), err)
	}
	if row := f.row(); row.Status != "ok" || row.InputTokens != 3 || row.OutputTokens != 9 || row.CostSource != "usage" {
		t.Fatalf("got %+v", row)
	}
}

func TestIdleTimeoutChargesTheEstimate(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: untilGone, options: Options{Timeouts: Timeouts{RequestIdle: 300 * time.Millisecond, RequestHard: 5 * time.Second}}})
	body := chat(`"max_tokens":32`)
	got := f.want(f.proxy(chatPath, body), 504)
	row, estimate := f.row(), f.estimate(body)
	if got.kind() != "upstream_timeout" || row.HTTPStatus != 504 || row.CostSource != "estimate" || row.CostMicros != estimate.CostMicros ||
		row.InputTokens != estimate.InputTokens || row.OutputTokens != estimate.OutputTokens || row.CostMicros <= 0 {
		t.Fatalf("got %s and %+v", got.body, row)
	}
	f.noReservations()
	if text := f.logText(); !strings.Contains(text, "timed out") || strings.Contains(text, "Client abort") {
		t.Fatal(text)
	}
}

func drip(w http.ResponseWriter, kind string, every time.Duration, parts []string) {
	for _, part := range parts {
		say(w, kind, part)
		time.Sleep(every)
	}
}

func TestBytesResetTheIdleTimer(t *testing.T) {
	timeouts := Timeouts{RequestIdle: 400 * time.Millisecond, StreamIdle: 400 * time.Millisecond}
	f := start(t, setup{dailyUSD: 20, options: Options{Timeouts: timeouts}, handle: func(w http.ResponseWriter, r *http.Request) {
		drip(w, "application/json", 120*time.Millisecond, []string{`{"id":`, `"mock",`, `"usage":`, `{"prompt_tokens":2,`, `"completion_`, `tokens":3}`, `}`})
	}})
	started := time.Now()
	f.want(f.proxy(chatPath, chat("")), 200)
	if row := f.row(); time.Since(started) < 800*time.Millisecond || row.Status != "ok" || row.OutputTokens != 3 {
		t.Fatalf("got %+v after %s", row, time.Since(started))
	}
	f = start(t, setup{dailyUSD: 20, options: Options{Timeouts: timeouts}, handle: func(w http.ResponseWriter, r *http.Request) {
		chunk := sse(`{"choices":[{"delta":{"content":"a"}}]}`)
		drip(w, "text/event-stream", 120*time.Millisecond, []string{chunk, chunk, chunk, chunk, chunk, chunk, sse(`{"usage":{"prompt_tokens":4,"completion_tokens":6}}`)})
	}})
	f.want(f.proxy(chatPath, chat(`"stream":true`)), 200)
	if row := f.row(); row.Status != "ok" || row.InputTokens != 4 || row.OutputTokens != 6 {
		t.Fatalf("got %+v", row)
	}
}

func TestHardLimitStopsABusyStream(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, options: Options{Timeouts: Timeouts{StreamIdle: 30 * time.Second, StreamHard: 500 * time.Millisecond}},
		handle: func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				drip(w, "text/event-stream", 50*time.Millisecond, []string{sse(`{"choices":[{"delta":{"content":"a"}}]}`)})
			}
		}})
	body := chat(`"stream":true,"max_tokens":8`)
	started := time.Now()
	f.want(f.proxy(chatPath, body), 200)
	elapsed := time.Since(started)
	if row := f.row(); elapsed < 400*time.Millisecond || elapsed > 3*time.Second || row.HTTPStatus != 504 || row.CostMicros < f.estimate(body).CostMicros {
		t.Fatalf("got %+v after %s", row, elapsed)
	}
	f.noReservations()
}

func TestClientLeavesBeforeTheAnswer(t *testing.T) {
	f := start(t, setup{dailyUSD: 20, handle: untilGone})
	body := chat(`"max_tokens":32`)
	conn := f.openSocket(body, 4096)
	f.eventually("the upstream call", func() bool { return f.mock.count() == 1 })
	conn.Close()
	row, estimate := f.row(), f.estimate(body)
	if row.HTTPStatus != 499 || row.CostSource != "estimate" || row.CostMicros != estimate.CostMicros || row.CostMicros <= 0 {
		t.Fatalf("got %+v", row)
	}
}

func TestResponsesAndAnthropicUsage(t *testing.T) {
	f := start(t, setup{dailyUSD: 5, handle: func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1/messages":
			say(w, "text/event-stream", "event: message_start\n"+sse(`{"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}`),
				"event: content_block_delta\n"+sse(`{"delta":{"text":"`+secretReply+`"}}`),
				"event: message_delta\n"+sse(`{"type":"message_delta","usage":{"output_tokens":7}}`))
		case strings.Contains(string(raw), `"stream":true`):
			say(w, "text/event-stream", "event: response.output_text.delta\n"+sse(`{"delta":"`+secretReply+`"}`),
				"event: response.completed\n"+sse(`{"type":"response.completed","response":{"usage":{"input_tokens":20,"output_tokens":90000}}}`))
		default:
			say(w, "application/json", `{"output":[{"text":"`+secretReply+`"}],"usage":{"input_tokens":20,"output_tokens":90000}}`)
		}
	}})
	f.want(f.proxy("/openai/v1/responses", `{"model":"gpt-4o-mini","stream":true,"input":"`+secretPrompt+`"}`), 200)
	f.want(f.proxy("/openai/v1/responses", `{"model":"gpt-4o-mini","input":"`+secretPrompt+`"}`), 200)
	claude := f.want(f.proxy("/anthropic/v1/messages", `{"model":"claude-3-5-haiku-latest","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"`+secretPrompt+`"}]}`), 200)
	if !strings.Contains(claude.body, secretReply) || strings.Contains(f.mock.all()[0].body, "stream_options") || !strings.Contains(f.mock.all()[0].body, secretPrompt) {
		t.Fatal("the stream was changed")
	}
	rows := f.rows()
	if len(rows) != 3 {
		t.Fatalf("got %d rows", len(rows))
	}
	for _, row := range rows {
		want := f.price(core.OpenAI, "gpt-4o-mini", 20, 90_000)
		if row.Provider == core.Anthropic {
			want = f.price(core.Anthropic, "claude-3-5-haiku-latest", 10, 7)
		}
		if row.CostMicros != want || row.CostSource != "usage" {
			t.Fatalf("got %+v, want cost %d", row, want)
		}
	}
	for _, secret := range []string{secretPrompt, secretReply, f.token, "sk-provider-test-key"} {
		if strings.Contains(f.persisted(), secret) {
			t.Fatalf("%s is on disk", secret)
		}
	}
}

func TestRunTokensUseTheAppAndMarkTheRun(t *testing.T) {
	f := start(t, setup{dailyUSD: 5})
	app, err := f.d.store.AppByName("demo")
	if err != nil {
		t.Fatal(err)
	}
	token := f.d.proxy.runs.Issue(app.ID, "run-7")
	header := map[string]string{"Authorization": "Bearer " + token}
	f.want(f.do("POST", chatPath, chat(""), header), 200)
	if row := f.row(); row.RunID != "run-7" || row.AppName != "demo" {
		t.Fatalf("got %+v", row)
	}
	if got := f.want(f.control("GET", "/log?run=run-7", nil), 200); !strings.Contains(got.body, `"runId":"run-7"`) {
		t.Fatalf("got %s", got.body)
	}
	f.want(f.do("GET", "/api/v1/apps", nil, header), 401)
	f.d.proxy.runs.Revoke(token)
	f.want(f.do("POST", chatPath, chat(""), header), 401)
}

func TestCustomProvider(t *testing.T) {
	f := start(t, setup{dailyUSD: 5})
	if got := f.want(f.proxy("/custom/v1/chat/completions", chat("")), 404); got.kind() != "provider_not_configured" {
		t.Fatalf("got %s", got.body)
	}
	f.want(f.control("PUT", "/providers/custom", map[string]any{"baseUrl": "ftp://x", "inputPerMillion": 1, "outputPerMillion": 2}), 400)
	f.want(f.control("PUT", "/providers/custom", map[string]any{"baseUrl": f.mock.URL}), 400)
	f.want(f.control("PUT", "/providers/custom", map[string]any{"baseUrl": f.mock.URL + "/v1/", "inputPerMillion": 1000, "outputPerMillion": 2000}), 200)
	f.want(f.proxy("/custom/v1/chat/completions", chat("")), 200)
	if got := f.mock.all()[0]; got.url != "/v1/chat/completions" || got.header.Get("Authorization") != "" {
		t.Fatalf("got %+v", got)
	}
	for _, row := range f.rows() {
		if row.Status == "ok" && row.CostMicros != 11*1000+13*2000 {
			t.Fatalf("got %+v", row)
		}
	}
	f.want(f.control("POST", "/keys/custom", map[string]string{"key": "local-secret-key"}), 200)
	f.want(f.proxy("/custom/v1/chat/completions", chat("")), 200)
	if got := f.mock.all()[1]; got.header.Get("Authorization") != "Bearer local-secret-key" {
		t.Fatalf("got %+v", got)
	}
	config, err := core.ReadConfig(f.home)
	if err != nil || config.Custom == nil {
		t.Fatalf("the config was not stored: %+v %v", config, err)
	}
	f.want(f.control("DELETE", "/providers/custom", nil), 200)
	f.want(f.proxy("/custom/v1/chat/completions", chat("")), 404)
}
