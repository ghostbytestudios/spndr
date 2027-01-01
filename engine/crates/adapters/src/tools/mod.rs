pub mod http;
pub mod mcp;

use std::collections::{HashMap, HashSet};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use base64::Engine as _;
use percent_encoding::{utf8_percent_encode, AsciiSet, NON_ALPHANUMERIC};
use serde_json::{json, Map, Value};
use switchyard_engine::template::{lookup, render, resolve_body, resolve_string};
use switchyard_engine::tools::is_builtin;
use switchyard_engine::{ToolFailure, ToolHost, ToolSpec, WorkflowGraph, WorkflowNode, HTTP_TOOL};

use crate::net::NetPolicy;
use http::{perform, Connection, HttpCall};
use mcp::{McpClient, McpTool};

const URL_VALUE: &AsciiSet = &NON_ALPHANUMERIC
    .remove(b'-')
    .remove(b'_')
    .remove(b'.')
    .remove(b'~');

#[derive(Clone, Debug)]
pub struct CustomTool {
    pub name: String,
    pub description: String,
    pub parameters: Value,
    pub method: String,
    pub url: String,
    pub headers: Vec<(String, String)>,
    pub body: String,
    pub connection_id: Option<String>,
}

#[derive(Clone, Debug)]
pub struct McpServer {
    pub url: String,
    pub connection_id: Option<String>,
    pub protocol: Option<String>,
    pub tools: Vec<McpTool>,
}

pub fn mcp_tools_from(stored: &Value) -> Vec<McpTool> {
    stored
        .as_array()
        .into_iter()
        .flatten()
        .filter_map(|tool| {
            Some(McpTool {
                name: tool.get("name")?.as_str()?.to_string(),
                description: tool
                    .get("description")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .to_string(),
                input_schema: tool
                    .get("inputSchema")
                    .cloned()
                    .unwrap_or_else(|| json!({ "type": "object" })),
            })
        })
        .collect()
}

#[derive(Default)]
pub struct ToolSet {
    pub connections: HashMap<String, Connection>,
    pub custom: HashMap<String, CustomTool>,
    pub mcp: HashMap<String, McpServer>,
    pub vars: Value,
}

pub struct RunTools {
    net: NetPolicy,
    connections: HashMap<String, Connection>,
    custom: HashMap<String, CustomTool>,
    mcp: HashMap<String, McpServer>,
    clients: Mutex<HashMap<String, Arc<McpClient>>>,
    vars: Value,
    cancel: Arc<AtomicBool>,
}

fn text_of(value: Option<Value>) -> String {
    match value {
        None | Some(Value::Null) => String::new(),
        Some(Value::String(s)) => s,
        Some(other) => other.to_string(),
    }
}

fn refuse(message: impl Into<String>) -> ToolFailure {
    ToolFailure {
        message: message.into(),
        retryable: false,
    }
}

impl RunTools {
    pub fn new(net: NetPolicy, set: ToolSet, cancel: Arc<AtomicBool>) -> RunTools {
        RunTools {
            net,
            connections: set.connections,
            custom: set.custom,
            mcp: set.mcp,
            clients: Mutex::new(HashMap::new()),
            vars: set.vars,
            cancel,
        }
    }

    fn mcp_tool(&self, name: &str) -> Option<(&str, &McpServer, &McpTool)> {
        let (server_name, tool_name) = name.split_once('.')?;
        let (key, server) = self.mcp.get_key_value(server_name)?;
        let tool = server.tools.iter().find(|t| t.name == tool_name)?;
        Some((key.as_str(), server, tool))
    }

    fn mcp_request(
        &self,
        key: &str,
        server: &McpServer,
        tool: &McpTool,
        args: &Value,
    ) -> Result<Value, ToolFailure> {
        self.check()?;
        let known = self.clients.lock().unwrap().get(key).cloned();
        let client = match known {
            Some(client) => client,
            None => {
                let connection = self.connection(server.connection_id.as_deref())?.cloned();
                let client = Arc::new(McpClient::new(
                    self.net,
                    &server.url,
                    connection,
                    server.protocol.as_deref(),
                ));
                self.clients
                    .lock()
                    .unwrap()
                    .insert(key.to_string(), client.clone());
                client
            }
        };
        client.call_tool(&tool.name, args, &tool.input_schema)
    }

    fn custom_request(&self, tool: &CustomTool, args: &Value) -> Result<Value, ToolFailure> {
        self.check()?;
        let scope = json!({ "args": args, "$vars": self.vars });
        let dots = std::cell::Cell::new(false);
        let url = render(&tool.url, &|path| {
            let value = text_of(lookup(&scope, path));
            if path.starts_with("args.") {
                dots.set(dots.get() || value == "." || value == "..");
                utf8_percent_encode(&value, URL_VALUE).to_string()
            } else {
                value
            }
        });
        if dots.get() {
            return Err(refuse(
                "An argument that goes into the URL cannot be \".\" or \"..\".",
            ));
        }
        let headers = tool
            .headers
            .iter()
            .map(|(name, tpl)| (name.clone(), resolve_string(tpl, &scope)))
            .collect();
        let body = resolve_body(&tool.body, &scope);
        let reply = perform(
            self.net,
            HttpCall {
                method: &tool.method,
                url: &url,
                headers,
                body: body.as_ref(),
                timeout: Duration::from_secs(20),
                connection: self.connection(tool.connection_id.as_deref())?,
            },
        )?;
        Ok(json!({ "status": reply["status"], "body": reply["body"] }))
    }

    fn check(&self) -> Result<(), ToolFailure> {
        if self.cancel.load(Ordering::Relaxed) {
            return Err(refuse("The run was cancelled."));
        }
        Ok(())
    }

    fn connection(&self, id: Option<&str>) -> Result<Option<&Connection>, ToolFailure> {
        match id {
            None | Some("") => Ok(None),
            Some(id) => self.connections.get(id).map(Some).ok_or_else(|| {
                refuse(
                    "The connection of this request does not exist. Select it again in the node.",
                )
            }),
        }
    }

    fn http_request(&self, args: &Value) -> Result<Value, ToolFailure> {
        self.check()?;
        let headers = args
            .get("headers")
            .and_then(Value::as_object)
            .map(|map| {
                map.iter()
                    .map(|(k, v)| {
                        let value = match v {
                            Value::String(s) => s.clone(),
                            other => other.to_string(),
                        };
                        (k.clone(), value)
                    })
                    .collect()
            })
            .unwrap_or_default();
        let timeout = args
            .get("timeoutMs")
            .and_then(Value::as_u64)
            .unwrap_or(20_000)
            .clamp(100, 120_000);
        perform(
            self.net,
            HttpCall {
                method: args.get("method").and_then(Value::as_str).unwrap_or("GET"),
                url: args.get("url").and_then(Value::as_str).unwrap_or(""),
                headers,
                body: args.get("body"),
                timeout: Duration::from_millis(timeout),
                connection: self.connection(args.get("connectionId").and_then(Value::as_str))?,
            },
        )
    }
}

impl ToolHost for RunTools {
    fn spec(&self, name: &str) -> Option<ToolSpec> {
        if name == HTTP_TOOL {
            return Some(ToolSpec {
                name: name.to_string(),
                description: "Send an HTTP request.".into(),
                parameters: None,
            });
        }
        if let Some(tool) = self.custom.get(name) {
            return Some(ToolSpec {
                name: tool.name.clone(),
                description: tool.description.clone(),
                parameters: Some(tool.parameters.clone()),
            });
        }
        self.mcp_tool(name).map(|(_, _, tool)| ToolSpec {
            name: name.to_string(),
            description: tool.description.clone(),
            parameters: Some(tool.input_schema.clone()),
        })
    }

    fn run(&self, name: &str, args: &Value) -> Option<Result<Value, ToolFailure>> {
        if name == HTTP_TOOL {
            return Some(self.http_request(args));
        }
        if let Some(tool) = self.custom.get(name) {
            return Some(self.custom_request(tool, args));
        }
        self.mcp_tool(name)
            .map(|(key, server, tool)| self.mcp_request(key, server, tool, args))
    }
}

fn wanted_connections(graph: &WorkflowGraph) -> HashSet<String> {
    graph
        .nodes
        .iter()
        .filter_map(|node| match node {
            WorkflowNode::Http { config, .. } => config.connection_id.as_ref(),
            _ => None,
        })
        .map(|id| id.to_string())
        .filter(|id| !id.is_empty())
        .collect()
}

fn wanted_tools(graph: &WorkflowGraph) -> HashSet<String> {
    let mut names: HashSet<String> = HashSet::new();
    for node in &graph.nodes {
        match node {
            WorkflowNode::Agent { config, .. } => names.extend(config.tools.iter().cloned()),
            WorkflowNode::Tool { config, .. } => {
                names.insert(config.tool.clone());
            }
            _ => {}
        }
    }
    names.retain(|name| !is_builtin(name) && name != HTTP_TOOL);
    names
}

fn text_field(row: &Value, name: &str) -> String {
    row.get(name)
        .and_then(Value::as_str)
        .unwrap_or("")
        .to_string()
}

fn optional_field(row: &Value, name: &str) -> Option<String> {
    Some(text_field(row, name)).filter(|text| !text.is_empty())
}

pub fn connection_from(row: &Value) -> Connection {
    Connection {
        name: text_field(row, "name"),
        kind: text_field(row, "kind"),
        host: text_field(row, "host").to_lowercase(),
        param: optional_field(row, "param"),
        secret: text_field(row, "secret"),
    }
}

pub fn connection_secrets(connection: &Connection) -> Vec<String> {
    if connection.secret.is_empty() {
        return Vec::new();
    }
    let mut out = vec![connection.secret.clone()];
    match connection.kind.as_str() {
        "basic" => {
            let pair = format!(
                "{}:{}",
                connection.param.as_deref().unwrap_or(""),
                connection.secret
            );
            out.push(base64::engine::general_purpose::STANDARD.encode(pair));
        }
        "query" => {
            let encoded: String =
                url::form_urlencoded::byte_serialize(connection.secret.as_bytes()).collect();
            if encoded != connection.secret {
                out.push(encoded);
            }
        }
        _ => {}
    }
    out
}

fn custom_from(row: &Value) -> CustomTool {
    CustomTool {
        name: text_field(row, "name"),
        description: text_field(row, "description"),
        parameters: row
            .get("parameters")
            .filter(|value| value.is_object())
            .cloned()
            .unwrap_or_else(|| json!({ "type": "object", "properties": {} })),
        method: optional_field(row, "method").unwrap_or_else(|| "GET".into()),
        url: text_field(row, "url"),
        headers: row
            .get("headers")
            .and_then(Value::as_object)
            .map(|map| {
                map.iter()
                    .map(|(k, v)| (k.clone(), text_of(Some(v.clone()))))
                    .collect()
            })
            .unwrap_or_default(),
        body: text_field(row, "body"),
        connection_id: optional_field(row, "connectionId"),
    }
}

pub fn select(
    graph: &WorkflowGraph,
    custom: &[Value],
    servers: &[Value],
    connections: &Map<String, Value>,
    vars: &Value,
) -> ToolSet {
    let names = wanted_tools(graph);
    let mut wanted = wanted_connections(graph);
    let mut set = ToolSet {
        vars: vars.clone(),
        ..ToolSet::default()
    };
    for row in custom {
        let tool = custom_from(row);
        if !names.contains(&tool.name) {
            continue;
        }
        wanted.extend(tool.connection_id.clone());
        set.custom.insert(tool.name.clone(), tool);
    }
    let server_names: HashSet<&str> = names
        .iter()
        .filter(|name| !set.custom.contains_key(*name))
        .filter_map(|name| name.split_once('.').map(|(server, _)| server))
        .collect();
    for row in servers {
        let name = text_field(row, "name");
        if !server_names.contains(name.as_str()) {
            continue;
        }
        let server = McpServer {
            url: text_field(row, "url"),
            connection_id: optional_field(row, "connectionId"),
            protocol: optional_field(row, "protocol"),
            tools: mcp_tools_from(row.get("tools").unwrap_or(&Value::Null)),
        };
        wanted.extend(server.connection_id.clone());
        set.mcp.insert(name, server);
    }
    for id in wanted {
        if let Some(row) = connections.get(&id) {
            set.connections.insert(id, connection_from(row));
        }
    }
    set
}
