#![cfg(unix)]

use std::collections::BTreeMap;
use std::path::PathBuf;
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::{Duration, Instant};

use serde_json::json;
use switchyard_runner::config::Config;
use switchyard_runner::exec::Event;
use switchyard_runner::packages::{cache_key, valid_package};
use switchyard_runner::run::{run, run_with, typescript_ready, RunRequest, RunResponse};

static NEXT: AtomicU32 = AtomicU32::new(0);

fn is_root() -> bool {
    unsafe { libc::geteuid() == 0 }
}

fn scratch(name: &str) -> PathBuf {
    let dir = std::env::temp_dir().join(format!(
        "switchyard-runner-{}-{}-{name}",
        std::process::id(),
        NEXT.fetch_add(1, Ordering::Relaxed)
    ));
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

fn config() -> Config {
    Config {
        work_dir: scratch("work"),
        cache_dir: scratch("cache"),
        uid_base: is_root().then_some(23000 + 10 * NEXT.fetch_add(1, Ordering::Relaxed)),
        python: "python3".into(),
        node: "node".into(),
        npm: "npm".into(),
        install_timeout: Duration::from_secs(120),
        max_output_bytes: 64 * 1024,
        max_log_bytes: 16 * 1024,
    }
}

fn request(code: &str) -> RunRequest {
    RunRequest {
        language: "python".into(),
        code: code.into(),
        packages: vec![],
        context: json!({ "input": { "text": "hello" }, "state": {}, "vars": {}, "nodes": {} }),
        timeout_ms: 20_000,
        memory_mb: 256,
        env: BTreeMap::new(),
    }
}

fn go(code: &str) -> RunResponse {
    run(&config(), 0, &request(code))
}

#[test]
fn the_runner_gives_the_value_that_main_returns_and_the_printed_lines() {
    let response = go("import sys\n\ndef main(ctx):\n    print('one')\n    print('two', file=sys.stderr)\n    return {'text': ctx['input']['text'].upper()}\n");
    assert_eq!(response.error, None);
    assert!(response.ok);
    assert_eq!(response.output, Some(json!({ "text": "HELLO" })));
    let lines: Vec<(&str, &str)> = response
        .logs
        .iter()
        .map(|log| (log.stream.as_str(), log.text.as_str()))
        .collect();
    assert!(lines.contains(&("stdout", "one")));
    assert!(lines.contains(&("stderr", "two")));
}

#[test]
fn the_runner_accepts_an_async_main() {
    let response = go(
        "import asyncio\n\nasync def main(ctx):\n    await asyncio.sleep(0)\n    return [1, 2]\n",
    );
    assert_eq!(response.output, Some(json!([1, 2])));
}

#[test]
fn an_error_in_the_code_gives_the_error_and_the_traceback() {
    let response = go("def main(ctx):\n    return 1 / 0\n");
    assert!(!response.ok);
    assert!(!response.retryable);
    assert_eq!(
        response.error.as_deref(),
        Some("ZeroDivisionError: division by zero")
    );
    assert!(response
        .logs
        .iter()
        .any(|log| log.stream == "stderr" && log.text.starts_with("Traceback")));
}

#[test]
fn code_without_main_and_a_value_that_is_not_json_are_errors() {
    assert_eq!(
        go("x = 1\n").error.as_deref(),
        Some("The code has no function with the name main.")
    );
    let response = go("def main(ctx):\n    return {1, 2}\n");
    assert!(response
        .error
        .as_deref()
        .unwrap()
        .starts_with("The value that main returned cannot be JSON."));
}

#[test]
fn the_time_limit_stops_the_code_and_its_child_processes() {
    let mut slow = request(
        "import subprocess, time\n\ndef main(ctx):\n    subprocess.Popen(['sleep', '30'])\n    while True:\n        time.sleep(0.05)\n",
    );
    slow.timeout_ms = 1000;
    let started = Instant::now();
    let response = run(&config(), 0, &slow);
    assert_eq!(
        response.error.as_deref(),
        Some("The code ran longer than 1 seconds.")
    );
    assert!(started.elapsed() < Duration::from_secs(8));
}

#[test]
fn the_memory_limit_stops_a_large_allocation() {
    let mut hungry =
        request("def main(ctx):\n    data = bytearray(900 * 1024 * 1024)\n    return len(data)\n");
    hungry.memory_mb = 128;
    let response = run(&config(), 0, &hungry);
    assert!(!response.ok);
    let error = response.error.unwrap();
    assert!(
        error.starts_with("MemoryError") || error.contains("more than 128 MB of memory"),
        "{error}"
    );
}

#[test]
fn an_output_that_is_too_large_is_an_error() {
    let response = go("def main(ctx):\n    return 'x' * 200000\n");
    assert_eq!(
        response.error.as_deref(),
        Some("The output is larger than 64 KB.")
    );
}

#[test]
fn the_code_gets_only_the_environment_of_the_request() {
    std::env::set_var("RUNNER_TEST_HOST_SECRET", "do-not-leak");
    let mut with_env = request(
        "import os\n\ndef main(ctx):\n    return {'mine': os.environ.get('MY_API_KEY'), 'host': os.environ.get('RUNNER_TEST_HOST_SECRET'), 'token': os.environ.get('CODE_RUNNER_TOKEN')}\n",
    );
    with_env.env.insert("MY_API_KEY".into(), "abc".into());
    let response = run(&config(), 0, &with_env);
    assert_eq!(
        response.output,
        Some(json!({ "mine": "abc", "host": null, "token": null }))
    );

    let mut reserved = request("def main(ctx):\n    return 1\n");
    reserved.env.insert("LD_PRELOAD".into(), "/tmp/x.so".into());
    assert_eq!(
        run(&config(), 0, &reserved).error.as_deref(),
        Some("\"LD_PRELOAD\" is not a correct name for an environment variable.")
    );
}

#[test]
fn a_language_that_is_not_supported_is_an_error() {
    let mut other = request("puts 1");
    other.language = "ruby".into();
    assert_eq!(
        run(&config(), 0, &other).error.as_deref(),
        Some("The code runner does not support the language \"ruby\".")
    );
}

#[test]
fn package_names_are_checked() {
    assert!(valid_package("python", "langchain"));
    assert!(valid_package("python", "langchain-core[all]>=0.3,<0.4"));
    assert!(!valid_package("python", "--index-url=http://x"));
    assert!(!valid_package("python", "git+https://example.com/x.git"));
    assert!(!valid_package("python", "../x"));
    assert!(!valid_package("python", "a b"));
    assert!(!valid_package("python", "a;b"));
    assert_eq!(
        cache_key("python", &["b".into(), "a".into()]),
        cache_key("python", &["a".into(), "b".into(), "a".into()])
    );
    assert_ne!(
        cache_key("python", &["a".into()]),
        cache_key("python", &["a".into(), "b".into()])
    );

    let mut bad = request("def main(ctx):\n    return 1\n");
    bad.packages = vec!["-r/etc/passwd".into()];
    assert_eq!(
        run(&config(), 0, &bad).error.as_deref(),
        Some("The package \"-r/etc/passwd\" is not a correct package name.")
    );
}

fn make_wheel(dir: &std::path::Path) {
    let script = r#"
import sys, zipfile
path = sys.argv[1] + "/tinypkg-1.0-py3-none-any.whl"
with zipfile.ZipFile(path, "w") as wheel:
    wheel.writestr("tinypkg/__init__.py", "def shout(text):\n    return text.upper() + '!'\n")
    wheel.writestr("tinypkg-1.0.dist-info/METADATA", "Metadata-Version: 2.1\nName: tinypkg\nVersion: 1.0\n")
    wheel.writestr("tinypkg-1.0.dist-info/WHEEL", "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n")
    wheel.writestr("tinypkg-1.0.dist-info/RECORD", "")
"#;
    let status = std::process::Command::new("python3")
        .args(["-c", script, dir.to_str().unwrap()])
        .status()
        .unwrap();
    assert!(status.success());
}

#[test]
fn packages_install_one_time_from_a_local_index_and_the_code_can_import_them() {
    let wheels = scratch("wheels");
    make_wheel(&wheels);
    std::env::set_var("PIP_NO_INDEX", "1");
    std::env::set_var("PIP_FIND_LINKS", wheels.to_str().unwrap());
    let config = config();
    let mut with_package = request(
        "import tinypkg\n\ndef main(ctx):\n    return tinypkg.shout(ctx['input']['text'])\n",
    );
    with_package.packages = vec!["tinypkg==1.0".into()];
    let first = run(&config, 0, &with_package);
    assert_eq!(first.error, None, "{:?}", first.logs);
    assert_eq!(first.output, Some(json!("HELLO!")));

    std::fs::remove_dir_all(&wheels).unwrap();
    let second = run(&config, 1, &with_package);
    assert_eq!(second.output, Some(json!("HELLO!")));

    let mut missing = request("def main(ctx):\n    return 1\n");
    missing.packages = vec!["not-a-real-package-xyz".into()];
    let third = run(&config, 0, &missing);
    assert!(third
        .error
        .as_deref()
        .unwrap()
        .starts_with("The packages did not install."));
}

#[test]
fn each_slot_has_its_own_user_when_the_runner_is_root() {
    if !is_root() {
        eprintln!("skipped: the test process is not root");
        return;
    }
    let config = config();
    let secret = scratch("secret").join("key.txt");
    std::fs::write(&secret, "root only").unwrap();
    std::fs::set_permissions(&secret, std::os::unix::fs::PermissionsExt::from_mode(0o600)).unwrap();
    let code = format!(
        "import os\n\ndef main(ctx):\n    try:\n        open({:?}).read()\n        seen = True\n    except PermissionError:\n        seen = False\n    return {{'uid': os.getuid(), 'seen': seen}}\n",
        secret.to_str().unwrap()
    );
    let base = config.uid_base.unwrap();
    let first = run(&config, 0, &request(&code));
    let second = run(&config, 1, &request(&code));
    assert_eq!(first.output, Some(json!({ "uid": base, "seen": false })));
    assert_eq!(
        second.output,
        Some(json!({ "uid": base + 1, "seen": false }))
    );
}

fn script(language: &str, code: &str) -> RunRequest {
    let mut request = request(code);
    request.language = language.into();
    request
}

#[test]
fn javascript_code_gives_the_value_that_main_returns_and_the_printed_lines() {
    let response = run(
        &config(),
        0,
        &script(
            "javascript",
            "export async function main(ctx) {\n  console.log('one');\n  console.error('two');\n  return { text: ctx.input.text.toUpperCase() };\n}\n",
        ),
    );
    assert_eq!(response.error, None, "{:?}", response.logs);
    assert_eq!(response.output, Some(json!({ "text": "HELLO" })));
    let lines: Vec<(&str, &str)> = response
        .logs
        .iter()
        .map(|log| (log.stream.as_str(), log.text.as_str()))
        .collect();
    assert!(lines.contains(&("stdout", "one")));
    assert!(lines.contains(&("stderr", "two")));

    let mut small = script("javascript", "export default (ctx) => [ctx.input.text];\n");
    small.memory_mb = 128;
    let default = run(&config(), 0, &small);
    assert_eq!(default.error, None, "{:?}", default.logs);
    assert_eq!(default.output, Some(json!(["hello"])));
}

#[test]
fn javascript_errors_are_clear() {
    let thrown = run(
        &config(),
        0,
        &script(
            "javascript",
            "export function main() {\n  throw new RangeError('too far');\n}\n",
        ),
    );
    assert_eq!(thrown.error.as_deref(), Some("RangeError: too far"));
    assert!(thrown
        .logs
        .iter()
        .any(|log| log.stream == "stderr" && log.text.contains("main.mjs")));

    let no_main = run(
        &config(),
        0,
        &script("javascript", "export const value = 1;\n"),
    );
    assert_eq!(
        no_main.error.as_deref(),
        Some("The code has no function with the name main.")
    );

    let not_json = run(
        &config(),
        0,
        &script("javascript", "export const main = () => 10n;\n"),
    );
    assert!(not_json
        .error
        .as_deref()
        .unwrap()
        .starts_with("The value that main returned cannot be JSON."));
}

#[test]
fn typescript_code_runs_when_node_can_remove_the_types() {
    let config = config();
    let response = run(
        &config,
        0,
        &script(
            "typescript",
            "enum Level {\n  Low = 'low',\n  High = 'high',\n}\n\ninterface Context {\n  input: { text: string };\n}\n\nexport async function main(ctx: Context): Promise<{ level: Level; size: number }> {\n  const size: number = ctx.input.text.length;\n  return { level: size > 3 ? Level.High : Level.Low, size };\n}\n",
        ),
    );
    if typescript_ready(&config.node) {
        assert_eq!(response.error, None, "{:?}", response.logs);
        assert_eq!(response.output, Some(json!({ "level": "high", "size": 5 })));
        assert!(response.logs.is_empty(), "{:?}", response.logs);
    } else {
        assert_eq!(
            response.error.as_deref(),
            Some("TypeScript needs Node.js 22.18 or later in the code runner.")
        );
    }
}

#[test]
fn the_limits_stop_javascript_code() {
    let mut slow = script(
        "javascript",
        "export async function main() {\n  await new Promise(() => setInterval(() => {}, 50));\n}\n",
    );
    slow.timeout_ms = 1000;
    assert_eq!(
        run(&config(), 0, &slow).error.as_deref(),
        Some("The code ran longer than 1 seconds.")
    );

    let mut hungry = script(
        "javascript",
        "export function main() {\n  const data = [];\n  while (true) data.push(new Array(1e6).fill(1.5));\n}\n",
    );
    hungry.memory_mb = 128;
    let heap = run(&config(), 0, &hungry).error.unwrap_or_default();
    assert!(
        heap.starts_with("The code stopped before it gave a result.")
            || heap == "The code used more than 128 MB of memory.",
        "{heap}"
    );

    let mut buffers = script(
        "javascript",
        "export async function main() {\n  const data = Buffer.alloc(600 * 1024 * 1024, 1);\n  await new Promise((done) => setTimeout(done, 5000));\n  return data.length;\n}\n",
    );
    buffers.memory_mb = 128;
    let started = Instant::now();
    assert_eq!(
        run(&config(), 0, &buffers).error.as_deref(),
        Some("The code used more than 128 MB of memory.")
    );
    assert!(started.elapsed() < Duration::from_secs(4));

    let mut children = request(
        "import subprocess, time\n\ndef main(ctx):\n    jobs = [subprocess.Popen(['python3', '-c', 'import time; data = bytearray(90 * 1024 * 1024); time.sleep(5)']) for _ in range(4)]\n    time.sleep(5)\n    return 1\n",
    );
    children.memory_mb = 128;
    assert_eq!(
        run(&config(), 0, &children).error.as_deref(),
        Some("The code used more than 128 MB of memory.")
    );
}

fn make_tarball(dir: &std::path::Path) -> Vec<u8> {
    let package = dir.join("package");
    std::fs::create_dir_all(&package).unwrap();
    std::fs::write(
        package.join("package.json"),
        r#"{"name":"sy-tiny","version":"1.0.0","type":"module","exports":"./index.js"}"#,
    )
    .unwrap();
    std::fs::write(
        package.join("index.js"),
        "export const shout = (text) => text.toUpperCase() + '!';\n",
    )
    .unwrap();
    let status = std::process::Command::new("tar")
        .args(["-czf", "sy-tiny-1.0.0.tgz", "package"])
        .current_dir(dir)
        .status()
        .unwrap();
    assert!(status.success());
    std::fs::read(dir.join("sy-tiny-1.0.0.tgz")).unwrap()
}

fn registry(tarball: Vec<u8>) -> (String, std::sync::Arc<AtomicU32>) {
    let server = tiny_http::Server::http("127.0.0.1:0").unwrap();
    let base = format!(
        "http://127.0.0.1:{}",
        server.server_addr().to_ip().unwrap().port()
    );
    let hits = std::sync::Arc::new(AtomicU32::new(0));
    let (counter, root) = (hits.clone(), base.clone());
    std::thread::spawn(move || {
        for request in server.incoming_requests() {
            counter.fetch_add(1, Ordering::Relaxed);
            let path = request.url().to_string();
            let _ = if path == "/sy-tiny" {
                let document = json!({
                    "name": "sy-tiny",
                    "dist-tags": { "latest": "1.0.0" },
                    "versions": { "1.0.0": {
                        "name": "sy-tiny",
                        "version": "1.0.0",
                        "dist": { "tarball": format!("{root}/sy-tiny/-/sy-tiny-1.0.0.tgz") }
                    } }
                });
                request.respond(tiny_http::Response::from_string(document.to_string()))
            } else if path == "/sy-tiny/-/sy-tiny-1.0.0.tgz" {
                request.respond(tiny_http::Response::from_data(tarball.clone()))
            } else {
                request.respond(tiny_http::Response::from_string("{}").with_status_code(404))
            };
        }
    });
    (base, hits)
}

#[test]
fn npm_packages_install_one_time_from_the_registry_and_the_code_can_import_them() {
    assert!(valid_package("javascript", "langchain"));
    assert!(valid_package("typescript", "@langchain/core@^0.3.0"));
    assert!(valid_package("javascript", "zod@3.23.8"));
    assert!(!valid_package("javascript", "user/repo"));
    assert!(!valid_package("javascript", "name@user/repo"));
    assert!(!valid_package("javascript", "name@npm:other"));
    assert!(!valid_package("javascript", "--registry=http://x"));
    assert!(!valid_package("javascript", "@scope"));
    assert!(!valid_package("javascript", "../x"));

    let (base, hits) = registry(make_tarball(&scratch("tarball")));
    std::env::set_var("NPM_CONFIG_REGISTRY", &base);
    let config = config();
    let mut with_package = script(
        "javascript",
        "import { shout } from 'sy-tiny';\n\nexport const main = (ctx) => shout(ctx.input.text);\n",
    );
    with_package.packages = vec!["sy-tiny@1.0.0".into()];
    let first = run(&config, 0, &with_package);
    assert_eq!(first.error, None, "{:?}", first.logs);
    assert_eq!(first.output, Some(json!("HELLO!")));

    let before = hits.load(Ordering::Relaxed);
    with_package.language = "typescript".into();
    with_package.code = "import { shout } from 'sy-tiny';\n\nexport const main = (ctx: { input: { text: string } }) => shout(ctx.input.text);\n".into();
    let second = run(&config, 1, &with_package);
    if typescript_ready(&config.node) {
        assert_eq!(second.output, Some(json!("HELLO!")));
    }
    assert_eq!(hits.load(Ordering::Relaxed), before);

    let mut missing = script("javascript", "export const main = () => 1;\n");
    missing.packages = vec!["sy-not-there".into()];
    assert!(run(&config, 0, &missing)
        .error
        .as_deref()
        .unwrap()
        .starts_with("The packages did not install."));
}

fn events_of(request: &RunRequest) -> (RunResponse, Vec<Event>) {
    let mut events = Vec::new();
    let response = run_with(&config(), 0, request, &mut |event| {
        if event != Event::Tick {
            events.push(event);
        }
        true
    });
    (response, events)
}

#[test]
fn code_can_stream_text_and_report_token_use() {
    let python = request(
        "def main(ctx):\n    ctx.stream('Hel')\n    ctx.stream('lo')\n    ctx.usage(input_tokens=12, output_tokens=5)\n    print('done')\n    return ctx['input']['text']\n",
    );
    let javascript = script(
        "javascript",
        "export function main(ctx) {\n  ctx.stream('Hel');\n  ctx.stream('lo');\n  ctx.usage({ inputTokens: 12, outputTokens: 5 });\n  console.log('done');\n  return ctx.input.text;\n}\n",
    );
    for request in [python, javascript] {
        let (response, events) = events_of(&request);
        assert_eq!(response.error, None);
        assert_eq!(response.output, Some(json!("hello")));
        assert!(response.logs.is_empty());
        let feed: Vec<&Event> = events
            .iter()
            .filter(|event| !matches!(event, Event::Log(_)))
            .collect();
        assert_eq!(
            feed,
            vec![
                &Event::Text("Hel".into()),
                &Event::Text("lo".into()),
                &Event::Usage {
                    input_tokens: 12,
                    output_tokens: 5
                }
            ]
        );
        assert!(events
            .iter()
            .any(|event| matches!(event, Event::Log(log) if log.text == "done")));
    }

    let (response, events) = events_of(&request(
        "def main(ctx):\n    with open('events.jsonl', 'a') as feed:\n        feed.write('not json\\n{\"type\": \"usage\", \"inputTokens\": -4, \"outputTokens\": 1e30}\\n{\"type\": \"other\"}\\n')\n    ctx.stream('y' * 300000)\n    for _ in range(6):\n        ctx.stream('x' * 200000)\n    ctx.stream('z')\n    return ctx\n",
    ));
    assert_eq!(response.error, None);
    assert_eq!(
        response.output.unwrap()["input"],
        json!({ "text": "hello" })
    );
    assert_eq!(
        events[0],
        Event::Usage {
            input_tokens: 0,
            output_tokens: 0
        }
    );
    assert_eq!(events.len(), 6);
    assert!(events[1..].iter().all(
        |event| matches!(event, Event::Text(text) if text.len() == 200000 && text.starts_with('x'))
    ));
}

#[test]
fn the_code_stops_when_nobody_listens() {
    let slow = request(
        "import time\n\ndef main(ctx):\n    print('started')\n    time.sleep(60)\n    return 1\n",
    );
    let started = Instant::now();
    let response = run_with(&config(), 0, &slow, &mut |event| {
        !matches!(event, Event::Log(_))
    });
    assert_eq!(response.error.as_deref(), Some("Spndr stopped the code."));
    assert!(started.elapsed() < Duration::from_secs(10));
}

#[test]
fn a_root_user_gets_folders_that_other_users_can_open() {
    use std::os::unix::fs::PermissionsExt;
    let closed = scratch("closed");
    std::fs::set_permissions(&closed, std::fs::Permissions::from_mode(0o700)).unwrap();
    let config = Config::new(closed.join("work"), closed.join("cache")).unwrap();
    assert_eq!(config.uid_base.is_some(), is_root());
    assert_eq!(config.work_dir.starts_with(&closed), !is_root());
    let response = run(&config, 0, &request("def main(ctx):\n    return 4\n"));
    assert_eq!(response.output, Some(json!(4)));
}
