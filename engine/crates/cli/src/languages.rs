use serde_json::{json, Value};

#[cfg(unix)]
pub fn list() -> Value {
    use switchyard_runner::run::{node_version, typescript_ready};
    let python = std::process::Command::new("python3")
        .arg("--version")
        .output()
        .is_ok_and(|output| output.status.success());
    let node = node_version("node").is_some();
    let row = |id: &str, ok: bool, message: &str| {
        let message = if ok { Value::Null } else { json!(message) };
        json!({ "id": id, "ok": ok, "message": message })
    };
    json!({ "languages": [
        row("python", python, "Install Python 3 to run Python code."),
        row("javascript", node, "Install Node.js to run JavaScript code."),
        row("typescript", typescript_ready("node"), "Install Node.js 22.18 or later to run TypeScript code."),
    ] })
}

#[cfg(not(unix))]
pub fn list() -> Value {
    let row =
        |id: &str| json!({ "id": id, "ok": false, "message": "Code nodes need macOS or Linux." });
    json!({ "languages": [row("python"), row("javascript"), row("typescript")] })
}
