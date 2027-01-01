use serde_json::{json, Value};
use switchyard_adapters::sandbox::{environment, select};
use switchyard_engine::{CodeSecret, WorkflowGraph};

fn graph() -> WorkflowGraph {
    serde_json::from_value(json!({
        "nodes": [
            { "id": "start", "name": "Start", "type": "trigger", "position": { "x": 0, "y": 0 }, "config": { "kind": "manual" } },
            { "id": "work", "name": "Work", "type": "code", "position": { "x": 0, "y": 0 }, "config": {
                "language": "python", "code": "def main(ctx):\n    return 1\n", "packages": [],
                "secrets": [
                    { "name": "CRM_TOKEN", "kind": "connection", "id": "c1" },
                    { "name": "LLM_KEY", "kind": "model", "id": "openai" },
                    { "name": "GONE", "kind": "connection", "id": "c9" }
                ],
                "retries": 0, "timeoutMs": 5000, "memoryMb": 256, "writeState": {} } }
        ],
        "edges": [{ "id": "e1", "source": "start", "target": "work" }],
        "state": {}
    }))
    .unwrap()
}

fn map(value: Value) -> serde_json::Map<String, Value> {
    value.as_object().unwrap().clone()
}

#[test]
fn the_code_gets_only_the_secrets_that_the_node_names() {
    let connections = map(json!({
        "c1": { "name": "crm", "kind": "bearer", "host": "crm.example.com", "secret": "crm-token" },
        "c2": { "name": "other", "kind": "bearer", "host": "x.example.com", "secret": "not-for-this-node" }
    }));
    let models = map(json!({
        "openai": { "kind": "openai", "baseUrl": "http://127.0.0.1:8787/openai/v1", "token": "spndr_run_1", "defaultModel": "" }
    }));
    let secrets = select(&graph(), &connections, &models);
    assert_eq!(secrets.len(), 2);

    let secret = |name: &str, kind: &str, id: &str| CodeSecret {
        name: name.into(),
        kind: kind.into(),
        id: id.into(),
    };
    let env = environment(
        &secrets,
        &[
            secret("CRM_TOKEN", "connection", "c1"),
            secret("LLM_KEY", "model", "openai"),
        ],
    )
    .unwrap();
    let pair = |name: &str, value: &str| (name.to_string(), value.to_string());
    assert_eq!(
        env,
        vec![
            pair("CRM_TOKEN", "crm-token"),
            pair("LLM_KEY", "spndr_run_1"),
            pair("LLM_KEY_BASE_URL", "http://127.0.0.1:8787/openai/v1"),
        ]
    );

    let missing = environment(&secrets, &[secret("GONE", "connection", "c9")]);
    assert_eq!(
        missing.err().unwrap(),
        "The secret GONE is not available. Select its connection again in the node."
    );
}
