# spndr-engine

This folder has the Rust part of Spndr. It runs the workflows of the Switchyard tab.
The Go program starts one `spndr-engine` process for each run. The two programs exchange one JSON value on each line.

## Crates

- `crates/core`: the workflow engine. It checks a graph, adds the default values and runs the nodes.
- `crates/adapters`: the model providers, the HTTP tools, the MCP client, the network rules and the removal of secrets.
- `crates/runner`: the code runner. It runs the code of code nodes in child processes with limits.
- `crates/cli`: the `spndr-engine` program.

## Commands

| Command | Input | Output |
| --- | --- | --- |
| `spndr-engine run` | The run request on the first line. Keep the input open. Write `{"type":"cancel"}` or close the input to cancel the run. | One line for each event, then one result line. |
| `spndr-engine check` | `{"graph":{},"example":false}` | The complete graph, or the problem and the id of its node. |
| `spndr-engine mcp-list` | `{"url":"","connection":null,"net":{"allowPrivate":false}}` | The tools of an MCP server. |
| `spndr-engine languages` | Nothing | The languages that code nodes can use on this computer. |
| `spndr-engine version` | Nothing | The version. |

## Rules

- The engine reads no database and no configuration file. Everything comes in the request.
- A model call goes to the base URL in the request. Spndr gives the address of its own proxy and a token for the run.
- The engine removes the run token, the connection secrets and common key formats from all output.
- The engine does not call private addresses unless the request permits it. The exception is a model base URL on this computer.
- Code nodes run as the same user as Spndr, with an empty environment, a time limit and a memory limit. They are not a full sandbox. When the engine runs as root, each code node gets a separate user id.
- Code nodes need macOS or Linux.

## Build and test

```sh
cargo build --release
cargo test --workspace
cargo clippy --workspace --all-targets -- -D warnings
```

The tests of code nodes need Python 3 and Node.js 22.18 or later.

`crates/core/schema/workflow.schema.json` is the format of a workflow. `crates/core/src/schema.rs` is its Rust form. If you change one, change the other.

## Licence

`crates/core`, `crates/adapters` and `crates/runner` come from Switchyard and keep its MIT licence. See `LICENSE-SWITCHYARD`.
`crates/cli` has the licence of Spndr.
