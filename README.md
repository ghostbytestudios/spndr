# Spndr

[![CI](https://github.com/ghostbytestudios/spndr/actions/workflows/ci.yml/badge.svg)](https://github.com/ghostbytestudios/spndr/actions/workflows/ci.yml)
[![License: GPL v3](https://img.shields.io/badge/license-GPL--3.0-blue)](LICENSE)

Spndr controls what your apps spend on AI models. It runs on your computer and has no account.

Your apps send their requests to Spndr on `127.0.0.1`. Spndr checks the daily and monthly cap of the app. Then it
replaces the `spndr_` token of the app with the real provider key and sends the request. Provider keys stay in the
keychain of your operating system. The usage log keeps tokens, cost, and status. It does not keep prompts or answers.

**Switchyard** is a second tab in the same app. In Switchyard you draw a workflow of agents, tools, and approvals, and you
run it. Each model call of a workflow goes through Spndr. Thus the caps, the approval queue, and the usage log also
apply to workflows.

## Dashboard

Run `spndr start`, open `http://127.0.0.1:8787/ui`, and enter the code from `spndr pair`. Spndr opens first. Use the
switch at the top of the sidebar to go to Switchyard.

<img alt="Spndr overview with month and today spend, a daily chart, cap bars, and requests that wait for approval" src="docs/screenshots/overview.png" width="880">

| Switchyard                                                                                                                                                       | Queue                                                                                                                                                                   |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| <img alt="A workflow on the Switchyard canvas with the node settings" src="docs/screenshots/switchyard.png" width="420"><br>Draw a workflow and run it. | <img alt="The approval queue with a held request and a workflow step" src="docs/screenshots/queue.png" width="420"><br>Requests and workflow steps that wait for you. |

The browser tests in `e2e/` make these pictures with the real app and a mock provider.

## Install from source

You need Go 1.26 or newer, Rust 1.85 or newer, Node.js 22 or newer, and pnpm 10. Node.js is only for the build of the dashboard. The
finished app does not use it.

```bash
make build
./bin/spndr start
./bin/spndr keys add openai
./bin/spndr apps add my-app
./bin/spndr caps set my-app daily 5
```

Keep the two programs `spndr` and `spndr-engine` in the same folder. `spndr-engine` runs the workflows. If it is
missing, Spndr works and Switchyard tells you that workflows cannot run.

`keys add` asks for the key in the terminal and does not show it. `apps add` prints the `spndr_` token once. Use that
token as the API key of an OpenAI-compatible client:

```bash
OPENAI_BASE_URL=http://127.0.0.1:8787/openai/v1
OPENAI_API_KEY=spndr_...
```

To try Spndr with a mock provider and no real key, run `bash examples/quickstart.sh`.

| Provider        | Base URL for the app                    | Credential             |
| --------------- | --------------------------------------- | ---------------------- |
| OpenAI          | `http://127.0.0.1:8787/openai/v1`       | `Bearer spndr_...`     |
| Anthropic       | `http://127.0.0.1:8787/anthropic`       | `x-api-key: spndr_...` |
| OpenRouter      | `http://127.0.0.1:8787/openrouter/v1`   | `Bearer spndr_...`     |
| Google Gemini   | `http://127.0.0.1:8787/gemini/v1beta`   | `x-goog-api-key: spndr_...` |
| Groq            | `http://127.0.0.1:8787/groq/v1`         | `Bearer spndr_...`     |
| Mistral         | `http://127.0.0.1:8787/mistral/v1`      | `Bearer spndr_...`     |
| Together AI     | `http://127.0.0.1:8787/together/v1`     | `Bearer spndr_...`     |
| DeepSeek        | `http://127.0.0.1:8787/deepseek/v1`     | `Bearer spndr_...`     |
| xAI             | `http://127.0.0.1:8787/xai/v1`          | `Bearer spndr_...`     |
| Ollama          | `http://127.0.0.1:8787/ollama`          | `Bearer spndr_...`     |
| Custom          | `http://127.0.0.1:8787/custom/v1`       | `Bearer spndr_...`     |

Ollama needs no provider key. A custom provider can have one.

## Upgrade from 1.0.0

Spndr 2 uses the same home folder, keys, apps, caps, and log. Stop the old version, then start the new one. Spndr makes
a copy of the database first (`spndr.sqlite.v3.bak`). If you used `spndr service install`, run it again, because the old
unit starts Node.js.

## Privacy

- Spndr listens on **127.0.0.1 only** and refuses each other `Host` header.
- Provider keys are in the **OS keychain** (service name `spndr`). Spndr does not write them to disk or to a log. If the
  keychain does not open, Spndr stops.
- Each app gets a **`spndr_` token**. Spndr shows it once and keeps only a SHA-256 hash and a hint of four characters.
- `spndr.sqlite` keeps the app, provider, model, tokens, cost, status, and time. It does **not** keep prompts or answers.
- Switchyard is different. To show you a run, it keeps the input, the output, and the steps of each run in
  `switchyard.sqlite` on your computer. The default is 30 days. You can change this time or delete a run.
- There is **no telemetry** and no account.

See [docs/privacy.md](docs/privacy.md) and [docs/threat-model.md](docs/threat-model.md).

## CLI

Global flags work before or after the command:

| Flag           | Meaning                               |
| -------------- | ------------------------------------- |
| `--json`       | Print one JSON object on stdout       |
| `--home <dir>` | Config directory (default `~/.spndr`) |

`SPNDR_HOME` sets the same directory. Files live there: `config.json`, `spndr.sqlite`, `switchyard.sqlite`,
`daemon.json`, `daemon.log`, and `admin-token` (mode `0600`). A `pricing.json` in that directory overrides the shipped price table.

| Command                                        | What it does                                                                |
| ---------------------------------------------- | --------------------------------------------------------------------------- |
| `spndr start [--port 8787] [--foreground]`     | Start the daemon. Default is to detach.                                     |
| `spndr stop`                                   | Stop it. Safe to run when it is already stopped.                            |
| `spndr status`                                 | Pid, port, and `/health`.                                                   |
| `spndr sessions revoke`                        | End every dashboard session. Pair the browser again.                        |
| `spndr keys add <provider> [--key <key>]`      | Store a provider key in the OS keychain.                                    |
| `spndr keys list`                              | Set or not set, plus the last four characters.                              |
| `spndr keys remove <provider>`                 | Delete a provider key.                                                      |
| `spndr apps add <name>`                        | Create an app and print its token once.                                     |
| `spndr apps list`                              | Apps, token hints, and caps.                                                |
| `spndr apps remove <name>`                     | Revoke a token. Usage history stays.                                        |
| `spndr caps set <app> daily <usd>`             | Set the daily cap. `monthly` works the same way.                            |
| `spndr caps set <app> --daily 5 --monthly 40`  | Set both.                                                                   |
| `spndr caps get <app>`                         | Show the caps.                                                              |
| `spndr caps clear <app> [--daily] [--monthly]` | Clear one or both. A missing flag clears both.                              |
| `spndr log [--tail 20] [--follow]`             | Recent usage rows. `--app`, `--provider`, `--status`, `--since`, `--until`. |
| `spndr log --csv usage.csv`                    | Export rows. `--csv -` writes to stdout.                                    |
| `spndr usage [--by app]`                       | Totals by `app`, `provider`, `model`, or `day`.                             |
| `spndr usage --csv spend.csv`                  | Export the summary.                                                         |
| `spndr providers list`                         | The providers that Spndr can use.                                           |
| `spndr providers custom --url <url> --input 1 --output 3` | Set one more OpenAI-compatible provider and its prices per million tokens. |
| `spndr workflows list`                         | The Switchyard workflows.                                                   |
| `spndr workflows run <workflow> --input "Hi" --wait` | Start a workflow and wait for the result.                             |
| `spndr workflows import <file>`                | Make a workflow from a JSON file. `export` writes one.                      |
| `spndr runs [id]`                              | The workflow runs, or one run.                                              |
| `spndr switchyard on` or `off`                 | Show or hide the Switchyard tab and stop its work.                          |
| `spndr service install`                        | Per-user launchd (macOS) or systemd (Linux) unit.                           |
| `spndr service uninstall`                      | Remove that unit.                                                           |

`keys`, `apps`, `caps`, `log`, and `usage` talk to the daemon over `http://127.0.0.1/api/v1`. Start it
first. The CLI sends the admin token from the home directory. The API and the SSE stream are described in [docs/api.md](docs/api.md).

Dollar amounts look like `5` or `12.50`. `0` blocks every request that has a non-zero estimate. Caps
reset at UTC midnight (daily) and UTC month start (monthly). Dates accept `YYYY-MM-DD` or a full
timestamp.

Exit code `0` means the command worked. Exit code `1` means it did not. `status` exits `0` even when
the daemon is stopped; the output says `running: false`.

More detail is in [docs/cli.md](docs/cli.md).

## Caps and prices

Before a request is forwarded, Spndr estimates input tokens from the JSON text (about 4 characters
each). Output tokens come from `max_tokens`, `max_completion_tokens`, `max_output_tokens`, or Ollama's
`num_predict`. When the app has a spend cap and none of those is set, the estimate uses the model's
maximum output, then Spndr lowers it — and writes that limit onto the request — until the worst case
fits the money still left under the cap. If one output token still does not fit, the daemon returns
**402** and does not call the provider. An app with no cap assumes 1024 output tokens when the request
sets no limit. The estimate, plus any in-flight reservation, is checked against the daily cap and then
the monthly cap:

```json
{
  "error": {
    "type": "spend_cap_exceeded",
    "message": "This request would exceed the daily spend cap for my-app. ...",
    "period": "daily",
    "capUsd": 5,
    "spentUsd": 4.9,
    "estimateUsd": 0.2
  }
}
```

After the provider responds, Spndr replaces the estimate with the usage block in the body or, for a
stream, in the last events. Chat Completions usage is `usage.prompt_tokens` /
`usage.completion_tokens`. The Responses API reports `usage` on the final object, and a stream puts
that object on `response.usage` inside `response.completed`. Anthropic usage is `input_tokens` and
`output_tokens`, plus `cache_creation_input_tokens` (1.25× the input price) and
`cache_read_input_tokens` (0.1×). OpenRouter's `usage.cost`, when present, is the logged dollar
amount. If a successful response has no usage block, the estimate is what gets logged and a `~`
appears in front of the cost in `spndr log`.

Prices come from `internal/core/pricing.json` (version 2, dated 2026-12-31). That table includes
`o1-pro` ($150 / $600 per million), `gpt-4.5-preview` ($75 / $150), `o3-pro` ($20 / $80), and the
OpenRouter id `openai/o1-pro`. A model that is not listed is priced at the most expensive known rate
for its provider (OpenAI and OpenRouter use the o1-pro tier) and the record says that the price is not known.
When the app has an approval rule, an unknown model is held even if the estimate is under the dollar
threshold. Copy the file to `~/.spndr/pricing.json` to override it. These numbers are for enforcement,
not an invoice.

Only token endpoints are priced. Other paths (images, audio, files, batches, fine-tunes) get **403**
`endpoint_not_priceable`, or a hold when an approval rule is set. `GET` and `HEAD`, including
`/v1/models`, are forwarded and recorded at $0. The allowlist is in [docs/proxy.md](docs/proxy.md).

Two requests at once cannot both pass a cap they would share. The reservation stays in force for the
whole request, including an approval wait, and is refreshed while that request is in flight. It is
removed when the response is settled. A hold opened before UTC midnight still counts against the new
day until it is released. A reservation left by a crash is dropped the next time the daemon starts, and
a hold that stops being refreshed stops counting after 15 minutes.

## Layout

| Path                  | What it is                                                                   |
| --------------------- | ---------------------------------------------------------------------------- |
| `cmd/spndr`           | The `spndr` program (Go).                                                    |
| `internal/daemon`     | The proxy and the control API (Go).                                          |
| `internal/core`, `store`, `keystore` | Prices, caps, sqlite, and the keychain (Go).                  |
| `internal/switchyard` | Workflows, runs, schedules, webhooks, and the public API (Go).               |
| `engine/`             | `spndr-engine`, the program that runs workflows (Rust).                      |
| `web/`                | The dashboard (React). The Go program contains the built files.              |
| `e2e/`                | Browser tests and pictures.                                                  |
| `examples/`           | A mock provider, a small client, and the offline quickstart.                 |

## Checks

`make check` runs all checks except the browser tests. CI runs the same checks on Linux, macOS, and Windows.

| Command            | What it proves                                                                        |
| ------------------ | ------------------------------------------------------------------------------------- |
| `make lint`        | Format, `go vet`, clippy, ESLint, and types.                                          |
| `make test`        | The tests of the Go app, the Rust engine, and the dashboard.                          |
| `make e2e`         | Real programs: caps and approvals apply to workflows, and a run continues after a restart. |
| `make quickstart`  | The offline quickstart works and no prompt is in the log.                             |
| `cd e2e && pnpm test` | The screens work in Chrome.                                                        |

No check calls a real provider.

## Contributing

See [CONTRIBUTING](.github/CONTRIBUTING.md). Security reports go through [SECURITY](.github/SECURITY.md),
not a public issue.

## License

© 2026 Ghostbyte Studios. Spndr is free software: you can share and change it under the
[GNU General Public License v3.0 or later](LICENSE).

Spndr contains code from Switchyard, which has the MIT licence: the workflow engine, the workflow screens, and the
examples. See [LICENSE-SWITCHYARD](LICENSE-SWITCHYARD).
