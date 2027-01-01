use serde_json::{json, Value};
use switchyard_adapters::net::NetPolicy;
use switchyard_adapters::redact::{order_secrets, redact, redact_value};
use switchyard_adapters::tools::mcp::McpClient;
use switchyard_adapters::tools::{connection_from, connection_secrets};

pub fn net_of(request: &Value) -> NetPolicy {
    NetPolicy {
        allow_private: request.pointer("/net/allowPrivate") == Some(&Value::Bool(true)),
    }
}

pub fn list(request: &Value) -> Value {
    let url = request.get("url").and_then(Value::as_str).unwrap_or("");
    let connection = request
        .get("connection")
        .filter(|row| row.is_object())
        .map(connection_from);
    let secrets = order_secrets(
        connection
            .iter()
            .flat_map(connection_secrets)
            .collect::<Vec<String>>(),
    );
    let client = McpClient::new(net_of(request), url, connection, None);
    match client.list_tools() {
        Ok(tools) => {
            let tools: Value = tools
                .into_iter()
                .map(|tool| {
                    json!({
                        "name": tool.name,
                        "description": tool.description,
                        "inputSchema": tool.input_schema,
                    })
                })
                .collect();
            json!({ "ok": true, "tools": redact_value(&tools, &secrets), "protocol": client.protocol() })
        }
        Err(failure) => json!({ "ok": false, "error": redact(&failure.message, &secrets) }),
    }
}
