# Threat model

Spndr is a local proxy. The person running it is the operator. The things it protects are provider keys, spend limits, and the contents of prompts.

## Assets

| Asset                   | Where it lives                                         |
| ----------------------- | ------------------------------------------------------ |
| Provider API keys       | OS keychain, service `spndr`                           |
| App tokens              | SHA-256 in sqlite. The raw token is shown once         |
| Prompts and completions | Memory only, for the duration of the proxied request   |
| Workflow runs           | `~/.spndr/switchyard.sqlite`, mode `0600`              |
| Connection secrets      | OS keychain, service `spndr`                           |
| Spend history           | sqlite under `~/.spndr`                                |
| Admin token             | `~/.spndr/admin-token`, mode `0600`                    |
| Dashboard session       | HttpOnly cookie (`Path=/api`). Hash and expiry on disk |

## Trust boundary

The daemon listens on `127.0.0.1` only and drops other remote addresses. A request whose `Host` is not loopback is rejected. If an `Origin` header is present on `/api/v1`, it has to be this process's own `http://127.0.0.1:<port>`, `http://localhost:<port>`, or `http://[::1]:<port>`. `Sec-Fetch-Site: cross-site` is rejected. That is the network boundary.

Anything that can run code as the same user can read `~/.spndr`, including the admin token, talk to the daemon, and use the CLI. Spndr does not try to defend against that user. Another user on the machine can open `127.0.0.1` but cannot read the mode `0600` token, so `/api/v1` refuses them. Spndr also tries to keep keys and prompt text out of logs, the database, and the browser.

## What an attacker might try

**A website in the browser.** It cannot read the session cookie (`HttpOnly`, `SameSite=Strict`, `Path=/api`). A cross-site request is rejected: the origin is not on the allowlist, and `Sec-Fetch-Site: cross-site` fails closed. A same-site page on another port is also rejected, because the allowlist includes the daemon's port. State-changing calls, and reads other than `GET /session` and `GET /events`, need the CSRF token as well as the cookie. JSON requests from another origin fail the CORS preflight because Spndr does not send `Access-Control-Allow-Origin`. Provider key list responses to the browser omit the last four characters. The key itself is never in a response.

**A header-less client.** `curl` with no `Origin` and no `Sec-Fetch-Site` used to reach every `/api/v1` route, including cap changes, app creation (which mints a token), pairing, approvals, provider keys, and the event stream. Those routes now require the admin token or a paired session. The CLI sends the admin token. An app's `spndr_` token is compared and then refused for `/api/v1`. It still works on the proxy routes.

**A pairing-code guess.** The code expires after 10 minutes, works once, and is compared case-insensitively in constant time. Each failure backs off, and the fifth failure deletes the code. `spndr sessions revoke` drops every dashboard session immediately. The server also expires a session 30 days after it was issued, so a copied cookie does not live forever.

**A prompt in the log.** The sqlite schema has no column for request or response bodies. The daemon log records provider, app, status, and cost. Tests grep the database and the log for a known prompt and fail if it appears.

**A key on disk.** Production refuses to start a file fallback if the keychain cannot be opened. `SPNDR_KEYSTORE=memory` is an explicit test switch and writes plaintext. Do not set it for real keys.

**Spending past a cap.** The check and the reservation are one sqlite transaction. A second in-flight request sees the first reservation, including one opened before the current UTC day. When the app has a cap and the call can generate text, a missing output limit is priced at the model's maximum output, then lowered until the worst case fits the remaining headroom. Spndr writes that budget onto the request as `max_tokens`, `max_completion_tokens`, `max_output_tokens`, or Ollama's `num_predict`, matching the provider and the endpoint. If one output token still does not fit, Spndr returns 402 and does not call the provider. The reservation is refreshed while the request is in flight, including an approval wait, and removed when the request settles. A leftover from a crash is dropped when the daemon starts. A hold that stops being refreshed stops counting after 15 minutes. Settlement uses the provider's usage when it is present. A response with no usage block keeps the reserved estimate, so the logged cost matches the worst case that was held for that call.

**A held approval.** The body stays in the daemon process. The queue row stores the estimate and the model. Timeout denies the request and releases the reservation. Restarting the daemon drops in-memory holds; expired rows are marked expired on the next open.

**DNS rebinding.** The Host check rejects a name that is not `localhost` or `127.0.0.1`. The origin allowlist also rejects a page whose origin is not the daemon's own host and port.

**A workflow that tries to spend too much.** A workflow has no provider key. It gets a token for one run, and that token works only on the proxy. The caps and the approval rule of its app apply. When the run stops, the token stops. Each run has a limit for the number of stored events and for the size of its output.

**A workflow that calls a private address.** HTTP steps, custom tools, and MCP servers refuse private and local addresses. You can permit them in Settings. The engine checks the address after the name lookup, and again after a redirect. A connection secret goes only to the host of that connection.

**A webhook from a stranger.** A webhook needs a signature with the secret of that workflow. Stripe and Standard Webhooks signatures also have a time limit of five minutes, and Switchyard refuses the same delivery a second time. A plain HMAC signature has no time. Thus a person who can read such a request can send it again.

**A code node.** Code nodes are off by default. A code node runs as your own user. It has an empty environment, a time limit, and a memory limit, but it is not a full sandbox: it can read your files and use the network. Turn code nodes on only for code that you trust, and read the code of a workflow before you import it.

**Text that tries to control an agent.** A model can follow instructions that it finds in an input or on a page. Put an approval step before each step that sends, pays, or deletes.

## What this does not cover

- A malicious local process, or malware running as the same user.
- The provider's own logs. Spndr forwards the request there on purpose.
- A person looking at the screen while a pairing code or a new app token is displayed.
- Publishing packages or a Homebrew tap. Those steps need the owner's credentials and are not done from this repository's CI.

## Operator choices that weaken this

`SPNDR_UPSTREAM_*` sends the provider key to whatever URL you set. The daemon logs a warning when one is set. `SPNDR_KEYSTORE=memory` stores keys in `keystore.json`. Both are for tests.
