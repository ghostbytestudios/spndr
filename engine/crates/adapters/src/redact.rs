use std::collections::HashMap;
use std::sync::OnceLock;

use regex::Regex;
use serde_json::{json, Map, Value};

const MASK: &str = "[redacted]";
const MIN_SECRET: usize = 8;

fn patterns() -> &'static [Regex] {
    static PATTERNS: OnceLock<Vec<Regex>> = OnceLock::new();
    PATTERNS.get_or_init(|| {
        [
            r"sk-ant-[A-Za-z0-9_-]{10,}",
            r"sk-(proj-)?[A-Za-z0-9]{20,}",
            r"sk-or-[A-Za-z0-9_-]{20,}",
            r"gsk_[A-Za-z0-9]{20,}",
            r"xai-[A-Za-z0-9]{20,}",
            r"AIza[A-Za-z0-9_-]{30,}",
            r"spndr_[A-Za-z0-9_-]{20,}",
        ]
        .iter()
        .map(|pattern| Regex::new(pattern).unwrap())
        .collect()
    })
}

pub fn redact(text: &str, secrets: &[String]) -> String {
    let mut out = text.to_string();
    for secret in secrets {
        if secret.len() >= MIN_SECRET && out.contains(secret.as_str()) {
            out = out.replace(secret.as_str(), MASK);
        }
    }
    for re in patterns() {
        if re.is_match(&out) {
            out = re.replace_all(&out, MASK).into_owned();
        }
    }
    out
}

pub fn redact_value(value: &Value, secrets: &[String]) -> Value {
    match value {
        Value::String(text) => Value::String(redact(text, secrets)),
        Value::Array(items) => items
            .iter()
            .map(|item| redact_value(item, secrets))
            .collect(),
        Value::Object(map) => Value::Object(
            map.iter()
                .map(|(key, item)| (redact(key, secrets), redact_value(item, secrets)))
                .collect::<Map<String, Value>>(),
        ),
        other => other.clone(),
    }
}

pub fn order_secrets(mut secrets: Vec<String>) -> Vec<String> {
    secrets.retain(|secret| secret.len() >= MIN_SECRET);
    secrets.sort_by(|a, b| b.len().cmp(&a.len()).then_with(|| a.cmp(b)));
    secrets.dedup();
    secrets
}

pub struct Redactor {
    secrets: Vec<String>,
    held: HashMap<String, (String, Value)>,
}

impl Redactor {
    pub fn new(secrets: Vec<String>) -> Redactor {
        Redactor {
            secrets: order_secrets(secrets),
            held: HashMap::new(),
        }
    }

    pub fn text(&self, text: &str) -> String {
        redact(text, &self.secrets)
    }

    pub fn value(&self, value: &Value) -> Value {
        redact_value(value, &self.secrets)
    }

    fn open_tail(&self, text: &str) -> usize {
        let mut longest = 0;
        for secret in &self.secrets {
            let limit = secret.len().min(text.len() + 1);
            for size in (longest + 1..limit).rev() {
                if secret.is_char_boundary(size) && text.ends_with(&secret[..size]) {
                    longest = size;
                    break;
                }
            }
        }
        longest
    }

    fn release(&mut self, node: &str, out: &mut Vec<Value>) {
        if let Some((text, t)) = self.held.remove(node) {
            if !text.is_empty() {
                out.push(json!({ "type": "node.token", "nodeId": node, "text": self.text(&text), "t": t }));
            }
        }
    }

    pub fn push(&mut self, event: &Value) -> Vec<Value> {
        let mut out = Vec::new();
        let node = event.get("nodeId").and_then(Value::as_str);
        let is_token = event.get("type").and_then(Value::as_str) == Some("node.token");
        match (node, is_token) {
            (Some(node), true) => {
                let added = event.get("text").and_then(Value::as_str).unwrap_or("");
                let before = self.held.remove(node).map(|(text, _)| text);
                let text = before.unwrap_or_default() + added;
                let ready = self.text(&text);
                let keep = self.open_tail(&ready);
                let (now, later) = ready.split_at(ready.len() - keep);
                if !later.is_empty() {
                    let t = event.get("t").cloned().unwrap_or(json!(0));
                    self.held.insert(node.to_string(), (later.to_string(), t));
                }
                if !now.is_empty() {
                    let mut copy = event.clone();
                    copy["text"] = json!(now);
                    out.push(copy);
                }
            }
            (Some(node), false) => {
                self.release(node, &mut out);
                out.push(self.value(event));
            }
            (None, _) => {
                let mut nodes: Vec<String> = self.held.keys().cloned().collect();
                nodes.sort();
                for node in nodes {
                    self.release(&node, &mut out);
                }
                out.push(self.value(event));
            }
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn removes_known_key_shapes() {
        let text = "a sk-ant-abcdefghij1234 b gsk_abcdefghijklmnopqrstuvwx c";
        assert_eq!(redact(text, &[]), "a [redacted] b [redacted] c");
        assert_eq!(
            redact("x spndr_run_abcdefghijklmnop y", &[]),
            "x [redacted] y"
        );
    }

    #[test]
    fn removes_the_secrets_of_the_run() {
        let secrets = vec!["my-local-secret-42".to_string(), "short".to_string()];
        assert_eq!(
            redact("x my-local-secret-42 short", &secrets),
            "x [redacted] short"
        );
    }

    #[test]
    fn a_secret_with_quotes_does_not_stay_in_a_json_value() {
        let secrets = vec!["pass\"word\\1".to_string()];
        let value = json!({ "a": ["pass\"word\\1"], "pass\"word\\1": 1 });
        assert_eq!(
            redact_value(&value, &secrets),
            json!({ "a": ["[redacted]"], "[redacted]": 1 })
        );
    }

    #[test]
    fn a_secret_in_two_tokens_does_not_go_out() {
        let mut redactor = Redactor::new(vec!["my-local-secret-42".into()]);
        let token =
            |text: &str| json!({ "type": "node.token", "nodeId": "a", "text": text, "t": 1 });
        let mut out = Vec::new();
        for text in ["the key is my-lo", "cal-sec", "ret-42 and my", " name"] {
            out.extend(redactor.push(&token(text)));
        }
        out.extend(redactor.push(&json!({ "type": "node.completed", "nodeId": "a" })));
        let text: String = out.iter().filter_map(|e| e["text"].as_str()).collect();
        assert_eq!(text, "the key is [redacted] and my name");
        assert_eq!(out.last().unwrap()["type"], "node.completed");
    }

    #[test]
    fn held_text_goes_out_before_the_next_event_of_the_node() {
        let mut redactor = Redactor::new(vec!["my-local-secret-42".into()]);
        let token = json!({ "type": "node.token", "nodeId": "a", "text": "this is my", "t": 1 });
        assert_eq!(redactor.push(&token)[0]["text"], "this is ");
        let out = redactor.push(&json!({ "type": "node.completed", "nodeId": "a" }));
        assert_eq!(out[0]["text"], "my");
        assert_eq!(out.len(), 2);
    }
}
