use serde_json::{json, Value};
use switchyard_engine::{check_workflow, normalize_graph};

fn node(id: &str, kind: &str, config: Value) -> Value {
    json!({ "id": id, "name": id.to_uppercase(), "type": kind, "position": { "x": 0, "y": 0 }, "config": config })
}

fn with(kind: &str, config: Value) -> Value {
    json!({
        "nodes": [node("start", "trigger", json!({})), node("work", kind, config)],
        "edges": [{ "id": "e1", "source": "start", "target": "work" }]
    })
}

fn refusal(graph: Value) -> (String, Option<String>) {
    let problem = check_workflow(&graph, false).err().unwrap();
    (problem.message, problem.node_id)
}

#[test]
fn defaults_fill_the_graph_and_unknown_fields_go_away() {
    let mut graph = with(
        "agent",
        json!({ "model": "openai", "tools": ["http.request"] }),
    );
    graph["nodes"][1]["selected"] = json!(true);
    graph["nodes"][1]["position"]["z"] = json!(4);
    graph["viewport"] = json!({});
    let (normalized, _) = check_workflow(&graph, false).unwrap();
    assert_eq!(
        normalized["nodes"][1],
        json!({
            "id": "work", "name": "WORK", "position": { "x": 0, "y": 0 }, "type": "agent",
            "config": {
                "retries": 2, "timeoutMs": 20000, "persona": "generic", "instructions": "",
                "prompt": "{{ $input.text }}", "tools": ["http.request"], "model": "openai", "writeState": {}
            }
        })
    );
    assert_eq!(
        normalized["nodes"][0]["config"],
        json!({ "kind": "manual" })
    );
    assert_eq!(normalized["state"], json!({}));
    assert!(normalized.get("viewport").is_none());
    assert_eq!(normalize_graph(&normalized).unwrap(), normalized);
}

#[test]
fn each_numeric_limit_is_checked() {
    for (kind, config, field) in [
        (
            "agent",
            json!({ "model": "openai", "retries": 6 }),
            "retries",
        ),
        (
            "agent",
            json!({ "model": "openai", "retries": -1 }),
            "retries",
        ),
        (
            "agent",
            json!({ "model": "openai", "timeoutMs": 99 }),
            "timeoutMs",
        ),
        (
            "agent",
            json!({ "model": "openai", "temperature": 2.1 }),
            "temperature",
        ),
        (
            "agent",
            json!({ "model": "openai", "maxOutputTokens": 64001 }),
            "maxOutputTokens",
        ),
        (
            "agent",
            json!({ "model": "openai", "maxTurns": 0 }),
            "maxTurns",
        ),
        (
            "agent",
            json!({ "model": "openai", "maxTurns": 1.5 }),
            "maxTurns",
        ),
        ("code", json!({ "code": "x", "memoryMb": 4097 }), "memoryMb"),
        (
            "code",
            json!({ "code": "x", "timeoutMs": 300001 }),
            "timeoutMs",
        ),
        (
            "subworkflow",
            json!({ "workflowId": "x", "concurrency": 9 }),
            "concurrency",
        ),
        ("foreach", json!({ "maxItems": 201 }), "maxItems"),
        ("approval", json!({ "maxRevisions": 11 }), "maxRevisions"),
    ] {
        let (message, id) = refusal(with(kind, config));
        assert!(message.starts_with("The node \"WORK\": "), "{message}");
        assert!(message.contains(&format!("\"{field}\"")), "{message}");
        assert_eq!(id.as_deref(), Some("work"));
    }
}

#[test]
fn a_whole_number_in_decimal_form_is_correct() {
    let text = r#"{"retries":1.0,"timeoutMs":2000.0,"model":"openai"}"#;
    let config: Value = serde_json::from_str(text).unwrap();
    let (normalized, _) = check_workflow(&with("agent", config), false).unwrap();
    assert_eq!(normalized["nodes"][1]["config"]["timeoutMs"], json!(2000));
}

#[test]
fn the_messages_say_what_to_do() {
    for (kind, config, wanted) in [
        (
            "http",
            json!({ "url": "  " }),
            "An HTTP request needs a URL.",
        ),
        ("http", json!({}), "An HTTP request needs a URL."),
        (
            "http",
            json!({ "url": "https://x", "method": "TRACE" }),
            "\"method\" must be one of \"GET\", \"POST\", \"PUT\", \"PATCH\", \"DELETE\".",
        ),
        (
            "loop",
            json!({ "until": [] }),
            "A loop node needs a condition.",
        ),
        ("code", json!({ "code": "" }), "A code node needs code."),
        (
            "code",
            json!({ "code": "x", "packages": ["a b"] }),
            "A package has a name and an optional version rule, without spaces.",
        ),
        (
            "code",
            json!({ "code": "x", "secrets": [{ "name": "PYTHONPATH", "kind": "model", "id": "openai" }] }),
            "The sandbox keeps the name PYTHONPATH for its own use.",
        ),
        (
            "code",
            json!({ "code": "x", "secrets": [{ "name": "A", "kind": "model", "id": "openai" }, { "name": "A", "kind": "connection", "id": "c" }] }),
            "Each secret needs a different name.",
        ),
        (
            "agent",
            json!({ "model": 4 }),
            "\"model\" must be text, but it is a number.",
        ),
        ("dance", json!({}), "The type \"dance\" does not exist."),
    ] {
        assert_eq!(
            refusal(with(kind, config)).0,
            format!("The node \"WORK\": {wanted}")
        );
    }
    assert_eq!(refusal(json!([])).0, "The workflow must be an object.");
    assert_eq!(
        refusal(json!({ "nodes": [], "edges": [] })).0,
        "The workflow has no nodes."
    );
    let mut edge = with("output", json!({}));
    edge["edges"][0]["when"] = json!("later");
    assert!(refusal(edge)
        .0
        .starts_with("Edge e1: \"when\" must be one of"));
}

#[test]
fn text_loses_spaces_only_where_the_format_says_so() {
    let (normalized, _) = check_workflow(
        &with(
            "http",
            json!({ "url": " https://x.example ", "body": " a " }),
        ),
        false,
    )
    .unwrap();
    assert_eq!(normalized["nodes"][1]["config"]["url"], "https://x.example");
    assert_eq!(normalized["nodes"][1]["config"]["body"], " a ");
}

#[test]
fn the_structure_of_the_graph_is_checked() {
    let mut graph = with("output", json!({}));
    graph["edges"][0]["target"] = json!("gone");
    assert_eq!(
        refusal(graph),
        ("Edge e1 points at a missing node.".into(), None)
    );
}

#[test]
fn only_an_example_uses_the_simulated_model_and_the_sample_tools() {
    let simulated = with("agent", json!({}));
    assert!(check_workflow(&simulated, true).is_ok());
    assert_eq!(
        refusal(simulated),
        (
            "The node \"WORK\" has no model. Select a model in the node settings.".into(),
            Some("work".into())
        )
    );
    let fallback = with(
        "agent",
        json!({ "model": "openai", "fallbacks": [{ "model": "simulated" }] }),
    );
    assert!(refusal(fallback).0.contains("has a fallback with no model"));
    let tool = with("tool", json!({ "tool": "kb.search" }));
    assert!(check_workflow(&tool, true).is_ok());
    assert!(refusal(tool).0.contains("uses the sample tool kb.search"));
}
