use std::io::{BufRead, BufReader, Read};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

use serde_json::Value;
use switchyard_engine::RetryableErr;

use crate::net::NetPolicy;

pub struct ModelAccess {
    pub base_url: String,
    pub token: String,
    pub net: NetPolicy,
}

fn is_loopback(base_url: &str) -> bool {
    let Ok(parsed) = url::Url::parse(base_url.trim()) else {
        return false;
    };
    match parsed.host() {
        Some(url::Host::Ipv4(ip)) => ip.is_loopback(),
        Some(url::Host::Ipv6(ip)) => ip.is_loopback(),
        Some(url::Host::Domain(name)) => name.eq_ignore_ascii_case("localhost"),
        None => false,
    }
}

impl ModelAccess {
    pub fn root(&self) -> String {
        self.base_url.trim().trim_end_matches('/').to_string()
    }

    pub fn agent(&self) -> ureq::Agent {
        let net = NetPolicy {
            allow_private: self.net.allow_private || is_loopback(&self.base_url),
        };
        net.agent(0)
    }
}

pub fn model_of<'a>(requested: &'a str, fallback: &'a str) -> &'a str {
    let trimmed = requested.trim();
    if trimmed.is_empty() {
        fallback
    } else {
        trimmed
    }
}

fn retryable(status: u16) -> bool {
    status == 429 || status == 529 || status >= 500
}

fn reason_of(detail: &str) -> String {
    let named = serde_json::from_str::<Value>(detail).ok().and_then(|body| {
        let error = body.get("error")?;
        let message = error
            .get("message")
            .and_then(Value::as_str)
            .or_else(|| error.as_str())
            .filter(|text| !text.trim().is_empty())?;
        match error.get("param").and_then(Value::as_str) {
            Some(param) if !message.contains(param) => Some(format!("{message} ({param})")),
            _ => Some(message.to_string()),
        }
    });
    named
        .unwrap_or_else(|| detail.to_string())
        .chars()
        .take(500)
        .collect()
}

pub fn send(
    req: ureq::Request,
    body: &[u8],
    provider: &str,
) -> Result<ureq::Response, RetryableErr> {
    match req.send_bytes(body) {
        Ok(res) if res.status() >= 300 => Err(RetryableErr {
            message: format!(
                "{provider} returned {}. Switchyard does not follow a redirect for a model.",
                res.status()
            ),
            code: "redirect".into(),
            retryable: false,
        }),
        Ok(res) => Ok(res),
        Err(ureq::Error::Status(status, res)) => {
            let detail = reason_of(&res.into_string().unwrap_or_default());
            let message = if detail.is_empty() {
                format!("{provider} returned {status}")
            } else {
                format!("{provider} returned {status}: {detail}")
            };
            Err(RetryableErr {
                message,
                code: if status == 429 {
                    "rate_limited".into()
                } else {
                    "server_error".into()
                },
                retryable: retryable(status),
            })
        }
        Err(err) => Err(RetryableErr {
            message: format!("{provider} request failed: {err}"),
            code: "network".into(),
            retryable: true,
        }),
    }
}

pub struct SseReader {
    reader: BufReader<Box<dyn Read + Send + Sync + 'static>>,
    provider: String,
    cancel: Arc<AtomicBool>,
}

impl SseReader {
    pub fn new(res: ureq::Response, provider: &str, cancel: Arc<AtomicBool>) -> SseReader {
        SseReader {
            reader: BufReader::new(res.into_reader()),
            provider: provider.to_string(),
            cancel,
        }
    }

    pub fn next_event(&mut self) -> Result<Option<Value>, RetryableErr> {
        let mut line = String::new();
        loop {
            if self.cancel.load(Ordering::Relaxed) {
                return Err(RetryableErr {
                    message: "The run was cancelled.".into(),
                    code: "cancelled".into(),
                    retryable: false,
                });
            }
            line.clear();
            let size = self
                .reader
                .read_line(&mut line)
                .map_err(|err| RetryableErr {
                    message: format!(
                        "The answer of {} stopped before it was complete: {err}",
                        self.provider
                    ),
                    code: "network".into(),
                    retryable: true,
                })?;
            if size == 0 {
                return Ok(None);
            }
            let Some(rest) = line.trim_end_matches(['\r', '\n']).strip_prefix("data:") else {
                continue;
            };
            let data = rest.trim();
            if data == "[DONE]" {
                return Ok(None);
            }
            let Ok(event) = serde_json::from_str::<Value>(data) else {
                continue;
            };
            if event.get("error").is_some_and(|error| !error.is_null()) {
                return Err(RetryableErr {
                    message: format!("{} stopped its answer: {}", self.provider, reason_of(data)),
                    code: "server_error".into(),
                    retryable: true,
                });
            }
            return Ok(Some(event));
        }
    }
}
