use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::mpsc::{channel, Receiver};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

use serde_json::{json, Value};

const TOKEN: &str = "spndr_run_0123456789abcdefghij";

struct Engine {
    child: Child,
    stdin: Option<ChildStdin>,
    lines: Receiver<Value>,
}

impl Engine {
    fn start(request: &Value) -> Engine {
        let mut child = Command::new(env!("CARGO_BIN_EXE_spndr-engine"))
            .arg("run")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::inherit())
            .spawn()
            .unwrap();
        let mut stdin = child.stdin.take().unwrap();
        writeln!(stdin, "{request}").unwrap();
        let stdout = child.stdout.take().unwrap();
        let (sender, lines) = channel();
        thread::spawn(move || {
            for line in BufReader::new(stdout).lines().map_while(Result::ok) {
                let value = serde_json::from_str(&line).expect("each line is JSON");
                if sender.send(value).is_err() {
                    break;
                }
            }
        });
        Engine {
            child,
            stdin: Some(stdin),
            lines,
        }
    }

    fn next(&self) -> Option<Value> {
        self.lines.recv_timeout(Duration::from_secs(30)).ok()
    }

    fn wait_for(&self, kind: &str) -> Value {
        while let Some(line) = self.next() {
            if line["event"]["type"] == kind {
                return line["event"].clone();
            }
        }
        panic!("no {kind} event");
    }

    fn finish(mut self) -> (Vec<Value>, Value) {
        let mut events = Vec::new();
        while let Some(line) = self.next() {
            if line["type"] == "result" {
                let status = self.child.wait().unwrap();
                assert!(status.success());
                assert!(self.lines.recv_timeout(Duration::from_secs(5)).is_err());
                return (events, line);
            }
            events.push(line["event"].clone());
        }
        panic!("no result line");
    }
}

fn ask(command: &str, request: &Value) -> Value {
    let mut child = Command::new(env!("CARGO_BIN_EXE_spndr-engine"))
        .arg(command)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    writeln!(child.stdin.take().unwrap(), "{request}").unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success());
    serde_json::from_slice(&output.stdout).unwrap()
}

type Seen = Arc<Mutex<Vec<(String, Value)>>>;

fn serve(handler: impl Fn(&str, &Value, &mut TcpStream) + Send + 'static) -> (String, Seen) {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let seen: Seen = Arc::new(Mutex::new(Vec::new()));
    let record = seen.clone();
    thread::spawn(move || {
        for mut stream in listener.incoming().flatten() {
            let mut reader = BufReader::new(stream.try_clone().unwrap());
            let mut head = String::new();
            let mut length = 0usize;
            loop {
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap_or(0) == 0 || line == "\r\n" {
                    break;
                }
                if let Some(value) = line.to_lowercase().strip_prefix("content-length:") {
                    length = value.trim().parse().unwrap_or(0);
                }
                head.push_str(&line);
            }
            let mut raw = vec![0u8; length];
            let _ = reader.read_exact(&mut raw);
            let body = serde_json::from_slice(&raw).unwrap_or(Value::Null);
            record.lock().unwrap().push((head.clone(), body));
            let known = record.lock().unwrap();
            let body = known.last().unwrap().1.clone();
            drop(known);
            handler(&head, &body, &mut stream);
        }
    });
    (url, seen)
}

fn reply(stream: &mut TcpStream, status: u16, kind: &str, body: &str) {
    let _ = write!(
        stream,
        "HTTP/1.1 {status} X\r\ncontent-type: {kind}\r\ncontent-length: {}\r\nconnection: close\r\n\r\n{body}",
        body.len()
    );
}

fn sse(chunks: &[Value]) -> String {
    chunks
        .iter()
        .map(|chunk| format!("data: {chunk}\n\n"))
        .collect()
}

fn answer(head: &str, text: &str) -> String {
    if head.contains("/v1/messages") {
        return sse(&[
            json!({ "type": "message_start", "message": { "usage": { "input_tokens": 7 } } }),
            json!({ "type": "content_block_start", "index": 0, "content_block": { "type": "text", "text": "" } }),
            json!({ "type": "content_block_delta", "index": 0, "delta": { "type": "text_delta", "text": text } }),
            json!({ "type": "content_block_stop", "index": 0 }),
            json!({ "type": "message_delta", "usage": { "output_tokens": 3 } }),
            json!({ "type": "message_stop" }),
        ]);
    }
    if head.contains("streamGenerateContent") {
        return sse(&[
            json!({ "candidates": [{ "content": { "parts": [{ "text": text }] } }], "usageMetadata": { "promptTokenCount": 7, "candidatesTokenCount": 3 } }),
        ]);
    }
    sse(&[
        json!({ "choices": [{ "delta": { "content": text } }] }),
        json!({ "choices": [], "usage": { "prompt_tokens": 7, "completion_tokens": 3 } }),
    ])
}

fn models(text: &'static str) -> (String, Seen) {
    serve(move |head, _, stream| reply(stream, 200, "text/event-stream", &answer(head, text)))
}

fn node(id: &str, kind: &str, config: Value) -> Value {
    json!({ "id": id, "name": id, "type": kind, "position": { "x": 0, "y": 0 }, "config": config })
}

fn chain(middle: Vec<Value>) -> Value {
    let mut nodes = vec![node("start", "trigger", json!({}))];
    nodes.extend(middle);
    let edges: Vec<Value> = nodes
        .windows(2)
        .enumerate()
        .map(|(i, pair)| json!({ "id": format!("e{i}"), "source": pair[0]["id"], "target": pair[1]["id"] }))
        .collect();
    json!({ "nodes": nodes, "edges": edges, "state": {} })
}

fn request(graph: Value) -> Value {
    json!({
        "graph": graph, "input": { "text": "hi" }, "vars": {}, "snapshot": null, "seed": 3,
        "example": false, "approvals": [], "workflows": {}, "models": {},
        "tools": { "custom": [], "mcp": [] }, "connections": {},
        "net": { "allowPrivate": false }, "code": { "enabled": false }
    })
}

fn model(kind: &str, url: &str) -> Value {
    json!({ "kind": kind, "baseUrl": url, "token": TOKEN, "defaultModel": "test-model" })
}

fn kinds(events: &[Value]) -> Vec<&str> {
    events.iter().filter_map(|e| e["type"].as_str()).collect()
}

#[test]
fn a_run_calls_each_kind_of_provider_with_the_run_token() {
    for (provider, kind, path, header) in [
        (
            "anthropic",
            "anthropic",
            "/v1/messages",
            "x-api-key: spndr_run_",
        ),
        (
            "gemini",
            "gemini",
            "/v1beta/models/test-model:streamGenerateContent?alt=sse",
            "x-goog-api-key: spndr_run_",
        ),
        (
            "groq",
            "openai",
            "/openai/v1/chat/completions",
            "authorization: bearer spndr_run_",
        ),
    ] {
        let (url, seen) = models("Hello");
        let base = if kind == "openai" {
            format!("{url}/openai/v1")
        } else {
            url
        };
        let mut job = request(chain(vec![
            node("write", "agent", json!({ "model": provider })),
            node(
                "out",
                "output",
                json!({ "template": "{{ nodes.write.output.text }}!" }),
            ),
        ]));
        job["models"][provider] = model(kind, &base);
        let (events, result) = Engine::start(&job).finish();
        assert_eq!(result["status"], "succeeded", "{result}");
        assert_eq!(result["output"], json!("Hello!"));
        assert_eq!(result["error"], Value::Null);
        assert_eq!(result["tokens"], json!(10));
        assert_eq!(result["snapshot"]["nodes"]["write"]["status"], "done");
        assert_eq!(kinds(&events)[0], "run.started");
        assert_eq!(*kinds(&events).last().unwrap(), "run.completed");
        assert!(events.iter().all(|e| e["t"].is_i64()));
        let token = events.iter().find(|e| e["type"] == "node.token").unwrap();
        assert_eq!(token["text"], "Hello");
        let seen = seen.lock().unwrap();
        assert!(
            seen[0].0.starts_with(&format!("POST {path} ")),
            "{}",
            seen[0].0
        );
        assert!(seen[0].0.to_lowercase().contains(header));
    }
}

#[test]
fn a_model_address_on_this_computer_does_not_open_other_private_hosts() {
    let (url, _) = models("Hello");
    let (other, seen) = serve(|_, _, stream| reply(stream, 200, "application/json", "{}"));
    let mut job = request(chain(vec![
        node("write", "agent", json!({ "model": "openai" })),
        node("call", "http", json!({ "url": other, "retries": 0 })),
    ]));
    job["models"]["openai"] = model("openai", &url);
    let (_, result) = Engine::start(&job).finish();
    assert_eq!(result["status"], "failed");
    assert!(result["error"]
        .as_str()
        .unwrap()
        .contains("does not call private addresses"));
    assert_eq!(result["snapshot"]["nodes"]["write"]["status"], "done");
    assert!(seen.lock().unwrap().is_empty());
}

#[test]
fn a_cancel_line_and_the_end_of_the_input_stop_a_held_model_call() {
    for by_line in [true, false] {
        let (url, seen) = serve(|_, _, _| thread::sleep(Duration::from_secs(60)));
        let mut job = request(chain(vec![node(
            "write",
            "agent",
            json!({ "model": "openai" }),
        )]));
        job["models"]["openai"] = model("openai", &url);
        let mut engine = Engine::start(&job);
        assert_eq!(engine.wait_for("node.started")["nodeId"], "start");
        let limit = Instant::now() + Duration::from_secs(10);
        while seen.lock().unwrap().is_empty() {
            assert!(Instant::now() < limit, "the model got no request");
            thread::sleep(Duration::from_millis(10));
        }
        let stopped = Instant::now();
        if by_line {
            let stdin = engine.stdin.as_mut().unwrap();
            writeln!(stdin, "{{\"type\":\"cancel\"}}").unwrap();
        } else {
            engine.stdin = None;
        }
        let (events, result) = engine.finish();
        assert!(stopped.elapsed() < Duration::from_secs(5));
        assert_eq!(result["status"], "cancelled");
        assert_eq!(result["error"], Value::Null);
        let last = events.last().unwrap();
        assert_eq!(last["type"], "run.completed");
        assert_eq!(last["status"], "cancelled");
        assert!(!kinds(&events).contains(&"node.failed"));
    }
}

#[test]
fn an_approval_stops_the_run_and_the_snapshot_continues_it() {
    let graph = chain(vec![
        node("check", "approval", json!({ "message": "Send it?" })),
        node(
            "out",
            "output",
            json!({ "template": "{{ $input.text }} sent" }),
        ),
    ]);
    let mut job = request(graph);
    let (events, first) = Engine::start(&job).finish();
    assert_eq!(first["status"], "waiting");
    assert_eq!(first["snapshot"]["nodes"]["check"]["status"], "waiting");
    let waiting = events.iter().find(|e| e["type"] == "node.waiting").unwrap();
    assert_eq!(waiting["message"], "Send it?");

    job["snapshot"] = first["snapshot"].clone();
    job["approvals"] =
        json!([{ "nodeId": "check", "decision": "approved", "comment": "", "iteration": 0 }]);
    let (events, second) = Engine::start(&job).finish();
    assert_eq!(second["status"], "succeeded", "{second}");
    assert_eq!(second["output"], json!("hi sent"));
    assert_eq!(events[0]["resumed"], json!(true));
}

#[test]
fn a_refusal_of_the_proxy_fails_the_run_one_time() {
    let (url, seen) = serve(|_, _, stream| {
        let body = json!({ "error": { "type": "spend_cap_exceeded", "message": "The daily cap is 1 dollar." } });
        reply(stream, 402, "application/json", &body.to_string());
    });
    let mut job = request(chain(vec![node(
        "write",
        "agent",
        json!({ "model": "openai", "retries": 3 }),
    )]));
    job["models"]["openai"] = model("openai", &url);
    let (_, result) = Engine::start(&job).finish();
    assert_eq!(result["status"], "failed");
    assert!(result["error"]
        .as_str()
        .unwrap()
        .contains("The daily cap is 1 dollar."));
    assert_eq!(seen.lock().unwrap().len(), 1);
}

#[test]
fn secrets_and_the_run_token_do_not_go_out() {
    let (url, _) = serve(|head, _, stream| {
        let secret = head
            .lines()
            .find_map(|line| line.strip_prefix("authorization: Basic "))
            .unwrap_or("none");
        let body = json!({ "saw": secret, "plain": "crm-secret-1234", "token": TOKEN });
        reply(stream, 200, "application/json", &body.to_string());
    });
    let host = url.trim_start_matches("http://").to_string();
    let mut job = request(chain(vec![
        node("call", "http", json!({ "url": url, "connectionId": "c1" })),
        node(
            "out",
            "output",
            json!({ "template": "{{ nodes.call.output.body }}" }),
        ),
    ]));
    job["net"]["allowPrivate"] = json!(true);
    job["connections"]["c1"] = json!({ "name": "crm", "kind": "basic", "host": host, "param": "user", "secret": "crm-secret-1234" });
    job["models"]["openai"] = model("openai", "http://127.0.0.1:1");
    let (events, result) = Engine::start(&job).finish();
    assert_eq!(result["status"], "succeeded", "{result}");
    assert_eq!(
        result["output"],
        json!({ "saw": "[redacted]", "plain": "[redacted]", "token": "[redacted]" })
    );
    let all = format!("{events:?}{result}");
    for secret in ["crm-secret", "dXNlcjpjcm0t", "spndr_run_"] {
        assert!(!all.contains(secret), "{secret} is in {all}");
    }
}

#[cfg(unix)]
fn code_dirs(name: &str) -> (std::path::PathBuf, Value) {
    let dir = std::env::temp_dir().join(format!("spndr-engine-{}-{name}", std::process::id()));
    let settings =
        json!({ "enabled": true, "workDir": dir.join("work"), "cacheDir": dir.join("cache") });
    (dir, settings)
}

#[cfg(unix)]
#[test]
fn a_code_node_runs_with_its_secrets_and_can_be_cancelled() {
    let (dir, settings) = code_dirs("run");
    let code = "import os\n\ndef main(ctx):\n    print('key ' + os.environ['KEY'])\n    ctx.stream('work')\n    return {'url': os.environ['LLM_BASE_URL'], 'size': len(os.environ['LLM']), 'home': 'SPNDR_TEST' in os.environ}\n";
    let mut job = request(chain(vec![node(
        "work",
        "code",
        json!({ "code": code, "secrets": [
            { "name": "KEY", "kind": "connection", "id": "c1" },
            { "name": "LLM", "kind": "model", "id": "openai" }
        ] }),
    )]));
    job["connections"]["c1"] = json!({ "name": "crm", "kind": "bearer", "host": "crm.example.com", "secret": "crm-secret-1234" });
    job["models"]["openai"] = model("openai", "http://127.0.0.1:8787/openai/v1");

    let (_, off) = Engine::start(&job).finish();
    assert_eq!(off["status"], "failed");
    assert!(off["error"]
        .as_str()
        .unwrap()
        .contains("Code nodes are off."));

    job["code"] = settings.clone();
    let (events, result) = Engine::start(&job).finish();
    assert_eq!(result["status"], "succeeded", "{result}");
    assert_eq!(
        result["snapshot"]["nodes"]["work"]["output"],
        json!({ "url": "http://127.0.0.1:8787/openai/v1", "size": TOKEN.len(), "home": false })
    );
    let log = events.iter().find(|e| e["type"] == "node.log").unwrap();
    assert_eq!(log["text"], "key [redacted]");
    assert!(events
        .iter()
        .any(|e| e["type"] == "node.token" && e["text"] == "work"));

    let marker = dir.join("marker");
    let slow = format!(
        "import time\n\ndef main(ctx):\n    print('ready')\n    time.sleep(6)\n    open({:?}, 'w').close()\n    return 1\n",
        marker.to_str().unwrap()
    );
    let mut job = request(chain(vec![node("work", "code", json!({ "code": slow }))]));
    job["code"] = settings;
    let mut engine = Engine::start(&job);
    engine.wait_for("node.log");
    engine.stdin = None;
    let started = Instant::now();
    let (_, result) = engine.finish();
    assert_eq!(result["status"], "cancelled");
    assert!(started.elapsed() < Duration::from_secs(4));
    let left = std::fs::read_dir(dir.join("work")).map_or(0, |list| list.count());
    assert_eq!(left, 0);
    let _ = std::fs::remove_dir_all(&dir);
}

#[test]
fn a_custom_tool_an_mcp_tool_and_a_sub_workflow_run() {
    let (url, _) = serve(|head, body, stream| {
        let result = match body["method"].as_str() {
            Some("tools/call") => json!({ "content": [{ "type": "text", "text": "from mcp" }] }),
            _ => json!({}),
        };
        let out = if head.starts_with("POST /mcp") {
            json!({ "jsonrpc": "2.0", "id": body["id"], "result": result })
        } else {
            json!({ "path": head.split(' ').nth(1) })
        };
        reply(stream, 200, "application/json", &out.to_string());
    });
    let mut job = request(chain(vec![
        node(
            "ticket",
            "tool",
            json!({ "tool": "tickets.get", "args": { "id": "{{ $input.text }}" } }),
        ),
        node(
            "remote",
            "tool",
            json!({ "tool": "docs.search", "args": {} }),
        ),
        node("child", "subworkflow", json!({ "workflowId": "w2" })),
        node(
            "out",
            "output",
            json!({ "template": "{{ nodes.ticket.output.body.path }} {{ nodes.remote.output.text }} {{ nodes.child.output }}" }),
        ),
    ]));
    job["net"]["allowPrivate"] = json!(true);
    job["tools"]["custom"] = json!([{
        "name": "tickets.get", "description": "", "method": "GET", "url": format!("{url}/t/{{{{ args.id }}}}"),
        "parameters": { "type": "object", "properties": { "id": { "type": "string" } } }, "headers": {}, "body": "", "connectionId": null
    }]);
    job["tools"]["mcp"] = json!([{
        "id": "m1", "name": "docs", "url": format!("{url}/mcp"), "connectionId": null,
        "tools": [{ "name": "search", "description": "", "inputSchema": { "type": "object" } }]
    }]);
    job["workflows"]["w2"] = chain(vec![node(
        "done",
        "output",
        json!({ "template": "child {{ $input.text }}" }),
    )]);
    let (_, result) = Engine::start(&job).finish();
    assert_eq!(result["status"], "succeeded", "{result}");
    assert_eq!(result["output"], json!("/t/hi from mcp child hi"));
}

#[test]
fn an_example_uses_the_simulated_model_and_the_faults() {
    let graph = chain(vec![node("write", "agent", json!({ "retries": 1 }))]);
    let mut job = request(graph);
    job["chaos"] = json!({ "failureRate": 0.9, "malformedRate": 0, "latencyMs": [0, 0] });
    let (events, refused) = Engine::start(&job).finish();
    assert_eq!(refused["status"], "failed");
    assert!(refused["error"].as_str().unwrap().contains("has no model"));
    assert_eq!(kinds(&events), vec!["run.completed"]);

    job["example"] = json!(true);
    let first = Engine::start(&job).finish();
    let second = Engine::start(&job).finish();
    assert!(kinds(&first.0).contains(&"node.retrying"));
    assert_eq!(first.1["status"], second.1["status"]);
}

#[test]
fn a_request_that_is_not_correct_gives_a_result() {
    let (events, result) = Engine::start(&json!("x")).finish();
    assert_eq!(result["status"], "failed");
    assert_eq!(events[0]["status"], "failed");
}

#[test]
fn check_gives_the_complete_graph_or_the_problem() {
    let graph = chain(vec![node("write", "agent", json!({ "model": "openai" }))]);
    let good = ask("check", &json!({ "graph": graph, "example": false }));
    assert_eq!(good["ok"], json!(true));
    assert_eq!(good["warnings"], json!([]));
    assert_eq!(good["graph"]["nodes"][1]["config"]["retries"], json!(2));

    let graph = chain(vec![node(
        "write",
        "agent",
        json!({ "model": "openai", "maxTurns": 26 }),
    )]);
    assert_eq!(
        ask("check", &json!({ "graph": graph })),
        json!({ "ok": false, "error": "The node \"write\": \"maxTurns\" cannot be more than 25.", "nodeId": "write" })
    );
}

#[test]
fn mcp_list_gives_the_tools_or_the_error() {
    let (url, _) = serve(|_, body, stream| {
        let tools = json!([{ "name": "search", "description": "Find crm-secret-1234", "inputSchema": { "type": "object" } }]);
        let out = json!({ "jsonrpc": "2.0", "id": body["id"], "result": { "tools": tools } });
        reply(stream, 200, "application/json", &out.to_string());
    });
    let host = url.trim_start_matches("http://");
    let mut question = json!({
        "url": url, "net": { "allowPrivate": true },
        "connection": { "name": "crm", "kind": "bearer", "host": host, "secret": "crm-secret-1234" }
    });
    let good = ask("mcp-list", &question);
    assert_eq!(good["ok"], json!(true), "{good}");
    assert_eq!(good["tools"][0]["name"], "search");
    assert_eq!(good["tools"][0]["description"], "Find [redacted]");
    question["net"]["allowPrivate"] = json!(false);
    question["connection"] = Value::Null;
    let bad = ask("mcp-list", &question);
    assert_eq!(bad["ok"], json!(false));
    assert!(bad["error"].as_str().unwrap().contains("private addresses"));
}

#[test]
fn version_and_an_unknown_command() {
    let run = |arg: &str| {
        Command::new(env!("CARGO_BIN_EXE_spndr-engine"))
            .arg(arg)
            .output()
            .unwrap()
    };
    assert_eq!(run("version").stdout, b"spndr-engine 2.0.0\n");
    assert_eq!(run("dance").status.code(), Some(2));
}
