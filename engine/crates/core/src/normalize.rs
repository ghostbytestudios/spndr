use std::collections::{HashMap, HashSet};
use std::sync::{Mutex, OnceLock};

use serde_json::{json, Map, Value};

use crate::graph::validate_graph;
use crate::schema::WorkflowGraph;
use crate::tools::is_builtin;

const SCHEMA: &str = include_str!("../schema/workflow.schema.json");
const SIMULATED_MODEL: &str = "simulated";

#[derive(Clone, Debug, PartialEq)]
pub struct WorkflowProblem {
    pub message: String,
    pub node_id: Option<String>,
}

impl WorkflowProblem {
    fn new(message: impl Into<String>, node_id: Option<&str>) -> WorkflowProblem {
        WorkflowProblem {
            message: message.into(),
            node_id: node_id.map(str::to_string),
        }
    }
}

fn schema() -> &'static Value {
    static PARSED: OnceLock<Value> = OnceLock::new();
    PARSED.get_or_init(|| serde_json::from_str(SCHEMA).unwrap_or(Value::Null))
}

fn matches(pattern: &str, text: &str) -> bool {
    static CACHE: OnceLock<Mutex<HashMap<String, Option<regress::Regex>>>> = OnceLock::new();
    let mut cache = CACHE
        .get_or_init(Default::default)
        .lock()
        .unwrap_or_else(|e| e.into_inner());
    cache
        .entry(pattern.to_string())
        .or_insert_with(|| regress::Regex::new(pattern).ok())
        .as_ref()
        .is_some_and(|regex| regex.find(text).is_some())
}

fn trims(kind: &str, path: &str) -> bool {
    matches!(
        (kind, path),
        ("schedule", "config.cron" | "config.timezone")
            | (
                "agent" | "model_router",
                "config.modelName" | "config.fallbacks.modelName"
            )
            | ("http", "config.url")
            | (
                "model_router",
                "config.routes.route" | "config.defaultRoute"
            )
            | ("foreach", "config.items")
            | ("subworkflow", "config.workflowId" | "config.items")
            | ("code", "config.packages")
    )
}

fn advice(kind: &str, path: &str) -> Option<&'static str> {
    Some(match (kind, path) {
        (_, "id") => "An id has small letters, digits and _, starts with a letter and has 40 characters at most.",
        ("schedule", "config.cron") => "A schedule needs a cron expression.",
        ("http", "config.url") => "An HTTP request needs a URL.",
        ("model_router", "config.routes.route") => "A route needs a name.",
        ("model_router", "config.defaultRoute") => "The model router needs a default route.",
        ("foreach", "config.items") => "A for-each node needs a list.",
        ("loop", "config.until") => "A loop node needs a condition.",
        ("subworkflow", "config.workflowId") => "Select a workflow.",
        ("code", "config.code") => "A code node needs code.",
        ("code", "config.packages") => {
            "A package has a name and an optional version rule, without spaces."
        }
        ("code", "config.secrets.name") => "The name of a secret has capital letters, digits and underscores, and starts with a letter.",
        ("code", "config.secrets.id") => "Select a connection or a model.",
        ("code", "config.tool.name") => "The name of a tool has small letters, digits and underscores, and starts with a letter.",
        ("code", "config.tool.description") => {
            "A tool needs a description. The model reads it."
        }
        _ => return None,
    })
}

fn label(path: &str) -> &str {
    path.strip_prefix("config.").unwrap_or(path)
}

fn kind_name(value: &Value) -> &'static str {
    match value {
        Value::Null => "null",
        Value::Bool(_) => "a true or false value",
        Value::Number(_) => "a number",
        Value::String(_) => "text",
        Value::Array(_) => "a list",
        Value::Object(_) => "an object",
    }
}

struct Walk<'a> {
    kind: &'a str,
}

impl Walk<'_> {
    fn wrong(&self, path: &str, wanted: &str, value: &Value) -> String {
        format!(
            "\"{}\" must be {wanted}, but it is {}.",
            label(path),
            kind_name(value)
        )
    }

    fn empty(&self, path: &str, otherwise: String) -> String {
        advice(self.kind, path)
            .map(str::to_string)
            .unwrap_or(otherwise)
    }

    fn walk(&self, schema: &Value, value: &Value, path: &str) -> Result<Value, String> {
        if let Some(fixed) = schema.get("const") {
            return if fixed == value {
                Ok(value.clone())
            } else {
                Err(format!("\"{}\" must be {fixed}.", label(path)))
            };
        }
        let out = match schema.get("type").and_then(Value::as_str) {
            Some("object") => self.object(schema, value, path)?,
            Some("array") => self.array(schema, value, path)?,
            Some("string") => self.string(schema, value, path)?,
            Some("integer") => self.number(schema, value, path, true)?,
            Some("number") => self.number(schema, value, path, false)?,
            Some("boolean") if !value.is_boolean() => {
                return Err(self.wrong(path, "true or false", value));
            }
            _ => value.clone(),
        };
        if let Some(allowed) = schema.get("enum").and_then(Value::as_array) {
            if !allowed.contains(&out) {
                let names: Vec<String> = allowed.iter().map(Value::to_string).collect();
                return Err(format!(
                    "\"{}\" must be one of {}.",
                    label(path),
                    names.join(", ")
                ));
            }
        }
        Ok(out)
    }

    fn object(&self, schema: &Value, value: &Value, path: &str) -> Result<Value, String> {
        let Some(map) = value.as_object() else {
            return Err(self.wrong(path, "an object", value));
        };
        let join = |name: &str| {
            if path.is_empty() {
                name.to_string()
            } else {
                format!("{path}.{name}")
            }
        };
        let empty = Map::new();
        let properties = schema
            .get("properties")
            .and_then(Value::as_object)
            .unwrap_or(&empty);
        let required = |name: &str| {
            schema
                .get("required")
                .and_then(Value::as_array)
                .is_some_and(|list| list.iter().any(|item| item == name))
        };
        let mut out = Map::new();
        for (name, rule) in properties {
            let place = join(name);
            match (map.get(name), rule.get("default")) {
                (Some(found), _) => {
                    out.insert(name.clone(), self.walk(rule, found, &place)?);
                }
                (None, Some(default)) => {
                    out.insert(name.clone(), default.clone());
                }
                (None, None) if required(name) => {
                    return Err(self.empty(&place, format!("\"{}\" is missing.", label(&place))));
                }
                _ => {}
            }
        }
        let rest = schema.get("additionalProperties");
        if rest == Some(&Value::Bool(false)) {
            return Ok(Value::Object(out));
        }
        for (name, found) in map {
            if properties.contains_key(name) {
                continue;
            }
            let item = match rest {
                Some(rule @ Value::Object(_)) => self.walk(rule, found, &join(name))?,
                _ => found.clone(),
            };
            out.insert(name.clone(), item);
        }
        Ok(Value::Object(out))
    }

    fn array(&self, schema: &Value, value: &Value, path: &str) -> Result<Value, String> {
        let Some(items) = value.as_array() else {
            return Err(self.wrong(path, "a list", value));
        };
        let bound = |name: &str| schema.get(name).and_then(Value::as_u64);
        if let Some(min) = bound("minItems").filter(|min| (items.len() as u64) < *min) {
            return Err(self.empty(
                path,
                format!("\"{}\" needs {min} or more items.", label(path)),
            ));
        }
        if let Some(max) = bound("maxItems").filter(|max| (items.len() as u64) > *max) {
            return Err(format!("\"{}\" can have {max} items at most.", label(path)));
        }
        let Some(rule) = schema.get("items").filter(|rule| rule.is_object()) else {
            return Ok(value.clone());
        };
        items
            .iter()
            .map(|item| self.walk(rule, item, path))
            .collect::<Result<Vec<Value>, String>>()
            .map(Value::Array)
    }

    fn string(&self, schema: &Value, value: &Value, path: &str) -> Result<Value, String> {
        let Some(text) = value.as_str() else {
            return Err(self.wrong(path, "text", value));
        };
        let text = if trims(self.kind, path) {
            text.trim()
        } else {
            text
        };
        let size = text.encode_utf16().count() as u64;
        let bound = |name: &str| schema.get(name).and_then(Value::as_u64);
        if let Some(min) = bound("minLength").filter(|min| size < *min) {
            let text = if min == 1 {
                format!("\"{}\" cannot be empty.", label(path))
            } else {
                format!("\"{}\" needs {min} or more characters.", label(path))
            };
            return Err(self.empty(path, text));
        }
        if let Some(max) = bound("maxLength").filter(|max| size > *max) {
            return Err(format!(
                "\"{}\" can have {max} characters at most.",
                label(path)
            ));
        }
        if let Some(pattern) = schema.get("pattern").and_then(Value::as_str) {
            if !matches(pattern, text) {
                return Err(self.empty(
                    path,
                    format!("\"{}\" does not have the correct format.", label(path)),
                ));
            }
        }
        Ok(json!(text))
    }

    fn number(
        &self,
        schema: &Value,
        value: &Value,
        path: &str,
        whole: bool,
    ) -> Result<Value, String> {
        let wanted = if whole { "a whole number" } else { "a number" };
        let Some(number) = value.as_f64() else {
            return Err(self.wrong(path, wanted, value));
        };
        if whole && number.fract() != 0.0 {
            return Err(format!("\"{}\" must be a whole number.", label(path)));
        }
        let bound = |name: &str| schema.get(name).filter(|limit| limit.is_number());
        if let Some(min) = bound("minimum").filter(|min| number < min.as_f64().unwrap_or(number)) {
            return Err(format!("\"{}\" cannot be less than {min}.", label(path)));
        }
        if let Some(max) = bound("maximum").filter(|max| number > max.as_f64().unwrap_or(number)) {
            return Err(format!("\"{}\" cannot be more than {max}.", label(path)));
        }
        if whole && !value.is_i64() && !value.is_u64() {
            return Ok(json!(number as i64));
        }
        Ok(value.clone())
    }
}

fn reserved_secret(name: &str) -> bool {
    matches!(
        name,
        "PATH" | "HOME" | "TMPDIR" | "LANG" | "LD_PRELOAD" | "LD_LIBRARY_PATH"
    ) || name.starts_with("PYTHON")
        || name.starts_with("NODE_")
}

fn check_secrets(node: &Value) -> Result<(), String> {
    let mut seen = HashSet::new();
    let list = node.pointer("/config/secrets").and_then(Value::as_array);
    for secret in list.into_iter().flatten() {
        let name = secret.get("name").and_then(Value::as_str).unwrap_or("");
        if reserved_secret(name) {
            return Err(format!(
                "The sandbox keeps the name {name} for its own use."
            ));
        }
        if !seen.insert(name) {
            return Err("Each secret needs a different name.".into());
        }
    }
    Ok(())
}

fn normalize_node(rules: &[Value], node: &Value) -> Result<Value, WorkflowProblem> {
    let id = node.get("id").and_then(Value::as_str);
    let name = node
        .get("name")
        .and_then(Value::as_str)
        .filter(|name| !name.is_empty())
        .or(id)
        .unwrap_or("?");
    let problem =
        |reason: String| WorkflowProblem::new(format!("The node \"{name}\": {reason}"), id);
    let kind = node.get("type").and_then(Value::as_str).unwrap_or("");
    let rule = rules
        .iter()
        .find(|rule| {
            rule.pointer("/properties/type/const")
                .and_then(Value::as_str)
                == Some(kind)
        })
        .ok_or_else(|| problem(format!("The type \"{kind}\" does not exist.")))?;
    let out = Walk { kind }.walk(rule, node, "").map_err(problem)?;
    if kind == "code" {
        check_secrets(&out).map_err(problem)?;
    }
    Ok(out)
}

pub fn normalize_graph(graph: &Value) -> Result<Value, WorkflowProblem> {
    let root = schema();
    let Some(map) = graph.as_object() else {
        return Err(WorkflowProblem::new(
            "The workflow must be an object.",
            None,
        ));
    };
    let plain = Walk { kind: "" };
    let list = |name: &str| {
        map.get(name).and_then(Value::as_array).ok_or_else(|| {
            WorkflowProblem::new(format!("The workflow has no list of {name}."), None)
        })
    };
    let nodes = list("nodes")?;
    if nodes.is_empty() {
        return Err(WorkflowProblem::new("The workflow has no nodes.", None));
    }
    let rules = root
        .pointer("/properties/nodes/items/oneOf")
        .and_then(Value::as_array)
        .map(Vec::as_slice)
        .unwrap_or(&[]);
    let nodes: Vec<Value> = nodes
        .iter()
        .map(|node| normalize_node(rules, node))
        .collect::<Result<_, _>>()?;
    let rule = root
        .pointer("/properties/edges/items")
        .unwrap_or(&Value::Null);
    let edges: Vec<Value> = list("edges")?
        .iter()
        .map(|edge| {
            let id = edge.get("id").and_then(Value::as_str).unwrap_or("?");
            plain
                .walk(rule, edge, "")
                .map_err(|reason| WorkflowProblem::new(format!("Edge {id}: {reason}"), None))
        })
        .collect::<Result<_, _>>()?;
    let state = match map.get("state") {
        None => json!({}),
        Some(state) if state.is_object() => state.clone(),
        Some(_) => {
            return Err(WorkflowProblem::new(
                "The state of the workflow must be an object.",
                None,
            ))
        }
    };
    Ok(json!({ "nodes": nodes, "edges": edges, "state": state }))
}

fn example_only(node: &Value) -> Option<String> {
    let name = node.get("name").and_then(Value::as_str).unwrap_or("");
    let kind = node.get("type").and_then(Value::as_str).unwrap_or("");
    if kind == "agent" || kind == "model_router" {
        if node.pointer("/config/model").and_then(Value::as_str) == Some(SIMULATED_MODEL) {
            return Some(format!(
                "The node \"{name}\" has no model. Select a model in the node settings."
            ));
        }
        let fallback = node
            .pointer("/config/fallbacks")
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
            .any(|item| item.get("model").and_then(Value::as_str) == Some(SIMULATED_MODEL));
        if fallback {
            return Some(format!(
                "The node \"{name}\" has a fallback with no model. Select a model for the fallback or remove the fallback."
            ));
        }
    }
    let listed = match kind {
        "agent" => node.pointer("/config/tools").and_then(Value::as_array),
        _ => None,
    };
    let single = match kind {
        "tool" => node.pointer("/config/tool"),
        _ => None,
    };
    listed
        .into_iter()
        .flatten()
        .chain(single)
        .filter_map(Value::as_str)
        .find(|tool| is_builtin(tool))
        .map(|tool| {
            format!(
                "The node \"{name}\" uses the sample tool {tool}. Sample tools are only for examples. Select a different tool."
            )
        })
}

pub fn check_workflow(
    graph: &Value,
    example: bool,
) -> Result<(Value, WorkflowGraph), WorkflowProblem> {
    let normalized = normalize_graph(graph)?;
    let parsed: WorkflowGraph = serde_json::from_value(normalized.clone()).map_err(|error| {
        WorkflowProblem::new(
            format!("The workflow does not have the correct format: {error}"),
            None,
        )
    })?;
    validate_graph(&parsed).map_err(|error| WorkflowProblem::new(error.0, None))?;
    if !example {
        let nodes = normalized.get("nodes").and_then(Value::as_array);
        for node in nodes.into_iter().flatten() {
            if let Some(message) = example_only(node) {
                let id = node.get("id").and_then(Value::as_str);
                return Err(WorkflowProblem::new(message, id));
            }
        }
    }
    Ok((normalized, parsed))
}
