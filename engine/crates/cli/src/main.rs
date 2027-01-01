mod check;
mod code;
mod languages;
mod mcp;
mod output;
mod run;
mod signals;

use std::io::Read;
use std::process::ExitCode;

use serde_json::Value;

const USAGE: &str = "Usage: spndr-engine <run|check|mcp-list|languages|version>";

fn answer(handle: fn(&Value) -> Value) -> ExitCode {
    let mut text = String::new();
    let parsed = std::io::stdin()
        .read_to_string(&mut text)
        .map_err(|error| error.to_string())
        .and_then(|_| serde_json::from_str::<Value>(&text).map_err(|error| error.to_string()));
    let reply = match parsed {
        Ok(request) => handle(&request),
        Err(error) => serde_json::json!({
            "ok": false,
            "error": format!("The request of the engine is not correct. {error}"),
        }),
    };
    if output::print_line(&reply) {
        ExitCode::SUCCESS
    } else {
        ExitCode::FAILURE
    }
}

fn main() -> ExitCode {
    match std::env::args().nth(1).as_deref() {
        Some("run") => run::main(),
        Some("check") => answer(check::check),
        Some("mcp-list") => answer(mcp::list),
        Some("languages") => {
            if output::print_line(&languages::list()) {
                ExitCode::SUCCESS
            } else {
                ExitCode::FAILURE
            }
        }
        Some("version" | "--version") => {
            println!("spndr-engine {}", env!("CARGO_PKG_VERSION"));
            ExitCode::SUCCESS
        }
        _ => {
            eprintln!("{USAGE}");
            ExitCode::from(2)
        }
    }
}
