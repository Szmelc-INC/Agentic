# zcode: drive the ZCode agent CLI headless

`agentic zcode` talks to `zcode app-server` (the ZCode desktop app's agent CLI, v0.18.0 bundled in ZCode 4.0.0)
over its NDJSON stdio protocol, so scripts and swarms can send a prompt to a GLM model and get one JSON result
with a token meter. Protocol facts below were read from the CLI bundle and checked live with read-only calls
(2026-12-25); a full prompt turn was tested against an in-process fake server only (see Known gaps).

## Commands

| Command | What it does | Cost |
|---|---|---|
| `zcode run [prompt...]` | new session in `--cwd`, send the prompt (args, or stdin when none or `-`), wait for the turn to end, print the response or the result JSON (`--json`) | model quota; adds one session to ZCode history |
| `zcode usage <session-id>` | `session/usage` token meter of any stored session; an unknown id is an error (exit 1) | none |
| `zcode sessions [--limit N]` | `session/list`, newest first (default 20, `0` = all) | none |
| `zcode token [--raw] [--fresh]` | mint a GLM coding-plan bearer token from the desktop login (see Coding-plan token); prints metadata, `--raw` the token | one mint call, no model quota |

`run` flags:

| Flag | Default | Meaning |
|---|---|---|
| `--model` | `account:zai-individual-coding-plan/GLM-5.3` | `providerId/modelId`, split at the first `/`; sent at create and on send |
| `--mode` | `guarded` | `guarded`, `plan`, `build`, `edit`, `auto`, `yolo` (the bare CLI's `-p` default is `yolo`) |
| `--cwd` | `.` | session workspace (absolute path = `workspacePath` = `workspaceKey`) |
| `--timeout` | `10m` | then `session/stop`, `result_type: cancelled`, exit 1 |
| `--allow-tool` | none | tool names whose permission requests are allowed; `*` = all |
| `--deny-tool` | none | `toolDenylist` on send: the model never sees these tools |
| `--api-key-env` | `ZCODE_API_KEY` | env var whose value answers the server's auth-header request (see Auth) |
| `--thought-level` | none | `thoughtLevel` at create (model dependent; unsupported values are skipped by the server) |
| `--stream` | off | text deltas and scheduled tools to stderr while the turn runs |

Group flag `--zcode-bin` (else `$ZCODE_BIN`, else `zcode` on PATH): a command that accepts `app-server` and runs
the bundled `zcode.cjs` (the CLI needs `ZCODE_BUILTIN_PROVIDER_CONFIG_FILE` pointing at the bundled
`resources/config/provider/zcode-builtin.json`; a wrapper script is the easy way). Exit code 1 on any failure,
including a turn whose `result_type` is not `success`; `--json` still prints the result first.

## Result JSON (`run --json`)

```json
{
  "ok": true,
  "session_id": "sess_<uuid>",
  "provider": "account:zai-individual-coding-plan",
  "model": "GLM-5.3",
  "mode": "guarded",
  "workspace": "/abs/dir",
  "response": "final assistant text",
  "result_type": "success",
  "error": {"stage": "start|create|subscribe|send|turn|timeout|interrupted", "code": -32031, "type": "", "message": ""},
  "tool_calls": 2,
  "permission_denials": [{"tool": "Bash", "risk": "high"}],
  "duration_ms": 1500,
  "turn_tokens": 42,
  "turn_usage": {},
  "usage": {"total_tokens": 0, "input_tokens": 0, "output_tokens": 0, "reasoning_tokens": 0,
            "cache_creation_tokens": 0, "cache_read_tokens": 0, "model_requests": 0, "model_errors": 0},
  "events": 17
}
```

`error` only on failure (`code` = JSON-RPC code when the server returned one). `result_type` is the server's
(`success`, `cancelled`, `error_max_turns`, `error_max_budget`, `error_during_execution`, `error_max_tool_calls`)
or `failed` (a `turn.failed` event) / `cancelled` (timeout or Ctrl-C). `turn_tokens` and `turn_usage` come from the
`turn.completed` event; `usage` is `session/usage` read after it (sqlite totals of the whole session, may lag
the event slightly). The API key is never part of the result or of any message.

## Protocol (zcode CLI 0.18.0)

One JSON object per line, no `jsonrpc` key. The shape says what a frame is:

| Shape | Meaning |
|---|---|
| `{id, method, params}` from client | request; answered by `{id, result}` or `{id, error:{code,message,data}}` |
| `{method, params}` from server | notification (`session/event`, `state.updated`, `startup/storageState`, ...) |
| `{id, method, params}` from server | server request: the client must answer, echoing the id verbatim (ids may collide with the client's own) |

Param schemas are strict (an unknown key = -32602). The run flow:

1. `session/create {sessionId: "sess_<uuid>", workspace: {workspacePath, workspaceKey}, mode, model: {providerId, modelId}, persistence: "deferred", thoughtLevel?}`. `deferred` = the session is stored only once a prompt is accepted.
2. `session/subscribe {sessionId, deliveryKind: "desktop-continuous"}`; events flow only after this.
3. `session/send {sessionId, content, modelSelection: {providerId, modelId}, inputId, toolDenylist?}` returns `{accepted, sessionId, stateRevision}` at once. The model selection is a top-level send param (the server builds its internal intent from it); without it and without a configured default the CLI fails with "Select a model before sending a message".
4. `session/event` notifications `{eventId, sessionId, turnId?, seq, timestamp, type, payload}`. Types include `turn.started`, `part.delta {messageId, partId, field, delta}`, `tool.updated {kind, toolName, ...}`, `permission.requested`, `turn.completed {response, tokenCount, usage, toolCallCount, duration, inputId, resultType}` and `turn.failed {error:{type,message,code}, turnPhase, inputId}`. The driver ends on the completed/failed event of its own `inputId` and session (child and other sessions are ignored).
5. `session/usage {sessionId}`, then `session/close {sessionId}`; on timeout or Ctrl-C `session/stop {sessionId}` first. Then stdin EOF; after 5 s the server's process group is killed.

Server requests the driver answers:

| Method | Answer |
|---|---|
| `interaction/requestPermission {toolName, riskLevel, reason, input, options, ...}` | `{decision: "allow"}` for `--allow-tool` names, else `{decision: "deny", reason}` (recorded in `permission_denials`) |
| `interaction/requestProviderRuntimeHeaders {modelSelection, providerId, accountAccess?, ...}` | `{headersApplied: true, requestAuth: {apiKey}}` when the `--api-key-env` variable is set, else `{headersApplied: false, errorMessage}` |
| anything else (`session/requestRuntimePreferences`, `session/readReplyLanguage`, `interaction/requestUserInput`, credential cipher, browser, ...) | error -32601; the server falls back to its defaults for preferences and reply language |

`session/usage` answers all zeros for an id it does not know. `zcode usage` therefore checks an empty meter with
`session/subagents {sessionId}` (read-only; -32004 "Session not found" for an unknown id). `session/list` returns
50 sessions unless `limit` is sent.

## Auth: why a run needs a key

`zcode app-server` builds its provider registry in host mode: before every model request it asks its client
(normally the desktop GUI, which holds the account login) for auth headers, and if the client does not apply
them the request fails with -32031 "Provider runtime headers were not applied before model request attempt".
The standalone `zcode -p` path instead reads the CLI's own credential store, filled by `zcode login`.
So a headless run needs one of:

- an API key in the `--api-key-env` variable, passed back as `requestAuth.apiKey` (a field of the server's
  answer schema; which provider types honour it is unverified, see Known gaps), or
- `zcode login` plus the plain CLI (`zcode -p`), which this driver does not use.

`run` never reads the desktop app's stored credentials; only `zcode token` does (below).

What `~/.zcode` actually holds (checked 2026-12-26, T-0274, ZCode 4.2.1 / CLI 0.18.4): there is **no static
Z.ai API key** to hand to `--api-key-env`.

- `v2/credentials.json` is AES-256-GCM per value (`enc:v2:os:<fp>:<iv>.<tag>.<ct>`). The 32-byte key sits in
  Secret Service under service `ZCode Credential Encryption`, account = sha256 hex of the file's absolute path.
- It holds the Z.ai OAuth access token, user info and `project-key-location` entries. Those entries carry only
  `{organizationId, projectId, apiKeyId}`, no secrets. The app mints short-lived project tokens from them with
  `POST …/{apiKeyId}/access_tokens`, authenticated by the OAuth login.
- The `apiKey` values in `v2/provider_config.json` (including the provider labelled "Z.ai Coding Plan") are a
  Google AI Studio key.
- `zcode -p` resolves its provider config from `v2/provider_config.json`. Setting **both**
  `ZCODE_BUILTIN_PROVIDER_CONFIG_FILE` and `ZCODE_PERSONAL_PROVIDER_CONFIG_FILE` (a copy, so the user's file
  stays untouched) overrides it. Setting only one of the two is an error.
- With the Google providers dropped and `config.defaultModelSelection` set to
  `account:zai-individual-coding-plan/GLM-5.3`, `zcode -p` fails with "Select a model before sending a message".
  So headless there are no account providers at all.
- As a result, GLM can run headless only with a static key created in the Z.ai console (API-key provider, or
  szmelc-router), or with a client that mints project tokens the way the desktop app does.

Account providers (`account:*`, the default `--model`) are a second hurdle (code reading, unverified live): in
host mode the server's account source starts empty and is filled only when the client pushes it with
`provider/updateAccountConfig`, which the desktop app does from its login. A headless server therefore likely
sees no entitled account provider and may reject the default model before it ever asks for headers. An API-key
provider (`zai-api`, `bigmodel-api`) plus `--api-key-env` is the more plausible headless path.

## Coding-plan token (`zcode token`, T-0274)

Read from ZCode 4.2.1 (`resources/glm/zcode.cjs`), the same flow the desktop app runs:

1. Decrypt `~/.zcode/v2/credentials.json` in memory (key via `secret-tool`, see above).
2. `oauth:zai:access_token` is already the business login token (the app trades the OAuth token for it with
   `POST https://api.z.ai/api/auth/z/login` at login time).
3. Take the `project-key-location:v2:` entry whose scope's account id equals `oauth:zai:user_info.user_id`
   (`v1` entries belong to older logins).
4. `POST https://api.z.ai/api/biz/v1/organization/{org}/projects/{proj}/api_keys/{apiKeyId}/access_tokens`
   with `Authorization: Bearer <login token>` and `{"clientType":"zcode","clientVersion":"4.2.1"}`. The answer is
   `{code, data:{enable, accessToken, tokenType:"Bearer", expiresIn, expiresAt}}`.

The token is cached 0600 at `$XDG_RUNTIME_DIR/agentic/zcode-glm.json` and reused until 5 min before expiry. The
desktop app's account provider sends it to `anthropic-messages` at `https://api.z.ai/api/anthropic`. Request
signing (`ClientRequestSigningV4`) fails open in the app, so unsigned calls are expected to work. Errors never
include the token or the login.

Planned wiring (unverified until the first live mint): a szmelc-router `openailike` provider with
`base_url: https://api.z.ai/api/coding/paas/v4` and `key_env: ZCODE_GLM_TOKEN`, filled from
`agentic zcode token --raw` before the router starts.

## Known gaps

- `zcode token` is tested only against a fake server: the first live mint was held back for Sernik's approval
  (T-0274). The token lifetime, and whether the token also works on the OpenAI-style `coding/paas/v4` endpoint
  and not only on `api/anthropic`, are unverified.

- No live prompt turn has been run yet: the full flow is tested against a fake server built from the extracted
  schemas, the read-only calls (`sessions`, `usage`) against the real server.
- `requestAuth.apiKey` for `account:zai-individual-coding-plan` is unverified; the account path may expect a
  project token or headers instead of a raw key.
- Model ids come from stored sessions (GLM-5.3, GLM-5.3-Flash, GLM-5.4 on the coding plan); there is no
  model-list call without creating a session.
- `account:*` providers fail headless, before any auth request: `session/create` with the default `--model` answers
  -32603 "Provider Registry 中不存在 Model" (no such model in the registry; checked 2026-12-28, CLI of ZCode 4.2.1,
  sandboxed, no key). The likely cause is the missing `provider/updateAccountConfig` push of the desktop app (see Auth);
  this driver does not send it. Model ids of the API-key providers are not yet known.
- `interaction/requestUserInput` (model questions, MCP elicitation) is refused; the turn continues without it.
- The coding plan's remaining quota cannot be read from Z.ai; `agentic army` estimates it from the local request
  log (provider `zai`, see [agentic-army.md](agentic-army.md)).
