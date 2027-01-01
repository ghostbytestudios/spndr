# CLI examples

The command list is in the [README](../README.md#cli). These are the flows that are easy to get wrong.

## Caps

```bash
spndr caps set cursor daily 5
spndr caps set cursor monthly 40
spndr caps set cursor --daily 5 --monthly 40
spndr caps get cursor
spndr caps clear cursor --daily
spndr caps clear cursor
```

`--json` prints `dailyUsd` and `monthlyUsd`. `null` means that period is not capped.

A cap of `0` rejects any request whose estimate is above zero. Clearing a cap removes the limit for
that period. It does not delete past usage.

## Usage and export

```bash
spndr log --tail 50 --provider openai --since 2026-11-01
spndr log --follow
spndr log --csv -
spndr usage --by day --app cursor
spndr usage --by model --csv spend.csv
```

`spndr usage` skips rows whose status is `rejected` (the cap blocked them, and the cost is zero).
`spndr log` shows those rows. Neither command has a column for prompt or completion text.

CSV cells that start with `=`, `+`, `-`, or `@` are prefixed so a spreadsheet does not treat a model
name as a formula.

## Daemon

```bash
spndr start
spndr start --port 8790 --foreground
spndr status
spndr stop
```

`--foreground` stays attached and writes the process log to the terminal as well as
`~/.spndr/daemon.log`. Without it, Spndr detaches and returns once `/health` answers.

`spndr status` prints the pid and port from `daemon.json` and the JSON from `/health`. If the pid is
gone, the state file is removed and the status is "not running".

`spndr stop` signals that pid only after `/health` echoes the nonce from `daemon.json` (or, if the
port does not answer, the command line is this Spndr program). A reused pid is not signaled. When a
user service is installed, stop uses `launchctl bootout` on macOS and `systemctl --user stop` on
Linux. The launchd job restarts only after an unsuccessful exit, and `Restart=on-failure` does not
start the systemd unit again after that stop or a zero exit.

## Keys

These commands, and apps, caps, log, usage, and approvals, need the daemon running (`spndr start`). The CLI reads `~/.spndr/admin-token` and sends it as a bearer token. The daemon creates that file, mode `0600`, the first time it starts.

```bash
spndr keys add openai
spndr keys add anthropic --key "$ANTHROPIC_API_KEY"
spndr keys list
spndr keys remove openai
```

The key is not printed back. `keys list` shows the last four characters so you can tell two keys
apart. Ollama is listed as "not required".

Do not set `SPNDR_KEYSTORE=memory` on a machine where the keys are real. That variable is how CI and
`examples/quickstart.sh` run without a keychain.

## Dashboard sessions

```bash
spndr pair
spndr sessions revoke
```

`spndr pair` prints a new pairing code. The code expires after 10 minutes, works once, and the
dashboard accepts either case. Five wrong attempts discard it. `spndr sessions revoke` deletes every
dashboard session in the home directory. A browser that was paired has to pair again. The command
does not need the daemon to be running. The server also expires a session after 30 days.

## Workflows

```bash
spndr workflows list
spndr workflows run "Customer reply" --input "I was charged twice." --wait
spndr workflows export "Customer reply" reply.json
spndr workflows import reply.json
spndr runs
spndr runs <run-id>
spndr switchyard off
```

A workflow argument is a name or an id. `--wait` stays until the run stops or waits for an approval. `spndr switchyard off`
stops new runs, schedules, and webhooks. It does not delete data, and the proxy continues.

## A custom provider

```bash
spndr providers custom --url https://models.example.com --input 1 --output 3
spndr keys add custom
```

The two numbers are the prices in US dollars for one million input tokens and one million output tokens. Spndr uses them
for each model of this provider. The address must answer OpenAI-compatible requests under `/v1`.
