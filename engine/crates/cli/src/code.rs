use std::path::PathBuf;
use std::sync::atomic::AtomicBool;
use std::sync::Arc;

use serde_json::Value;
use switchyard_adapters::sandbox::CodeSecrets;
use switchyard_engine::{CodeEvent, CodeFailure, CodeRequest, CodeResult, CodeRunner};

const CODE_OFF: &str =
    "Code nodes are off. You can turn them on in Settings, on the Switchyard tab.";

fn failure(message: &str) -> CodeFailure {
    CodeFailure {
        message: message.to_string(),
        retryable: false,
        logs: Vec::new(),
    }
}

struct Unavailable(String);

impl CodeRunner for Unavailable {
    fn run(
        &self,
        _: &CodeRequest,
        _: &mut dyn FnMut(CodeEvent),
    ) -> Result<CodeResult, CodeFailure> {
        Err(failure(&self.0))
    }
}

pub fn runner(
    settings: &Value,
    secrets: CodeSecrets,
    cancel: Arc<AtomicBool>,
) -> Box<dyn CodeRunner> {
    if settings.get("enabled") != Some(&Value::Bool(true)) {
        return Box::new(Unavailable(CODE_OFF.into()));
    }
    let dir = |name: &str| {
        settings
            .get(name)
            .and_then(Value::as_str)
            .map(PathBuf::from)
            .filter(|path| path.is_absolute())
    };
    match (dir("workDir"), dir("cacheDir")) {
        (Some(work), Some(cache)) => open(work, cache, secrets, cancel),
        _ => Box::new(Unavailable(
            "The engine has no folder for code nodes.".into(),
        )),
    }
}

#[cfg(not(unix))]
fn open(_: PathBuf, _: PathBuf, _: CodeSecrets, _: Arc<AtomicBool>) -> Box<dyn CodeRunner> {
    Box::new(Unavailable("Code nodes need macOS or Linux.".into()))
}

#[cfg(unix)]
fn open(
    work: PathBuf,
    cache: PathBuf,
    secrets: CodeSecrets,
    cancel: Arc<AtomicBool>,
) -> Box<dyn CodeRunner> {
    use switchyard_runner::config::{Config, SLOTS};
    use switchyard_runner::slots::Slots;
    match Config::new(work, cache) {
        Ok(config) => Box::new(local::LocalRunner {
            config,
            slots: Slots::new(SLOTS),
            secrets,
            cancel,
        }),
        Err(message) => Box::new(Unavailable(message)),
    }
}

#[cfg(unix)]
mod local {
    use std::sync::atomic::Ordering;

    use switchyard_adapters::sandbox::environment;
    use switchyard_engine::CodeLog;
    use switchyard_runner::config::Config;
    use switchyard_runner::exec::Event;
    use switchyard_runner::run::{run_with, RunRequest};
    use switchyard_runner::slots::Slots;

    use super::*;

    pub struct LocalRunner {
        pub config: Config,
        pub slots: Slots,
        pub secrets: CodeSecrets,
        pub cancel: Arc<AtomicBool>,
    }

    impl CodeRunner for LocalRunner {
        fn run(
            &self,
            request: &CodeRequest,
            on_event: &mut dyn FnMut(CodeEvent),
        ) -> Result<CodeResult, CodeFailure> {
            let env = environment(&self.secrets, &request.secrets)
                .map_err(|message| failure(&message))?;
            let job = RunRequest {
                language: request.language.clone(),
                code: request.code.clone(),
                packages: request.packages.clone(),
                context: request.context.clone(),
                timeout_ms: request.timeout_ms.max(0) as u64,
                memory_mb: request.memory_mb.max(0) as u64,
                env: env.into_iter().collect(),
            };
            let slot = self.slots.wait();
            if self.cancel.load(Ordering::Relaxed) {
                return Err(failure("The run was cancelled."));
            }
            let response = run_with(&self.config, slot.index, &job, &mut |event| {
                match event {
                    Event::Log(log) => on_event(CodeEvent::Log(CodeLog {
                        stream: log.stream,
                        text: log.text,
                    })),
                    Event::Text(text) => on_event(CodeEvent::Text(text)),
                    Event::Usage {
                        input_tokens,
                        output_tokens,
                    } => on_event(CodeEvent::Usage {
                        input_tokens: input_tokens as i64,
                        output_tokens: output_tokens as i64,
                    }),
                    Event::Tick => {}
                }
                !self.cancel.load(Ordering::Relaxed)
            });
            if response.ok {
                return Ok(CodeResult {
                    output: response.output.unwrap_or(Value::Null),
                    logs: Vec::new(),
                });
            }
            Err(CodeFailure {
                message: response.error.unwrap_or_else(|| "The code failed.".into()),
                retryable: response.retryable,
                logs: Vec::new(),
            })
        }
    }
}
