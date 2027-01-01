# Switchyard

Switchyard is the workflow tab of Spndr. A workflow is a graph of nodes. A run sends an input through the graph.

## Start

1. Add a provider key in Spndr, for example `spndr keys add openai`.
2. Open the dashboard and select **Switchyard** at the top of the sidebar.
3. Select an example, or select **New workflow**.
4. Add nodes, connect them, and save the workflow.
5. Write a test input and select **Run workflow**.

An example uses a simulated model. It makes no model calls and costs nothing.

## Nodes

| Node | What it does |
| --- | --- |
| Start | Gets the input. It can also accept a webhook. |
| Schedule | Starts the workflow at fixed times. |
| Agent | Sends instructions and a prompt to a model. It can use tools. |
| Tool | Calls one tool. |
| HTTP request | Calls an address. |
| Router, Model router | Selects the next path by a rule or by a model. |
| For each, Loop | Does a part of the graph again for a list or until a condition is true. |
| Sub-workflow | Runs a different workflow. |
| Code | Runs Python, JavaScript, or TypeScript on your computer. Off by default. |
| Approval | Stops the run until you approve or reject. |
| Output | Makes the result. |
| Note | Text on the canvas. It does nothing. |

A field can use values from the run: `{{ $input.text }}`, `{{ $state.name }}`, `{{ $vars.NAME }}`, and
`{{ nodes.writer.output.text }}`.

## Money

Each workflow belongs to a Spndr app. The default app is `switchyard`. Spndr makes it when you make the first workflow.
Set a cap for it in the same way as for each other app:

```bash
spndr caps set switchyard daily 5
spndr approvals set switchyard --above 0.50
```

If a model call goes over the cap, the proxy refuses it and the step fails with a message that tells you so. If a call
needs an approval, it waits in the queue. The cost of a run is the sum of its records in the usage log.

## Runs

At most four runs work at the same time. The other runs wait. If Spndr stops, a run that waits for an approval stays
and continues later. A run that was in progress becomes **failed**. Start it again, because Switchyard does not do a
step two times without your decision.

A schedule works only while Spndr runs. If Spndr was off at a scheduled time, Switchyard starts one run for the missed
times.

## Connectors

- **Connections** keep a secret for one host. The secret is in the OS keychain.
- **Custom tools** are HTTP calls that an agent can use.
- **MCP servers** give their tools to agents. Switchyard uses MCP servers with an HTTP address.

Steps cannot call private or local addresses until you permit it in Settings.

## Public API

Make an API key in **API & webhooks**. The base address is `http://127.0.0.1:8787/switchyard`.

```bash
curl -X POST http://127.0.0.1:8787/switchyard/api/v1/workflows/<id>/runs \
  -H "Authorization: Bearer sy_..." \
  -d '{"input":"Hello","wait":20}'
```

The API has the same paths as Switchyard 1. The TypeScript and Python clients of Switchyard work with this base
address. The full description is at `/switchyard/api/v1/openapi.json`.

An API key can start runs and decide approvals. It cannot open the control API of Spndr.

## Webhooks

A webhook starts a workflow. Each request needs a signature (`hmac-sha256`, `stripe`, or `standard`). Spndr listens on
your computer only. To get a webhook from the internet, use a tunnel of your choice, send only the path
`/switchyard/api/v1/hooks/` to Spndr, and let the tunnel set the `Host` header to `127.0.0.1:8787`.

## Move from Switchyard 1

1. In the old app, export each workflow as JSON.
2. In Spndr, select **Import JSON**.
3. Make the connections, variables, MCP servers, and webhooks again. Secrets do not move.
4. Select a model for each agent if Switchyard tells you that one is missing.

Old runs do not move. Spndr has one user, thus an approval step has no role.

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| Switchyard | On | Off stops runs, schedules, webhooks, and the public API. |
| Code nodes | Off | Permits nodes that run code as your user. |
| Private addresses | Off | Permits calls to your computer and your network. |
| Keep runs for | 30 days | Deletes finished runs after this time. 0 keeps them. |

## Control API

The dashboard and the CLI use `/api/v1/switchyard`. It needs the admin token or a paired session. Its parts are
`summary`, `settings`, `models`, `templates`, `workflows`, `runs`, `variables`, `connections`, `tools`, `mcp`, `api-keys`,
`webhooks`, and `activity`.
