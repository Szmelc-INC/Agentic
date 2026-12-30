# ARMY: provider limits, ledger, queue, health, workers, quota, job sizing

`agentic army` is one view over every provider: live limits, the last known limits (ledger), the task queue
derived from session boards, and health. Everything is scriptable with `--json`.

## Commands

| Command | What it does |
|---|---|
| `army status [-p name,...]` | probes providers (in parallel, 30 s overall), updates the ledger, prints the table and `queue: N waiting  running: M  last error: ...` |
| `army watch [--every 60s]` | same in a loop (min 5 s); redraws on a TTY, one JSON object per line with `--json`; Ctrl-C exits |
| `army limits [-p name]` | ledger (last measured windows) plus the built-in documented limits; never probes |
| `army queue` | waiting / running / gated tasks from `<root>/.sessions/*/TASKS.md` |
| `army health [--probe]` | per-provider state, last error, ledger age |
| `provider list` | registered providers, kind, whether their key env var is set (never its value), last known state |
| `provider probe [name...]` | probe now (all when no name), update the ledger, detailed view |
| `provider limits <name>` | ledger and documented limits of one provider |

## Workers, quota ledger and job sizing

The former standalone `army` tool lives here too (`internal/army/{roster,live,quota,plan,config,cli,tui}`); `army`
on PATH can be a one-line shim `exec agentic army "$@"`. Its ledger view was `army status`; here it is
`army quota` (`status` probes providers).

| Command | What it does |
|---|---|
| `army roster [--kind K] [--tier T] [--all] [--builtin]` | the workers (local models, API free tiers, guest web chats, agent CLIs): kind, tier, status, limits, window, latency, quality; `--builtin` prints the built-in TOML (start of an overlay) |
| `army roster --sync` | look up the Ollama models on disk and cache them as workers (nothing is loaded) |
| `army roster --export [--out DIR]` | `--sync`, then write `ROSTER.md` and `roster.json`: every free resource with its capacity per day, gaps and missing keys (see [Live roster](#live-roster)) |
| `army show WORKER` | one worker's card: buckets, model aliases, limits with source tags, notes, script snippet |
| `army plan PATH… [flags]` | size a bulk job: per worker the scarce unit, pack size, requests, quota days and ETA; recommends strong workers for the top items and the fastest good one for the mass |
| `army take WORKER[/KEY] [BUCKET\|MODEL] [-n N] [-t TOKENS] [--wait]` | ask the quota ledger before a quota'd call: spends only if every limit of the bucket has room, picks the key with the most room, prints it |
| `army free WORKER/KEY [BUCKET]` | give back a take whose call failed without being counted |
| `army mark WORKER/KEY [BUCKET] --retry-after D \| --until T \| --daily` | record a provider refusal (429): the bucket stays closed until then, so a restart never repeats a refused call |
| `army quota [WORKER] [--all]` | the quota ledger: used / limit per key, bucket and limit; resets; closed buckets |
| `army events [WORKER] [--op OP] [-n N]` | the append-only event log: take, deny, free, mark, reset |
| `army reset WORKER[/KEY] [BUCKET] --yes` | forget quota ledger entries |
| `army scan [PATH…] [--dry-run\|--yes\|--show] [--all]` | deep discovery on whole disks: AI tools, harness configs, models, session stores, key names; asks first (see [Disk scan](#disk-scan)) |
| `army preflight` | free checks: ledger lock, roster, optional gemini-ledger import, Ollama loaded models, WRAPI |
| `army config [path\|show\|init]` | effective config; `init` writes a commented starter (never overwrites) |
| `army tui` | live view: roster, quota ledger (5 s refresh), plan, events (all four are also views of the ARMY tab of `agentic tui`); `--render --size 120x36 --keys tab` prints one frame |

Exit codes of these: `0` ok, `1` error, `2` usage, `3` take: no room now (stderr says until when), `4` take: the
request can never pass this bucket.

```sh
key=$(agentic army take gemini gemini-3.8-flash -t "$tokens") || exit
# on HTTP 429: agentic army mark "gemini/$key" gemini-3.8-flash --retry-after "${delay}s" --reason "$quota_id"
# on 5xx:      agentic army free "gemini/$key" gemini-3.8-flash   (503 "high demand" is not a quota)
agentic army plan ~/data/chats --lines --lang pl --levels 2 --deadline 12h
```

Plan formulas: `pack = min((window or tokens/min − prompt) / p90 item, output / answer, max_pack)`,
`requests = ⌈items / pack⌉ × levels × retry_factor (1.15)`, quota days from what the ledger says is left now and per
day. Flags: `--lines` (JSONL items), `--ext`, `--lang code|pl|en`, `--prompt FILE`/`--prompt-chars`,
`--answer-tokens`, `--levels`, `--deadline`, `--private` (nothing leaves the machine), `--allow-unknown`, `--paid`,
`--only a,b`, `--max-pack`, `--top-share`.

Files (unchanged from the standalone tool, so scripts keep working):

- quota ledger `$XDG_STATE_HOME/army/ledger.json` (`ARMY_LEDGER` / `--ledger`), `flock` on `ledger.json.lock`,
  replaced atomically; events in `ledger-events.jsonl` (rotated at 4 MiB). Day limits roll over at their reset time
  (`09:00` config zone or `00:00 UTC`), month limits on their day, minute limits each clock minute.
- config `$XDG_CONFIG_HOME/army/config.toml` (`--config`): roster and ledger paths, `atomic_ledger` (read-only import
  of a `gemini-ledger.json` of `"IDX|model": unix_until`; empty = off, the default), time zone, retry factor, pack cap,
  minimum quality, top share, prompt/answer sizes, chars per token, colors.
- roster overlay `$XDG_CONFIG_HOME/army/roster.toml` (`ARMY_ROSTER` / `--roster`): a worker with a built-in name
  replaces it whole, `disabled = true` drops it, new names are added. The built-in roster is generic (one key per
  API worker, source tags `M` measured, `429` provider error, `DOC` docs, `C` computed, `?` unknown); real key ids,
  accounts and private notes belong in the overlay. `covers = ["ollama:TAG", "router:NAME", "wrapi:DRIVER"]` names the
  live resources a worker stands for; a replacement without `covers` keeps the built-in list.
- discovered workers `$XDG_STATE_HOME/army/discovered.json`, written only by `--sync` and `--export`; `plan` and `take`
  just read it. A model covered by a built-in or overlay worker is left out. A damaged file counts as empty.

### Live roster

- **Ollama models** become workers named `ollama-<tag>`: private, window at most 32K tokens, latency guessed from the
  file size (2 s per GiB for 12.1K tokens), quality unknown. They are `untested`, so the planner sizes one only when
  named: `agentic army plan DIR --private --only ollama-llama3.2-3b`. After a benchmark, put measured numbers in the
  overlay with `covers`. Models without the `completion` capability (embeddings) are listed but get no worker.
- **szmelc-router providers** without an API row are built in, as probed without a key on 2026-12-30: `kilo` and
  `pollinations` answer; the others need a key or do not work, and `plan` says why it skips them.
- **Export** reads `claude-budget`, this roster, `wrapi`, `szmelc-router` and Ollama; it calls no model. A source that
  fails is listed under *Source errors* and the rest is still written. Key ids are never written, only their number.
  Directory: `--out`, `ARMY_ROSTER_DIR`, else `$XDG_DATA_HOME/wrapi-army`. `ARMY_LOCAL_HOURS` (default 12) is the GPU
  time per day assumed for local models.

## Disk scan

`agentic army scan` (and `s` on the ARMY tab) looks for AI things on every mounted local disk, or only below `PATH…`.

- **Consent first.** It lists the disks with an estimated time and starts only after a typed `y` (`--yes` on the
  command line; a pipe is no consent). In the TUI `space` takes a disk off. Opening the view, `r` and the periodic
  refresh never scan. `--dry-run` prints the list, `--show` the cached results.
- **Estimate**: the time of the last complete scan of that disk, else file count (or, on btrfs, used space) times a
  rule-of-thumb rate for SSD or HDD. The first number is rough.
- **Finds**: executables and AppImages of known agents and model runtimes, harness config directories (the registry of
  `agentic harness`), GGUF and safetensors files from 1 MiB (shards joined), Hugging Face cache repos, Ollama
  manifests, session stores with their session counts, and keys.
- **Keys are names only**: variables in `.env*`, `*.env`, `.envrc` and shell startup files that end in `_KEY`, `_TOKEN` or
  `_SECRET` or that a provider reads. Values are never stored or shown. Credential files (`auth.json`,
  `.credentials.json`, …) are listed by path and never opened. Keys inside other config files are not looked for.
- **Read-only and gentle**: one thread with nice 19 and idle I/O priority (idle I/O only matters with an I/O scheduler
  that honours it, such as BFQ), no symlinks followed. `x` or Ctrl-C stops it; quitting the TUI stops it too.
- **Left out**: `node_modules`, `.git`, `.ssh`, `.gnupg`, password stores, snapshots, container layers, `/boot`, network,
  FUSE and memory filesystems. A mount or btrfs subvolume with a mount of its own is scanned only as that disk.
- **Cache**: `$XDG_DATA_HOME/agentic/scan.json` (mode 0600), one result per disk, replaced only when the disk was read
  completely; a stopped scan keeps the older results of the rest.

## Providers, env vars and what a probe costs

| Provider | Kind | Key env | Probe request | Cost |
|---|---|---|---|---|
| `claude` | subscription | none (claude-budget chain) | oauth usage endpoint, cached | no tokens |
| `ollama` | local | none; `OLLAMA_HOST` (default `http://127.0.0.1:11434`) | `GET /api/tags`, `GET /api/ps` | none; refused connection = state `down`, no error |
| `szmelc-router` | local | none; `SZMELC_ROUTER_URL` (default `http://127.0.0.1:8788`; 8787 is WrAPI) | `GET /v1/health` | none; the stack's one model endpoint: summary = providers available and whether WrAPI's web chats (`wrapi/auto`) are inside; refused connection = state `down`, no error |
| `groq` | api | `GROQ_API_KEY` | `GET /openai/v1/models` | no generation tokens |
| `gemini` | api | `GEMINI_API_KEY` or `GOOGLE_API_KEY` | `GET /v1beta/models?pageSize=1` (key in the `x-goog-api-key` header) | no generation tokens |
| `openrouter` | api | `OPENROUTER_API_KEY` | `GET /api/v1/key` | free; returns the free-model daily counter and key credit limit |
| `zai` | subscription | none; `ZAI_PLAN` = `lite` (default), `pro`, `max` | reads ZCode's request log `~/.zcode/cli/db/db.sqlite` with `sqlite3 -readonly` | none, no network |

A missing key gives state `unknown` with summary `no key ($VAR)` and no error. Keys are never printed, stored in
the ledger or included in error text; error bodies are cut to 200 characters; 429 = state `limited` with the reset
from `Retry-After` (Gemini: the `retryDelay` and `quotaId` in the 429 body details).

Where limit numbers come from (`origin` per window):

- `measured`: read from the provider (openrouter counters, `x-ratelimit-*` headers, 429 details).
- `estimated`: computed from a local log (`zai`), so usage from elsewhere is missing.
- `documented`: built-in table, no usage percentage. Groq documents `x-ratelimit-*` headers
  (requests per day, tokens per minute) but the models endpoint did not return them in a live check, so Groq
  shows documented windows unless the headers appear. Gemini documents no rate-limit headers; its free-tier
  quotas are per model bucket and change, so see AI Studio.

### Z.ai GLM coding plan (`zai`)

Z.ai documents no quota endpoint, so the probe adds up credits with the
[published formula](https://docs.z.ai/devpack/overview) (read 2026-12-26):

| Plan | 5 h credits | 7 d credits |
|---|---|---|
| lite | 2,000 | 10,000 |
| pro | 12,000 | 60,000 |
| max | 28,000 | 140,000 |

`credits = (fresh input x I + cached input x C + output x O) / 10,000`, with I / C / O = 4.6 / 1.1 / 16 (GLM-5.4),
6.9 / 1.7 / 24 (GLM-5.3), 2.3 / 0.56 / 8 (GLM-5.3-Flash, half until 2027-01-31). Outside peak hours (Mon-Fri
14:00-18:00 UTC+8) everything costs half. Unknown models count as GLM-5.3.

- 5 h window: opens with the first request after the previous one ended, or with a request served before the reset
  announced by a 1308 error (the quota was restored early, e.g. by a reset card). 7 d window: placed by the last weekly-limit
  error (1310) in the log, repeated every 7 days (wrong if the plan was bought anew since); with none, the last 7 days
  and no reset time.
- A limit error (1308 = 5 h, 1310 = weekly) whose reset is still ahead gives state `limited` with a `measured` window,
  unless a later request was served. From 90% the state is `lean`. An expired plan (1309) is `down`.
- Not counted: MCP tool calls (1.2 credits each), other machines and tools on the same plan, credit packs.

A new provider is one package with `provider.Register` in `init()` plus a blank import in
`internal/provider/all`. Optional methods `Documented() []provider.Window`, `Kind() string` and
`KeyEnv() []string` feed `army limits` and `provider list`.

## Queue rules

From every board under `<root>/.sessions` (`--root`, default git toplevel):

- waiting: status `todo` and every id in `deps` (comma/space separated, `-` = none) is `done` on the same board
- gated: `todo` with an unfinished or unknown dependency
- running: status `doing` and runner is not `main`

## Ledger

`$XDG_DATA_HOME/agentic/ledger.json` (default `~/.local/share/agentic/ledger.json`), rewritten atomically
(temp file in the same directory, then rename; last writer wins). Every live probe updates it.

```json
{"version": 1, "providers": {"groq": {
  "status": {"provider": "groq", "kind": "api", "state": "ok", "windows": [], "at": "..."},
  "measured": [{"name": "day", "used": 0.1, "origin": "measured"}], "measured_at": "...",
  "last_error": "rate limited (...)", "error_at": "...", "updated_at": "..."}}}
```

`status` is the last probe; `measured` (measured and estimated windows) is replaced only by a probe that has such windows, so the last known
numbers survive a later `down` or `no key` reading; `last_error` is replaced only by a newer error. A corrupt
ledger is moved to `ledger.json.bad` and rebuilt.
