use std::collections::HashMap;

use serde_json::{Map, Value};
use switchyard_engine::schema::WorkflowNode;
use switchyard_engine::{CodeSecret, WorkflowGraph};

#[derive(Clone, Debug, Default)]
pub struct SecretValue {
    pub value: String,
    pub base_url: Option<String>,
    pub model: Option<String>,
}

pub type CodeSecrets = HashMap<(String, String), SecretValue>;

pub fn select(
    graph: &WorkflowGraph,
    connections: &Map<String, Value>,
    models: &Map<String, Value>,
) -> CodeSecrets {
    let wanted = graph.nodes.iter().filter_map(|node| match node {
        WorkflowNode::Code { config, .. } => Some(config.secrets.iter()),
        _ => None,
    });
    let text = |row: &Value, name: &str| {
        row.get(name)
            .and_then(Value::as_str)
            .filter(|text| !text.is_empty())
            .map(str::to_string)
    };
    let mut out = CodeSecrets::new();
    for secret in wanted.flatten() {
        let kind = secret.kind.to_string();
        let id = secret.id.to_string();
        let found = if kind == "model" {
            models.get(&id).map(|row| SecretValue {
                value: text(row, "token").unwrap_or_default(),
                base_url: text(row, "baseUrl"),
                model: text(row, "defaultModel"),
            })
        } else {
            connections.get(&id).map(|row| SecretValue {
                value: text(row, "secret").unwrap_or_default(),
                ..SecretValue::default()
            })
        };
        if let Some(found) = found {
            out.insert((kind, id), found);
        }
    }
    out
}

pub fn environment(
    secrets: &CodeSecrets,
    wanted: &[CodeSecret],
) -> Result<Vec<(String, String)>, String> {
    let mut env = Vec::new();
    for secret in wanted {
        let found = secrets
            .get(&(secret.kind.clone(), secret.id.clone()))
            .ok_or_else(|| {
                format!(
                    "The secret {} is not available. Select its {} again in the node.",
                    secret.name,
                    if secret.kind == "model" {
                        "model"
                    } else {
                        "connection"
                    }
                )
            })?;
        env.push((secret.name.clone(), found.value.clone()));
        for (suffix, extra) in [("_BASE_URL", &found.base_url), ("_MODEL", &found.model)] {
            if let Some(extra) = extra {
                env.push((format!("{}{suffix}", secret.name), extra.clone()));
            }
        }
    }
    Ok(env)
}
