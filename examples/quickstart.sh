#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLI="${SPNDR_BIN:-$ROOT/bin/spndr}"
if [[ ! -x "$CLI" ]]; then
  echo "Build Spndr first: make build" >&2
  exit 1
fi

TMP="$(mktemp -d)"
MOCK_PID=""
cleanup() {
  if [[ -n "${SPNDR_HOME:-}" ]]; then
    "$CLI" stop >/dev/null 2>&1 || true
  fi
  if [[ -n "$MOCK_PID" ]]; then
    kill "$MOCK_PID" >/dev/null 2>&1 || true
    wait "$MOCK_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

PORT_FILE="$TMP/mock.port"
node "$ROOT/examples/mock-openai.mjs" "$PORT_FILE" &
MOCK_PID=$!
for _ in $(seq 1 50); do
  if [[ -f "$PORT_FILE" ]]; then
    break
  fi
  sleep 0.1
done
if [[ ! -f "$PORT_FILE" ]]; then
  echo "The mock provider did not start." >&2
  exit 1
fi
MOCK_PORT="$(cat "$PORT_FILE")"

export SPNDR_HOME="$TMP/home"
export SPNDR_KEYSTORE=memory
export SPNDR_UPSTREAM_OPENAI="http://127.0.0.1:${MOCK_PORT}"

DAEMON_PORT="$(node -e 'const net = require("net"); const server = net.createServer(); server.listen(0, "127.0.0.1", () => { process.stdout.write(String(server.address().port)); server.close(); });')"
"$CLI" start --port "$DAEMON_PORT"

"$CLI" keys add openai --key sk-test-not-real >/dev/null
APP_JSON="$("$CLI" --json apps add demo)"
TOKEN="$(node --input-type=module -e 'const parsed = JSON.parse(process.argv[1]); if (!parsed.token) process.exit(1); process.stdout.write(parsed.token)' "$APP_JSON")"
"$CLI" caps set demo daily 5 >/dev/null

PROMPT='hello from quickstart'
node "$ROOT/examples/chat.mjs" "http://127.0.0.1:${DAEMON_PORT}/openai/v1/chat/completions" "$TOKEN" once "$PROMPT" | grep -q 'hello from the mock'
node "$ROOT/examples/chat.mjs" "http://127.0.0.1:${DAEMON_PORT}/openai/v1/chat/completions" "$TOKEN" stream 'stream please' | grep -q '\[DONE\]'

LOG="$("$CLI" log --app demo)"
echo "$LOG" | grep -q 'gpt-4o-mini'
echo "$LOG" | grep -q 'demo'

files=()
for file in "$SPNDR_HOME/spndr.sqlite" "$SPNDR_HOME/spndr.sqlite-wal" "$SPNDR_HOME/daemon.log"; do
  if [[ -f "$file" ]]; then
    files+=("$file")
  fi
done
if grep -a -q "$PROMPT" "${files[@]}"; then
  echo "Privacy check failed: the prompt was written to disk." >&2
  exit 1
fi
if grep -a -q 'sk-test-not-real' "$SPNDR_HOME/daemon.log"; then
  echo "Privacy check failed: the provider key was written to the daemon log." >&2
  exit 1
fi

WORKFLOW="$TMP/workflow.json"
cat > "$WORKFLOW" <<'JSON'
{
  "format": "switchyard.workflow/v1",
  "name": "Quickstart reply",
  "description": "",
  "graph": {
    "nodes": [
      { "id": "start", "name": "Start", "type": "trigger", "position": { "x": 0, "y": 0 }, "config": {} },
      {
        "id": "writer",
        "name": "Writer",
        "type": "agent",
        "position": { "x": 0, "y": 110 },
        "config": { "model": "openai", "modelName": "gpt-4o-mini", "prompt": "{{ $input.text }}" }
      },
      {
        "id": "result",
        "name": "Result",
        "type": "output",
        "position": { "x": 0, "y": 220 },
        "config": { "template": "{{ nodes.writer.output.text }}" }
      }
    ],
    "edges": [
      { "id": "a", "source": "start", "target": "writer" },
      { "id": "b", "source": "writer", "target": "result" }
    ],
    "state": {}
  }
}
JSON
"$CLI" workflows import "$WORKFLOW" >/dev/null
"$CLI" workflows run "Quickstart reply" --input 'workflow please' --wait | grep -q 'hello'
"$CLI" log --app switchyard | grep -q 'gpt-4o-mini'

echo "Quickstart ok: daemon, app cap, proxy, usage log, and one workflow."
