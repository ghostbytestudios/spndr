use serde_json::{json, Value};
use switchyard_engine::check_workflow;

pub fn check(request: &Value) -> Value {
    let example = request.get("example") == Some(&Value::Bool(true));
    let graph = request.get("graph").unwrap_or(&Value::Null);
    match check_workflow(graph, example) {
        Ok((graph, _)) => json!({ "ok": true, "graph": graph, "warnings": [] }),
        Err(problem) => {
            let mut reply = json!({ "ok": false, "error": problem.message });
            if let Some(id) = problem.node_id {
                reply["nodeId"] = json!(id);
            }
            reply
        }
    }
}
