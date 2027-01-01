package switchyard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const webhookSecret = "a-signing-secret-of-the-sender"

func (b *bench) key() []string {
	b.t.Helper()
	return []string{"Authorization", "Bearer " + b.call(201, "POST", "/api-keys", map[string]any{"name": "Test"})["key"].(string)}
}

func TestPublicRuns(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	auth := b.key()
	list := b.publicCall(200, "GET", "/v1/workflows", nil, auth...)
	if at(list, "workflows", 0, "id") != id || at(list, "workflows", 0, "version") != 1.0 {
		t.Fatal(list)
	}
	runs := "/v1/workflows/" + id + "/runs"
	fromText := b.publicCall(202, "POST", runs, map[string]any{"input": "Login is broken"}, auth...)
	if at(fromText, "input", "text") != "Login is broken" || fromText["status"] != "queued" || fromText["output"] != nil || fromText["costUsd"] != 0.0 || len(fromText["approvals"].([]any)) != 0 {
		t.Fatal(fromText)
	}
	fromObject := b.publicCall(202, "POST", runs, map[string]any{"input": map[string]any{"ticket": 42}}, auth...)
	if at(fromObject, "input", "ticket") != 42.0 || at(fromObject, "input", "text") != "" {
		t.Fatal(fromObject)
	}
	b.publicCall(202, "POST", runs, nil, auth...)
	if one := b.publicCall(200, "GET", runs+"?limit=1", nil, auth...); len(one["runs"].([]any)) != 1 {
		t.Fatal(one)
	}
	for _, body := range []any{map[string]any{"input": 5}, map[string]any{"input": []string{"a"}}, map[string]any{"seed": 1.5}, map[string]any{"wait": -1}, map[string]any{"wait": 301}, map[string]any{"wait": "long"}, "{"} {
		if answer := b.publicCall(400, "POST", runs, body, auth...); at(answer, "error", "code") != "invalid_request" {
			t.Fatal(answer)
		}
	}
	b.publicCall(413, "POST", runs, map[string]any{"input": strings.Repeat("a", 256*1024)}, auth...)
	b.publicCall(404, "GET", "/v1/runs/abc", nil, auth...)
	b.publicCall(404, "POST", "/v1/workflows/abc/runs", nil, auth...)
	b.publicCall(404, "GET", "/v1/runs/abc/events", nil, auth...)
	b.publicCall(401, "GET", "/v1/runs/"+fromText["id"].(string)+"/events", nil)
	b.publicCall(400, "GET", "/v1/runs/"+fromText["id"].(string)+"?wait=x", nil, auth...)
	if all := b.publicCall(200, "GET", runs, nil, auth...); len(all["runs"].([]any)) != 3 {
		t.Fatal("a refused request started a run")
	}
	started := time.Now()
	if run := b.publicCall(200, "GET", "/v1/runs/"+fromText["id"].(string)+"?wait=0.3", nil, auth...); run["status"] != "queued" || time.Since(started) < 250*time.Millisecond {
		t.Fatal(run)
	}
	b.publicCall(200, "POST", "/v1/runs/"+fromText["id"].(string)+"/cancel", nil, auth...)
	b.publicCall(409, "POST", "/v1/runs/"+fromText["id"].(string)+"/cancel", nil, auth...)

	b.svc.Start()
	done := b.publicCall(200, "POST", runs, map[string]any{"input": "hi", "wait": 20}, auth...)
	if done["status"] != "succeeded" || at(done, "output", "text") != "hi" || done["finishedAt"] == nil {
		t.Fatal(done)
	}
	events := "/v1/runs/" + done["id"].(string) + "/events"
	first := b.publicCall(200, "GET", events+"?limit=2", nil, auth...)
	if len(first["events"].([]any)) != 2 || first["done"] != false {
		t.Fatal(first)
	}
	rest := b.publicCall(200, "GET", fmt.Sprintf("%s?after=%v", events, first["next"]), nil, auth...)
	if rest["done"] != true || at(rest, "events", 0, "seq") != 3.0 {
		t.Fatal(rest)
	}
}

func TestPublicApprovals(t *testing.T) {
	b := newBench(t)
	id := b.workflow(approvalGraph)
	auth := b.key()
	b.svc.Start()
	run := b.publicCall(200, "POST", "/v1/workflows/"+id+"/runs", map[string]any{"wait": 20}, auth...)
	if run["status"] != "waiting" || at(run, "approvals", 0, "nodeId") != "check" || at(run, "approvals", 0, "name") != "Check the request" {
		t.Fatal(run)
	}
	path := "/v1/runs/" + run["id"].(string) + "/approvals"
	b.publicCall(400, "POST", path, map[string]any{"nodeId": "check", "decision": "maybe"}, auth...)
	b.publicCall(409, "POST", path, map[string]any{"nodeId": "nope", "decision": "approved"}, auth...)
	b.publicCall(200, "POST", path, map[string]any{"nodeId": "check", "decision": "rejected"}, auth...)
	if done := b.publicCall(200, "GET", "/v1/runs/"+run["id"].(string)+"?wait=20", nil, auth...); done["status"] != "succeeded" {
		t.Fatal(done)
	}
	if activity := encode(b.call(200, "GET", "/activity", nil)); !strings.Contains(activity, `"action":"approval.rejected"`) || !strings.Contains(activity, `"via":"api"`) {
		t.Fatal(activity)
	}
}

func TestOpenAPIAndLegacyHook(t *testing.T) {
	b := newBench(t)
	document := b.publicCall(200, "GET", "/v1/openapi.json", nil)
	if at(document, "servers", 0, "url") != "http://127.0.0.1:8787/switchyard/api/v1" {
		t.Fatal(at(document, "servers"))
	}
	id := b.workflow(plainGraph)
	auth := b.key()
	if answer := b.publicCall(401, "POST", "/hooks/"+id, map[string]any{}); !strings.Contains(answer["error"].(string), "API key") {
		t.Fatal(answer)
	}
	answer := b.publicCall(200, "POST", "/hooks/"+id, map[string]any{"input": map[string]any{"text": "x"}, "seed": 9}, auth...)
	if answer["seed"] != 9.0 {
		t.Fatal(answer)
	}
	if run := b.call(200, "GET", "/runs/"+answer["id"].(string), nil); at(run, "run", "trigger") != "webhook" {
		t.Fatal(run)
	}
	b.publicCall(400, "POST", "/hooks/"+id, map[string]any{"input": "x"}, auth...)
	b.publicCall(404, "GET", "/nope", nil, auth...)
}

func TestEventStreams(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	auth := b.key()
	mux := http.NewServeMux()
	mux.Handle(publicRoot+"/", b.svc.Public())
	mux.Handle(controlRoot+"/", b.svc.Control())
	server := httptest.NewServer(mux)
	defer server.Close()
	b.svc.Start()
	run := b.start(id, "hang")
	b.until(run, "running")
	request, _ := http.NewRequest("GET", server.URL+controlRoot+"/runs/"+run+"/events", nil)
	request.Header.Set("Accept", "text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatal(response.Header)
	}
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() && !strings.Contains(lines.Text(), "run.started") {
	}
	b.call(200, "POST", "/runs/"+run+"/cancel", nil)
	rest := ""
	for lines.Scan() {
		rest += lines.Text() + "\n"
	}
	if !strings.Contains(rest, `"run.completed"`) || !strings.Contains(rest, "id: ") {
		t.Fatalf("the stream did not end with the run: %q", rest)
	}
	request, _ = http.NewRequest("GET", server.URL+publicRoot+"/v1/runs/"+run+"/events?stream=1", nil)
	request.Header.Set(auth[0], auth[1])
	request.Header.Set("Last-Event-ID", "999999")
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	response, err = http.DefaultClient.Do(request.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if raw, err := io.ReadAll(response.Body); err != nil || strings.Contains(string(raw), "data:") {
		t.Fatal(string(raw), err)
	}
}

func heads(pairs ...string) http.Header {
	out := http.Header{}
	for index := 0; index+1 < len(pairs); index += 2 {
		out.Set(pairs[index], pairs[index+1])
	}
	return out
}

func TestWebhookSignatures(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	body := []byte(`{"action":"opened","issue":{"number":42}}`)
	hexOf := func(key string, data ...string) string {
		return hex.EncodeToString(sign([]byte(key), []byte(strings.Join(data, ""))))
	}
	stamp := func(offset int64) string { return fmt.Sprint(now.Unix() + offset) }
	good := hexOf(webhookSecret, string(body))
	check := func(name string, ok bool, part, scheme, header, secret string, body []byte, headers http.Header) {
		t.Helper()
		_, reason := verifySignature(scheme, header, secret, body, headers, now)
		if (reason == "") != ok || !strings.Contains(reason, part) {
			t.Errorf("%s: %q", name, reason)
		}
	}
	check("prefix", true, "", schemeHMAC, "", webhookSecret, body, heads("X-Hub-Signature-256", "sha256="+good))
	check("upper case", true, "", schemeHMAC, "", webhookSecret, body, heads("X-Hub-Signature-256", strings.ToUpper(good)))
	check("base64", true, "", schemeHMAC, "X-Signature", webhookSecret, body, heads("X-Signature", base64.StdEncoding.EncodeToString(sign([]byte(webhookSecret), body))))
	check("base64url", true, "", schemeHMAC, "X-Signature", webhookSecret, body, heads("X-Signature", base64.RawURLEncoding.EncodeToString(sign([]byte(webhookSecret), body))))
	check("missing", false, "missing", schemeHMAC, "", webhookSecret, body, heads())
	check("malformed", false, "digest", schemeHMAC, "", webhookSecret, body, heads("X-Hub-Signature-256", "sha256=abc"))
	check("other body", false, "agree", schemeHMAC, "", webhookSecret, []byte("{}"), heads("X-Hub-Signature-256", "sha256="+good))
	check("other secret", false, "agree", schemeHMAC, "", "a-different-secret-value", body, heads("X-Hub-Signature-256", "sha256="+good))

	t1 := stamp(-60)
	signature := hexOf(webhookSecret, t1, ".", string(body))
	check("stripe", true, "", schemeStripe, "", webhookSecret, body, heads("Stripe-Signature", "t="+t1+",v1="+strings.Repeat("0", 64)+",v1="+signature+",v0=x"))
	check("stripe without the time", false, "agree", schemeStripe, "", webhookSecret, body, heads("Stripe-Signature", "t="+t1+",v1="+good))
	old := stamp(-301)
	check("stripe old", false, "timestamp", schemeStripe, "", webhookSecret, body, heads("Stripe-Signature", "t="+old+",v1="+hexOf(webhookSecret, old, ".", string(body))))
	check("stripe no time", false, "timestamp", schemeStripe, "", webhookSecret, body, heads("Stripe-Signature", "v1="+signature))

	key := "standard-webhooks-key-bytes-000"
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte(key))
	t2 := stamp(30)
	sent := base64.StdEncoding.EncodeToString(sign([]byte(key), []byte("msg_1."+t2+"."+string(body))))
	check("standard", true, "", schemeStandard, "", secret, body, heads("webhook-id", "msg_1", "webhook-timestamp", t2, "webhook-signature", "v1,AAAA v1,"+sent))
	check("standard other id", false, "agree", schemeStandard, "", secret, body, heads("webhook-id", "msg_2", "webhook-timestamp", t2, "webhook-signature", "v1,"+sent))
	check("standard other secret", false, "agree", schemeStandard, "", webhookSecret, body, heads("webhook-id", "msg_1", "webhook-timestamp", t2, "webhook-signature", "v1,"+sent))
	check("standard old", false, "timestamp", schemeStandard, "", secret, body, heads("webhook-id", "msg_1", "webhook-timestamp", stamp(-400), "webhook-signature", "v1,"+sent))
	check("standard no id", false, "necessary", schemeStandard, "", secret, body, heads("webhook-timestamp", t2, "webhook-signature", "v1,"+sent))
}

func TestWebhookDelivery(t *testing.T) {
	b := newBench(t)
	id := b.workflow(plainGraph)
	b.wantError(400, "scheme must be", "PUT", "/webhooks/"+id, map[string]any{"scheme": "md5"})
	b.wantError(400, "16 characters", "PUT", "/webhooks/"+id, map[string]any{"scheme": "stripe", "secret": "short"})
	b.wantError(400, "letters, digits", "PUT", "/webhooks/"+id, map[string]any{"scheme": "hmac-sha256", "header": "Bad Header"})
	b.call(404, "PUT", "/webhooks/nope", map[string]any{"scheme": "stripe"})
	made := b.call(200, "PUT", "/webhooks/"+id, map[string]any{"scheme": "hmac-sha256", "secret": webhookSecret})
	hook := strings.TrimPrefix(at(made, "item", "path").(string), "/switchyard/api")
	if _, shown := made["secret"]; shown || at(made, "item", "header") != "X-Hub-Signature-256" || b.databaseHolds(webhookSecret) {
		t.Fatal(made)
	}
	body := []byte(`{"action":"opened","issue":{"number":42}}`)
	signature := "sha256=" + hex.EncodeToString(sign([]byte(webhookSecret), body))
	answer := b.publicCall(202, "POST", hook, body, "X-Hub-Signature-256", signature, "X-GitHub-Event", "issues", "Content-Type", "application/json", "Cookie", "a=b", "X-Forwarded-For", "10.0.0.1")
	run := at(b.call(200, "GET", "/runs/"+answer["id"].(string), nil), "run")
	if at(run, "input", "body", "issue", "number") != 42.0 || at(run, "input", "text") != string(body) || at(run, "input", "webhook") != "Test workflow" ||
		encode(at(run, "input", "headers")) != `{"content-type":"application/json","x-github-event":"issues"}` || at(run, "trigger") != "webhook" {
		t.Fatal(run)
	}
	if list := b.call(200, "GET", "/webhooks", nil); at(list, "webhooks", 0, "lastReceivedAt") == nil || strings.Contains(encode(list), webhookSecret) {
		t.Fatal(list)
	}
	count := func() int { return len(at(b.call(200, "GET", "/runs", nil), "runs").([]any)) }
	before := count()
	for _, attempt := range []struct {
		path   string
		body   []byte
		header string
	}{{hook, body, "sha256=" + strings.Repeat("0", 64)}, {hook, []byte("{}"), signature}, {hook, body, ""}, {"/v1/hooks/" + core.NewID(), body, signature}, {"/v1/hooks/abc", body, signature}} {
		if answer := b.publicCall(401, "POST", attempt.path, attempt.body, "X-Hub-Signature-256", attempt.header); message(answer) != webhookRefused {
			t.Fatal(answer)
		}
	}
	b.publicCall(413, "POST", hook, bytes.Repeat([]byte("a"), 256*1024+1))
	if count() != before {
		t.Fatal("a refused request started a run")
	}

	renewed := b.call(200, "PUT", "/webhooks/"+id, map[string]any{"scheme": "standard", "secret": ""})
	secret := renewed["secret"].(string)
	if !strings.HasPrefix(secret, "whsec_") || at(renewed, "item", "id") != at(made, "item", "id") || at(renewed, "item", "header") != nil {
		t.Fatal(renewed)
	}
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	deliver := func(message string) any {
		now := fmt.Sprint(time.Now().Unix())
		sent := base64.StdEncoding.EncodeToString(sign(key, []byte(message+"."+now+"."+string(body))))
		return b.publicCall(202, "POST", hook, body, "webhook-id", message, "webhook-timestamp", now, "webhook-signature", "v1,"+sent)["id"]
	}
	first, repeat, other := deliver("msg_1"), deliver("msg_1"), deliver("msg_2")
	if first != repeat || first == other || count() != before+2 {
		t.Fatal("a repeated delivery started a run", first, repeat, other)
	}
	if kept := b.call(200, "PUT", "/webhooks/"+id, map[string]any{"scheme": "standard"}); kept["secret"] != nil {
		t.Fatal(kept)
	}
	deliver("msg_3")
	hookID := at(made, "item", "id").(string)
	b.call(200, "DELETE", "/webhooks/"+id, nil)
	if stored, _ := b.keys.Get(webhookAccount(hookID)); stored != "" {
		t.Fatal("the signing secret stayed in the keychain")
	}
	b.publicCall(401, "POST", hook, body, "X-Hub-Signature-256", signature)
}

func TestSDKClients(t *testing.T) {
	sdk := os.Getenv("SWITCHYARD_SDK")
	if sdk == "" {
		t.Skip("set SWITCHYARD_SDK to the sdk folder of Switchyard")
	}
	b := newBench(t)
	b.workflow(approvalGraph)
	key := strings.TrimPrefix(b.key()[1], "Bearer ")
	mux := http.NewServeMux()
	mux.Handle(publicRoot+"/", b.svc.Public())
	server := httptest.NewServer(mux)
	defer server.Close()
	b.svc.Start()
	scripts := map[string][]string{
		"python3": {"-c", `import sys
sys.path.insert(0, sys.argv[1] + "/python")
from switchyard_client import Switchyard
c = Switchyard(api_key=sys.argv[3], base_url=sys.argv[2])
w = c.list_workflows()[0]
r = c.run(w["id"], "hello")
c.approve(r["id"], r["approvals"][0]["nodeId"], "Good")
kinds = [e["type"] for e in c.stream_events(r["id"])]
print(r["status"], kinds[-1], c.get_run(r["id"])["output"]["text"])
`, sdk, server.URL + "/switchyard", key},
		"node": {"--experimental-strip-types", "--no-warnings", "--input-type=module-typescript", "-e", `
const { Switchyard } = await import(process.argv[1] + '/typescript/src/index.ts');
const c = new Switchyard({ baseUrl: process.argv[2], apiKey: process.argv[3] });
const [w] = await c.listWorkflows();
const r = await c.run(w.id, 'hello');
if (r.status !== 'waiting') throw new Error(JSON.stringify(r));
await c.approve(r.id, r.approvals[0].nodeId, 'Good');
const kinds = [];
for await (const e of c.streamEvents(r.id)) kinds.push(e.type);
console.log(r.status, kinds.at(-1), (await c.getRun(r.id)).output.text);
`, sdk, server.URL + "/switchyard", key},
	}
	for name, args := range scripts {
		out, err := exec.Command(name, args...).CombinedOutput()
		t.Logf("%s: %s", name, out)
		if err != nil || strings.TrimSpace(string(out)) != "waiting run.completed hello approved:Good" {
			t.Errorf("%s: %v", name, err)
		}
	}
}
