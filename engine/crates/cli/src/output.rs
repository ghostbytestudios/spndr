use std::io::Write;
use std::sync::Mutex;

use serde_json::{json, Value};
use switchyard_adapters::redact::Redactor;

pub fn print_line(value: &Value) -> bool {
    let mut stdout = std::io::stdout().lock();
    writeln!(stdout, "{value}")
        .and_then(|_| stdout.flush())
        .is_ok()
}

struct State {
    redactor: Redactor,
    finished: bool,
}

pub struct Output {
    state: Mutex<State>,
}

pub struct Ending {
    pub status: String,
    pub snapshot: Value,
    pub output: Value,
    pub error: Option<String>,
    pub tokens: i64,
}

impl Ending {
    pub fn without_cancel_error(mut self) -> Ending {
        if self.status == "cancelled" {
            self.error = None;
        }
        self
    }
}

impl Output {
    pub fn new(secrets: Vec<String>) -> Output {
        Output {
            state: Mutex::new(State {
                redactor: Redactor::new(secrets),
                finished: false,
            }),
        }
    }

    pub fn event(&self, event: &Value) -> bool {
        let mut state = self.state.lock().unwrap_or_else(|e| e.into_inner());
        if state.finished {
            return true;
        }
        state
            .redactor
            .push(event)
            .iter()
            .all(|event| print_line(&json!({ "type": "event", "event": event })))
    }

    pub fn finish(&self, ending: &Ending) -> bool {
        let mut state = self.state.lock().unwrap_or_else(|e| e.into_inner());
        if state.finished {
            return true;
        }
        state.finished = true;
        print_line(&json!({
            "type": "result",
            "status": ending.status,
            "snapshot": state.redactor.value(&ending.snapshot),
            "output": state.redactor.value(&ending.output),
            "error": ending.error.as_deref().map(|text| state.redactor.text(text)),
            "tokens": ending.tokens,
        }))
    }
}
