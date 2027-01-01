use std::collections::{HashMap, HashSet};
use std::io::{BufRead, BufReader};
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{channel, RecvTimeoutError};
use std::sync::Arc;
use std::time::{Duration, Instant};

use indexmap::IndexMap;
use serde_json::{json, Map, Value};
use switchyard_adapters::providers::{build, ModelAccess};
use switchyard_adapters::tools::{connection_from, connection_secrets, RunTools};
use switchyard_adapters::{sandbox, snapshot, tools};
use switchyard_engine::executor::{ApprovalDecision, Limits};
use switchyard_engine::{
    check_workflow, execute_run_with, ChaosSettings, CodeRunner, ExecuteOptions, Hooks,
    ProviderMap, RunSnapshot, WorkflowGraph, WorkflowNode,
};

use crate::code;
use crate::mcp::net_of;
use crate::output::{Ending, Output};
use crate::signals;

const SIMULATED_MODEL: &str = "simulated";
const CANCEL_GRACE: Duration = Duration::from_secs(2);
const ENGINE_STACK: usize = 16 * 1024 * 1024;

struct Job {
    graph: WorkflowGraph,
    workflows: HashMap<String, WorkflowGraph>,
    input: Value,
    vars: Value,
    snapshot: Option<RunSnapshot>,
    approvals: IndexMap<String, ApprovalDecision>,
    seed: i64,
    chaos: ChaosSettings,
    providers: ProviderMap,
    tools: RunTools,
    code: Box<dyn CodeRunner>,
}

fn object(request: &Value, name: &str) -> Map<String, Value> {
    request
        .get(name)
        .and_then(Value::as_object)
        .cloned()
        .unwrap_or_default()
}

fn rows(request: &Value, path: &str) -> Vec<Value> {
    request
        .pointer(path)
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default()
}

fn secrets_of(request: &Value) -> Vec<String> {
    let connections = object(request, "connections");
    let models = object(request, "models");
    let tokens = models
        .values()
        .filter_map(|row| row.get("token").and_then(Value::as_str))
        .map(str::to_string);
    connections
        .values()
        .flat_map(|row| connection_secrets(&connection_from(row)))
        .chain(tokens)
        .collect()
}

fn models_in(graph: &WorkflowGraph) -> HashSet<String> {
    let mut out = HashSet::new();
    for node in &graph.nodes {
        match node {
            WorkflowNode::Agent { config, .. } => {
                out.insert(config.model.clone());
                out.extend(config.fallbacks.iter().map(|f| f.model.to_string()));
            }
            WorkflowNode::ModelRouter { config, .. } => {
                out.insert(config.model.clone());
            }
            _ => {}
        }
    }
    out.remove(SIMULATED_MODEL);
    out
}

fn providers_for(
    request: &Value,
    graph: &WorkflowGraph,
    cancel: &Arc<AtomicBool>,
) -> Result<ProviderMap, String> {
    let models = object(request, "models");
    let net = net_of(request);
    let mut out = ProviderMap::new();
    for id in models_in(graph) {
        let Some(row) = models.get(&id) else {
            continue;
        };
        let text = |name: &str| row.get(name).and_then(Value::as_str).unwrap_or("");
        let access = ModelAccess {
            base_url: text("baseUrl").to_string(),
            token: text("token").to_string(),
            net,
        };
        let provider = build(
            &id,
            text("kind"),
            text("defaultModel"),
            access,
            cancel.clone(),
        )?;
        out.insert(id, provider);
    }
    Ok(out)
}

fn chaos_of(request: &Value, example: bool) -> Result<ChaosSettings, String> {
    let calm = json!({ "failureRate": 0, "malformedRate": 0, "latencyMs": [0, 0] });
    let wanted = request
        .get("chaos")
        .filter(|chaos| example && chaos.is_object());
    wanted
        .and_then(|chaos| serde_json::from_value(chaos.clone()).ok())
        .map_or_else(|| serde_json::from_value(calm), Ok)
        .map_err(|error| error.to_string())
}

fn approvals_of(request: &Value) -> IndexMap<String, ApprovalDecision> {
    let mut out: IndexMap<String, ApprovalDecision> = IndexMap::new();
    for row in rows(request, "/approvals") {
        let text = |name: &str| row.get(name).and_then(Value::as_str).map(str::to_string);
        let (Some(node), Some(decision)) = (text("nodeId"), text("decision")) else {
            continue;
        };
        let iteration = row.get("iteration").and_then(Value::as_i64).unwrap_or(0);
        let newer = out
            .get(&node)
            .is_none_or(|known| known.iteration.unwrap_or(0) < iteration);
        if newer {
            out.insert(
                node,
                ApprovalDecision {
                    decision,
                    comment: text("comment").filter(|comment| !comment.is_empty()),
                    by: None,
                    iteration: Some(iteration),
                },
            );
        }
    }
    out
}

fn prepare(request: &Value, cancel: &Arc<AtomicBool>) -> Result<Job, String> {
    let example = request.get("example") == Some(&Value::Bool(true));
    let (_, graph) = check_workflow(request.get("graph").unwrap_or(&Value::Null), example)
        .map_err(|problem| problem.message)?;
    let mut workflows = HashMap::new();
    let mut all = graph.clone();
    for (id, value) in object(request, "workflows") {
        let (_, child) = check_workflow(&value, example)
            .map_err(|problem| format!("A sub-workflow cannot run. {}", problem.message))?;
        all.nodes.extend(child.nodes.iter().cloned());
        workflows.insert(id, child);
    }
    let vars = Value::Object(object(request, "vars"));
    let connections = object(request, "connections");
    let set = tools::select(
        &all,
        &rows(request, "/tools/custom"),
        &rows(request, "/tools/mcp"),
        &connections,
        &vars,
    );
    let secrets = sandbox::select(&all, &connections, &object(request, "models"));
    let needs_code = all
        .nodes
        .iter()
        .any(|node| matches!(node, WorkflowNode::Code { .. }));
    let settings = request
        .get("code")
        .filter(|_| needs_code)
        .unwrap_or(&Value::Null);
    let input = request
        .get("input")
        .filter(|input| input.is_object())
        .cloned()
        .unwrap_or_else(|| json!({ "text": "" }));
    Ok(Job {
        providers: providers_for(request, &all, cancel)?,
        tools: RunTools::new(net_of(request), set, cancel.clone()),
        code: code::runner(settings, secrets, cancel.clone()),
        graph,
        workflows,
        input,
        vars,
        snapshot: request
            .get("snapshot")
            .filter(|value| value.as_object().is_some_and(|map| !map.is_empty()))
            .and_then(snapshot::from_json),
        approvals: approvals_of(request),
        seed: request.get("seed").and_then(Value::as_i64).unwrap_or(1),
        chaos: chaos_of(request, example)?,
    })
}

fn comes_from_cancel(event: &Value) -> bool {
    match event.get("type").and_then(Value::as_str) {
        Some("node.failed" | "node.retrying" | "node.fallback") => true,
        Some("run.completed") => event.get("status").and_then(Value::as_str) == Some("failed"),
        _ => false,
    }
}

fn execute(job: Job, output: &Output, cancel: &Arc<AtomicBool>, start: Instant) -> Ending {
    let mut sink = |event: &Value| {
        if cancel.load(Ordering::Relaxed) && comes_from_cancel(event) {
            return;
        }
        let mut copy = event.clone();
        copy["t"] = json!(start.elapsed().as_millis() as i64);
        if !output.event(&copy) {
            cancel.store(true, Ordering::Relaxed);
        }
    };
    let result = execute_run_with(
        ExecuteOptions {
            graph: &job.graph,
            input: job.input,
            vars: job.vars,
            snapshot: job.snapshot,
            approvals: job.approvals,
            seed: job.seed,
            chaos: job.chaos,
            limits: Limits::default(),
        },
        Hooks {
            providers: job.providers,
            tools: Some(Box::new(job.tools)),
            workflows: job.workflows,
            code: Some(job.code),
            on_event: Some(&mut sink),
            cancel: Some(cancel.clone()),
        },
    );
    match result {
        Ok(result) => Ending {
            status: if result.status == "failed" && cancel.load(Ordering::Relaxed) {
                "cancelled".into()
            } else {
                result.status
            },
            snapshot: snapshot::to_json(&result.snapshot),
            output: result.output.unwrap_or(Value::Null),
            error: result.error,
            tokens: result.tokens,
        }
        .without_cancel_error(),
        Err(error) => refusal(error.0),
    }
}

fn refusal(message: String) -> Ending {
    Ending {
        status: "refused".into(),
        snapshot: Value::Null,
        output: Value::Null,
        error: Some(message),
        tokens: 0,
    }
}

fn cancelled() -> Ending {
    Ending {
        status: "cancelled".into(),
        snapshot: Value::Null,
        output: Value::Null,
        error: None,
        tokens: 0,
    }
}

fn close(output: &Output, mut ending: Ending, start: Instant) -> ExitCode {
    let last = match ending.status.as_str() {
        "refused" => {
            ending.status = "failed".into();
            true
        }
        "cancelled" => true,
        _ => false,
    };
    if last {
        let mut event = json!({
            "type": "run.completed",
            "status": ending.status,
            "tokens": ending.tokens,
            "costUsd": 0,
            "t": start.elapsed().as_millis() as i64,
        });
        if let Some(error) = &ending.error {
            event["error"] = json!(error);
        }
        output.event(&event);
    }
    if output.finish(&ending) {
        ExitCode::SUCCESS
    } else {
        ExitCode::FAILURE
    }
}

fn is_cancel(line: &str) -> bool {
    serde_json::from_str::<Value>(line)
        .is_ok_and(|value| value.get("type").and_then(Value::as_str) == Some("cancel"))
}

pub fn main() -> ExitCode {
    signals::listen();
    let start = Instant::now();
    let mut reader = BufReader::new(std::io::stdin());
    let mut line = String::new();
    let parsed = reader
        .read_line(&mut line)
        .map_err(|error| error.to_string())
        .and_then(|_| serde_json::from_str::<Value>(&line).map_err(|error| error.to_string()));
    drop(line);
    let request = match parsed {
        Ok(request) => request,
        Err(error) => {
            let output = Output::new(Vec::new());
            let message = format!("The request of the engine is not correct. {error}");
            return close(&output, refusal(message), start);
        }
    };

    let output = Arc::new(Output::new(secrets_of(&request)));
    let cancel = Arc::new(AtomicBool::new(false));
    let flag = cancel.clone();
    std::thread::spawn(move || {
        let mut line = String::new();
        loop {
            line.clear();
            match reader.read_line(&mut line) {
                Ok(0) | Err(_) => break,
                Ok(_) if is_cancel(&line) => break,
                Ok(_) => {}
            }
        }
        flag.store(true, Ordering::Relaxed);
    });

    let (sender, receiver) = channel::<Ending>();
    let worker = {
        let output = output.clone();
        let cancel = cancel.clone();
        std::thread::Builder::new()
            .name("run".into())
            .stack_size(ENGINE_STACK)
            .spawn(move || {
                let ending = match prepare(&request, &cancel) {
                    Ok(job) => execute(job, &output, &cancel, start),
                    Err(message) => refusal(message),
                };
                let _ = sender.send(ending);
            })
    };
    if let Err(error) = worker {
        return close(&output, refusal(error.to_string()), start);
    }

    let mut stop_at: Option<Instant> = None;
    loop {
        match receiver.recv_timeout(Duration::from_millis(50)) {
            Ok(ending) => return close(&output, ending, start),
            Err(RecvTimeoutError::Disconnected) => {
                let message = "The engine stopped because of an internal error.";
                return close(&output, refusal(message.into()), start);
            }
            Err(RecvTimeoutError::Timeout) => {}
        }
        if signals::stop_requested() {
            cancel.store(true, Ordering::Relaxed);
        }
        if cancel.load(Ordering::Relaxed) {
            let limit = *stop_at.get_or_insert_with(|| Instant::now() + CANCEL_GRACE);
            if Instant::now() >= limit {
                return close(&output, cancelled(), start);
            }
        }
    }
}
