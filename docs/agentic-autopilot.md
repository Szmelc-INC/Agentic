# autopilot: unattended workers, sized by the budget

`agentic autopilot` (alias `ap`) keeps a small pool of headless agent sessions busy with a task queue. A systemd
timer runs one **tick** per minute. A tick reads the [budget plan](claude-budget.md), enforces the limits, and starts
workers for the best tasks. It aims to spend the whole weekly allowance without ever running into the 5h limit in
the middle of a task.

Nothing starts by itself: the timer ships disabled.

## Requirements

| Contract | Built-in implementation | Needs |
|---|---|---|
| `TaskSource` | a `sz`-compatible task CLI | `sz ls --all --json`, `sz set ID key=value… -m MSG`, `sz show ID` |
| `Budget` | `claude-budget plan --json` | [claude-budget](claude-budget.md) (this repo) |
| `Units` | `systemd-run --user`, one transient unit `ap-<id>` per worker | systemd |
| launcher | `centrala -s SLUG -m MODEL -e EFFORT PROMPT -- -p` | [centrala](centrala.md) (this repo) |
| `Notifier` | `dc-notify -s LEVEL -t TITLE -F "k\|v"` | optional, `"notify": ""` turns it off; failures are logged |

The interfaces are in [contracts.go](../internal/autopilot/contracts.go). A new task source or process manager
implements one of them; the engine stays the same.

## Set up

```sh
agentic autopilot config --init          # <config>/agentic/autopilot.json, every field has a default
agentic autopilot prompt worker          # read what a worker is told; copy it to adapt (see Prompts)
agentic autopilot tick --dry-run         # every decision, nothing done
systemctl --user enable --now agentic-autopilot.timer
```

Workers need two Claude Code hooks, or the hold limit has no effect and only the kill limit protects the window:

```json
{ "hooks": {
  "PreToolUse": [{ "matcher": "*", "hooks": [{ "type": "command", "timeout": 10,
    "command": "[ -z \"$SZ_AUTOPILOT\" ] || exec agentic autopilot hook pre" }] }],
  "Stop": [{ "hooks": [{ "type": "command", "timeout": 10,
    "command": "[ -z \"$SZ_AUTOPILOT\" ] || agentic autopilot hook stop; true" }] }] } }
```

Outside a worker (`$SZ_AUTOPILOT` unset) they do nothing. The hold hook keeps a cooperative worker inside the budget.
The same hook is an escalation guard: on every Bash call of a worker it denies commands that would gain root, directly
or through a tool, with a Claude Code deny decision on stdout (`permissionDecision: "deny"` and a short reason) and exit
code 2, so the call stays blocked even where the JSON is not read:

| Denied | Allowed |
|---|---|
| `sudo`, `pkexec`, `doas`, `su`, `run0`, `reboot`/`poweroff`/`shutdown`/`halt` | `command -v sudo`, `echo sudo`, quoted text |
| `pacman -S/-U/-R/-D`, `-Sy`, `-Sc` | `pacman -Q…`, `-Ss/-Si/-Sl/-Sg`, `-Sp/-Up/-Rp` (print), `-Dk` |
| `yay`/`paru` alone, with a search term, `-S/-U/-R`, `-Yc`, `-B` | `-Q…`, `-Ss/-Si`, `-G`, `-P` |
| `makepkg -s/-i/-r` (`--syncdeps/--install/--rmdeps`) | plain `makepkg` |
| `systemctl`, `systemd-run` without `--user` | `--user` anywhere; read-only `systemctl status/show/cat/is-*/list-*` |
| `szmelc install/reinstall/fix/uninstall/remove/rm/update/upgrade/on/off/toggle`, `repo add/remove`, `daemons start/stop/restart/enable/disable` | the same with `-n`/`--dry-run`; `list`, `info`, `scan`, `launcher`, `daemons logs`, … |

The command is parsed as a shell script, so chains (`&&`, `||`, `;`, `|`), `$( )`, backticks, subshells, env prefixes
(`FOO=1 sudo`, `env … sudo`), full paths (`/usr/bin/sudo`), wrappers (`nohup`, `timeout`, `nice`, `xargs`, `find -exec`, …),
`bash -c`, `eval` and `bash <<EOF` bodies are all checked. It can't see inside scripts or Makefiles, so it is a
tripwire, not a sandbox: what a worker may do is decided by the permission settings of the session it runs in.

## What a tick does

1. Another tick running or `stopped` set → nothing. `until` reached → turns the timer off.
2. Blocked tasks whose questions (`Q-…` deps) are all answered go back to `todo`.
   **WrAPI lane** and **local lane** next (see [below](#wrapi-lane), [local lane](#local-lane)): they do not depend
   on the Claude budget, so nothing after this step (no plan, hold, kill, ranker gate, drain) stops them. No budget plan → the rest of the tick is skipped.
3. **Guard**, by used share of the windows (defaults):

   | | 5h | 7d | Effect |
   |---|---|---|---|
   | spawn stop | 88% | | no new regular workers; running ones finish (drain) |
   | hold | 97% | 98.5% | workers may only checkpoint (`git`, `sz`, …) and exit; resumes after the 5h reset |
   | kill | 99% | 99.3% | every worker is stopped |

4. **Ranker first**: once per 5h window one `ranker` worker scores the queue; the others wait for it, 30 min at most.
5. **Queue**: tasks tagged `autopilot` in `todo`/`inbox`, or `doing` and claimed by the autopilot (= resume), with all
   deps done, minus the WrAPI lane's tasks. Order: resumed → top tags → score `U·V·I / (C·R)` → priority. `U` is 1 + the open tasks depending on it
   (max 5); value, interface stability, cost and rework risk (1–5) come from the ranker, else from the priority.
6. Free slots = min(plan, `max`) − running. Each gets the next task. A task that ran 4 times without finishing is
   blocked for a human. **Projected cost**: used share + half of `limits.run_cost5` per running worker + the full
   `run_cost5` of the new run (by effort: low 2%, medium 7%, high 10%, xhigh 15%; rough, tune them) must stay within
   `land5` (95%), else a high run drops to `NORMAL`/medium and a task escalated to high or xhigh waits for the next
   window. Low and medium runs are limited by the spawn stop alone. With an empty queue a `curator` worker looks for new work, every 10 min at most.
7. **Trickle**: past the spawn stop, once every regular worker is gone, one worker at a time does one small item.
   This goes past the spawn stop on purpose; its own caps are: 88–95% (`spawn5`–`eco5`) `NORMAL`, medium effort,
   `models.normal` (in mode `ECO`: as below); 95–99.5% (`eco5`–`trickle_hold5`) `ECO`, low effort, `models.eco`.
   Usage from other sessions counts in the same window and can pass these limits with no worker running. `autopilot trickle off` skips this until the next reset.
   A trickle run that ends within 2 min without closing an item starts a cooldown (15 min, doubling with every such run in a row);
   a run that did work, the 5h reset or `autopilot trickle on` clears it.
8. **Pace regulator** (every `limits.regulate_every_s`, 30 min; 0 = off): measures the 5h burn rate since its last
   sample, projects u5 at the 5h reset (`proj = u5 + rate·t5`) and compares it with the landing target
   `min(land5, u5 + (1 − u7) / ratio / t7 · min(t5, t7))`: as much of the 5h window as the rest of the 7d window needs,
   at most `land5` (95%). Outside `band5` (±5 pp) it moves one step on the ladder `0×NORMAL → 1×NORMAL → 1×HIGH →
   2×HIGH → 3×HIGH → 4×HIGH` (writes `max` and `mode`), two steps down when the projection crosses the 5h hold with
   over an hour left. It never stops a running worker, does not climb while fewer workers run than allowed (starved
   queue or budget), restarts at `1×NORMAL` on its first run and in every new 5h window (recognised by its
   reset time, not by a drop in usage) and freezes after two direction reversals in one
   window. A budget reading that is not live keeps the level. A manual `max`/`mode` lasts until its next run.
   `limits.reg_max_workers` (0 = whole ladder) cuts the ladder at the last level with at most that many workers,
   e.g. `1` = steady pace with one Claude worker (`0×NORMAL → 1×NORMAL → 1×HIGH`) that leans on the WrAPI and local
   lanes; set `land5` near `hold5` so that worker lands the 5h window close to full just before its reset.
   **Automatic pace** (`limits.auto_pace`, on): each step derives its ratio and ladder cut from what `claude-budget
   watch` measured. The measured 7d share of one 5h window replaces the default; while `limits.ratio` is in force the
   lower of both counts, so a pace set by hand is only ever sped up. When the unspent 7d allowance needs 90% or more
   of the 5h windows left before it expires (7d reset, or the earlier end of a confirmed
   [promo](claude-budget.md#events)), a **speedrun** lifts `reg_max_workers` to the whole ladder and enters it at the
   top, until the need falls under 75%. A free reset is just a new reading: the next step plans with it. Nothing is
   written to the config, so every change ends by itself; hold, kill, spawn stop and `land5` stay as configured. The
   state is in `pace.json`, `autopilot status` and the TUI tab; changes are sent to the notifier.
9. **Daily review** (every `limits.review_every_s`, 24 h; 0 = off): one `review` worker, in its own slot, audits the
   last day (tasks, autopilot log, PRs, session logs), re-checks claimed outcomes, reopens or fixes what is missing,
   updates the 7-day goals and adds the next tasks to the queue. With `review` in `wrapi_lane.roles` (default) it runs
   on the WrAPI lane instead; on Claude only while the lane is off or stopped, or after the lane failed it 3 times.

Two workers in a row that fail within 5 minutes stop the autopilot and send a notification. A short run that left its task done, blocked or dropped is a result, not a failure, whatever its exit status. `start` resumes it.

## Commands

| Command | What it does |
|---|---|
| `autopilot`, `autopilot status [--json]` | plan, limits, 24h summary (ended/done/blocked, fast failures with ids, HOLD/KILL/FAILED), workers, queue, log tail |
| `tick [--dry-run]` | one pass |
| `stop`, `start`, `kick` | pause spawning, resume, run a tick now |
| `mode [AUTO\|ECO\|NORMAL\|HIGH\|MAX]` | base model and effort; `AUTO` follows the budget tier |
| `max [N]`, `until [DATE\|EPOCH\|clear]`, `trickle [on\|off]` | worker cap, auto-off time, trickle phase |
| `regulate [--dry-run]` | run the pace regulator now; prints `L→L (cap×MODE) rate proj target: why` |
| `loops [LOOP] [-n N]`, `loops on\|off` | feedback loop journal `loops.jsonl`; `off` = kill switch, loops log but do not actuate ([agentic-loops.md](agentic-loops.md)) |
| `kill ID` | stop one worker; the task stays in the queue |
| `rank`, `rank show [--all]` | run the ranker now, print the scored queue |
| `score ID V I C R [why]` | used by the ranker |
| `escalate ID EFFORT [why]` | used by a worker: the next run of this task uses another effort |
| `wait ID UNIT` | used by a worker: park the task until a long job (a systemd unit) has ended |
| `wrapi [status]`, `wrapi ratings`, `wrapi errors [-n N] [--driver D]`, `wrapi calibrate [--apply] [--reset]` | the WrAPI lane: runs, queue, driver ratings, error journal, [calibration](#calibration) |
| `wrapi rate DRIVER METRIC SCORE [why]` | used by a verifying worker: rate a driver (−10..10) |
| `wrapi clean ID`, `wrapi stop\|start`, `wrapi max [N]` | remove a reviewed task's lane dirs; pause/resume the lane; lane cap |
| `local [status]`, `local sync`, `local clean ID`, `local stop\|start`, `local max [N]` | the local lane: gate, runs, queue; follow the gate now; dirs; spawning; cap |
| `agentic gpu-gate [status\|wait\|run -- CMD\|watch\|override on\|off\|auto]` | the GPU quiet gate and the lease on the GPU (see [below](#gpu-gate)) |
| `tui [--refresh D]` (alias `control`) | `agentic tui` on the Autopilot tab: the same data live; keys p pause/resume, t tick, m mode, +/- cap, j/k + x stop a worker |
| `view [budget\|workers\|queue\|log\|all] [--watch D]` | print one panel; `--watch` redraws it in place, clipped to the terminal (a tmux/ultui pane; `loop PANEL SECONDS` is the old spelling) |
| `config [--init]`, `prompt NAME` | effective config, prompt templates |
| `hook pre\|EVENT` | Claude Code hooks; `hook pre` exits with 2 to refuse a tool call: escalating commands (plus deny JSON), anything but checkpoints during a hold |

## Config and prompts

`<config>` is `$XDG_CONFIG_HOME` or `~/.config`. `autopilot config` prints every field. Environment variables win over
the file: `AP_MAX`, `AP_MODE`, `AP_MODEL[_NORMAL|_ECO]`, `AP_HOLD5`, `AP_KILL5`, `AP_HOLD7`, `AP_KILL7`, `AP_ECO5`,
`AP_THOLD5`, `AP_TKILL5` and `BP_RATIO`, `BP_SPAWN5`, `BP_PAUSE5`, `BP_B5`. A config that does not parse or has
inconsistent limits stops the tick with an error.

`limits.ratio` with `limits.ratio_until` sets `BP_RATIO` until a date, e.g. during a promotion that changes how much of
the 7d window one 5h window costs.

Prompts are Go templates. `<config>/agentic/autopilot/prompts/{worker,trickle,curator,ranker,review,wrapi,wrapi-review,local}.md`
replace the built-in ones; keep your own rules, names and paths there. Fields: `.ID .Mode .Model .Effort .Self .Tag .U5
.Queue`, for `wrapi` also `.Title .Body .Repo`, for `local` also `.Private`. Never put private paths or secrets in the `wrapi*` ones: they go to a web site. A template
that does not render stops the spawn; it never falls back to the built-in text. Keep the list of forbidden acts when
you write your own.

## WrAPI lane

Research and chores don't need Claude. Queue tasks (tag `autopilot`) that also carry one of `wrapi_lane.tags`
(exact match; default `research`, `chore`, `chores`, `via-wrapi`) and the roles in `wrapi_lane.roles` (default the
daily `review`) run as [WrAPI](https://github.com/Szmelc-INC/WrAPI) agent runs on free web AIs. The tag `wrapi` is not a
lane tag (the config refuses it): it marks WrAPI development work, which stays with Claude. The lane is opt-in (default
`"enabled": false`); with it on, every other field below is the default. Private items (`visibility:
private`, tag `private`, 🔒 in the title) and tasks assigned to a person never go to the lane.

```json
"wrapi_lane": {"enabled": true, "tags": ["research", "chore", "chores", "via-wrapi"], "roles": ["review"],
  "cmd": "wrapi", "driver": "pool", "steps": 0, "timeout": "1h", "patience": "10m", "max": 4, "attempts": 3,
  "min_score": 60, "assignee": "wrapi",
  "out_dir": "~/.local/share/agentic/wrapi-lane/out", "worktree_dir": "~/.local/share/agentic/wrapi-lane/wt"}
```

WrAPI agents are less trusted than Claude, so the lane isolates them and never lets their work land unreviewed:

- **Fresh dir per run**: `<out_dir>/<ID>/<attempt>-<epoch>/`, new and empty. A task whose body has a `repo: PATH` line
  gets a new worktree `<worktree_dir>/<ID>-<attempt>` on branch `wrapi/<ID>-<attempt>` from `origin/main` instead.
  A run moved to another driver keeps its id and dir.
- `wrapi agent start --json --steps 0 --timeout 1h --patience 10m --driver D -C DIR -` with the brief on stdin (a `--`
  in the argv would make `wrapi agent` run in the foreground with the flags as task text): never `--net`, `--ro`
  or `--runner`, so the run stays in WrAPI's bubblewrap sandbox (only DIR writable, no network, no home, `.git`
  read-only). The brief is the [`wrapi`](../internal/autopilot/prompts/wrapi.md) template: title and body of the
  task without its header, log and `repo:` line; results as files, a VERIFY.md for the task's check, `DONE: …` last.
- The lane never pushes, merges, tags, or sets a task done. Every sz change is made by the tick.
- **One run per driver**: every run gets one concrete driver, never `pool`, `auto` or a list, and never one an
  active run holds (two runs on one site collide in its browser profile and burn its rate limit). Pick: of
  `wrapi drivers --rank --json` those with score ≥ `min_score`, no cooldown, not excluded, not `local_lane.driver`
  and not busy; `driver` first when it is concrete, then rank score + 2 × the driver's overall rating, then name;
  drivers this task has not used in its cycle beat used ones. No free driver (or no ranking) → the task waits in the
  queue (no fast failure). An active run on `pool`/`auto`/a list (older rows) may sit on any driver: nothing starts
  beside it.
  Helpers (`@ask`, `@delegate`, `@digest`) can't break this: WrAPI opens only the sites of the run's own `--driver`
  and refuses any other the AI names (`client.Within`), so no `--depth 0` is needed here.
- Own cap (`max`, default 4; `autopilot wrapi max N`); the free drivers cap it too. The Claude 5h/7d hold and kill, the worker cap and the ranker
  gate don't apply; `autopilot stop` stops both lanes, `autopilot wrapi stop` only this one.

Each tick (under `wrapi/lock`): `wrapi agent ps --json` reconciles the active runs of `wrapi/runs.tsv`, then lane tasks
are claimed (`status=doing assignee=wrapi`) and started up to the cap.

| Run ended | What the tick does |
|---|---|
| `done` | log `wrapi RUN done on D: <text> — out: DIR` (or worktree + branch), then `status=todo assignee=`, lane tags removed, `verify` + `via-wrapi-done` added (+ `verify-diff` for a worktree). Auto-rating: reliability +6, speed `10 − 20·min(1, min/60)` |
| `running`, but the last line of its log is a wait (`waiting 1m4s: …`: its driver refuses or is down) | `wrapi agent stop RUN`, then as `failed` in the same tick (an attempt, never a fast failure). Only for concrete drivers: `pool` runs fail over inside WrAPI |
| `failed`, `stopped`, `interrupted`, gone from `ps` | errors +1, reliability −6; attempt < `attempts` → at once, in the same tick, on the next free driver (see the pick above): `wrapi agent resume --bg --driver D RUN` keeps the progress; a run gone from `ps` or one that can't be resumed starts afresh; none free → back to the queue. The last attempt failed → `status=todo assignee=`, lane tags removed, log `lane: wrapi failed N× → claude` |
| ended within 2 min, or `start` failed | a fast failure: not counted as an attempt; 3 in a row stop the lane (`wrapi/stopped`) with a notification, `autopilot wrapi start` resumes it |

A `verify` task is an ordinary Claude task. Without `verify-diff` it runs as ECO at low effort: a quick plausibility
check of the files. With a diff, the worker reviews, builds and tests it, commits it on the `wrapi/…` branch and goes the
usual PR way, or discards it. Either way it rates the driver (`autopilot wrapi rate D quality|instructions|honesty S`)
and runs `autopilot wrapi clean ID`. Dirs are removed only then, never automatically; branches stay.

**Review on the lane**: the sandbox has no `sz`, `gh` or logs, so the tick writes the inputs into the run dir:
`tasks.json` (open items and those changed in 7 days, private ones left out), `autopilot.log` (tail, home as `~`),
`lane-runs.tsv`, `ratings.txt`. The agent writes `report.md` and `tasks.sz` (proposed tasks as `sz bulk` lines). On
`done` the tick adds one P1 task `verify: WrAPI daily review DATE` (tags `autopilot,verify,via-wrapi-done`): a Claude ECO
worker applies what holds up. Nothing a WrAPI agent writes reaches the board unreviewed.

**Ratings** (`autopilot wrapi ratings`): per driver and metric (`quality speed reliability instructions honesty`) an
EMA in −10..10. One step: `n += 1; α = clamp(1/(n+1), 0.02, 0.2)`; for a score above the value `α ·= 1/(1 + max(0,
ρ − 1))`, ρ = the driver's errors per request over the pool's (1 without data), so an error-prone driver rises slower
and falls as fast as any other; `value += α·(score − value)`. Only single sites are counted and rated: `pool`, `auto` and
lists are skipped by the lane and refused by `wrapi rate`. **Error journal** (`wrapi/errors.jsonl`,
`autopilot wrapi errors`): every line of an ended run's log matching
`error|timeout|timed out|refused|failed|not submitted|rate.?limit|captcha`, with the log lines before and after it up to
the neighbouring errors (40 at most each), for calibration. `ts` is the time of the error itself (from `wrapi agent log
--json`; without it, the stamp of the step), `command` the action that failed.

### Calibration

Each lane tick ([calibrate.go](../internal/autopilot/calibrate.go), T-0234) reads the journal entries after its cursor
(`wrapi/calib.pos`; read again from the start when the file shrinks) and the ended runs of `wrapi/runtimes.tsv`
(time, driver, status, seconds, seconds waited for an unreachable `wrapi serve`). Journal lines are first sorted into
classes; only two of them steer anything:

| Class | Matches | Effect |
|---|---|---|
| `site` | not submitted, `moving to another site: X`, rate limit, 429, captcha, logged out | the site's penalty +1, decayed from the error's own `ts` (half-life 6 h); `pickDriver` subtracts `min(10, 2×penalty)` from its key. A run that did not fail also books one error (at most one per run: `counts.tsv` is errors per request) in `counts.tsv` (→ ρ of the ratings); a failed run is booked once by the lane already |
| `infra` | the local `wrapi serve` (`127.0.0.1`, `localhost`, `[::1]`) | never a site's fault: a run waiting for it is not stopped as a stall (`--patience` covers it). ≥ 3 in an hour: alarm (log + notification, at most hourly) |
| `run` | the time is up, interrupted, vanished | report only |
| `tool` | `FAILED: exit code N`, missing files | the agent's own commands: report only, nothing about the driver |
| `noise` | a stamped action line (`run … timeout 100 …`) | ignored |

Two knobs set `--timeout` and `--patience` of new runs (`wrapi/timeout`, `wrapi/patience`; missing = config;
`--reset` drops them). Their loop card ([feedback loops](agentic-loops.md)):

| Field | Timeout | Patience |
|---|---|---|
| Setpoint / metric | 1.5 × p90 of done run times | 1.5 × p90 of the serve wait per run |
| Guard | ≥ 20 % of the runs hit the timeout (WrAPI: `stopped`, "the time is up"; `timeout` in `runtimes.tsv`) → target ×1.5 | a run that failed after waiting ≥ 90 % of the patience → target ×1.5 |
| Sensor | `runtimes.tsv`, the newest 50 runs that ended after the last change | same |
| Actuator | 30m … 2h, whole minutes | config value … 30m (never below the config) |
| Error | ln(target / value) | same |
| Gain | 0.5, band ±ln 1.15 (≈ ±15 %) | same |
| Cadence | a step only after 5 runs ended since the last change (D = 0) | same |
| Stop / alarm | continuous: 3 reversals in a row or a knob at its bound → `ALARM` record, log line and one notification; the value holds. A flapping knob stays held until `wrapi calibrate --reset` (the only way out); `loops-off` freezes; undo `--reset` | same |

Every step that measured something is one record in `loops.jsonl` (`L1-wrapi-timeout`, `L1-wrapi-patience`; a held
knob with an unchanged reading is not repeated). `autopilot wrapi calibrate` reports the patterns of the whole journal:
classes, site errors per site, hour of day, step of the error, the most common tool failures, the knobs and penalties.

**Findings on the first journal (108 entries, 2026-12-26 17:37–23:46, all runs on `pool`)**: tool 97, infra 4,
site 3, noise 3, other 1. The journal does not yet say anything about timeouts: none of the 14 lane runs failed, and
`runs.tsv` had no end times (hence `runtimes.tsv`). The `exit code 124` lines are the agent's own `timeout 100 …`,
not a run timeout. Site errors: mercury 2, ecosia 1 (prompt not submitted, moved on inside the pool), the rest of
the pool runs name no site. One `wrapi serve` outage (23:34–23:38, `127.0.0.1:8787` refused, waits 30 s–1 min) hit
two runs at once: an infra event, not a driver's fault. 90 % of the journal are tool failures of the agent itself
(`exit code N` 62, `statat RESULTS.md FROM-N-N` 16, input over the part limit 4, empty grep pattern 4): WrAPI agent
tool UX, not calibration. Hours and steps (5 … 226, median 123) are too few to model: one evening of data, and the
stamps of tool failures are the stamp of their step. From now on runs are on concrete drivers, so every site error is
attributable and the knobs start moving after 5 ended runs.

This replaces the bash tracer `wrapi-army` (branch `army-orchestrator`, `army/SPEC.md`); the semantics are SPEC's, the
lane tags and the review role are newer decisions.

## State

`$XDG_STATE_HOME/agentic/autopilot` (`state_dir`), one small text file per fact, described in
[state.go](../internal/autopilot/state.go). `autopilot.log` has every decision.

Every lane as one uniform record (state, guards, runs with model and full worktree path, queue, last results) comes from
[lanes.go](../internal/autopilot/lanes.go), which `agentic tui` `F12` draws ([docs](agentic-tui.md#f12-autopilots)). A Claude worker's
worktrees are found by the config glob `worktrees` (default `/tmp/ap/{ID}-*`, `{ID}` = task id; git worktrees only):
change it together with the path in your `worker.md` prompt.

## GPU gate

Local models share the owner's desk: the GPU is loud under load. `agentic gpu-gate` is the hard rule every GPU user
reads: GPU work is allowed only while the gate is **open**. It is **closed** while

- a Steam game runs: a process with `SteamLaunch AppId=N` in its command line (Steam's `reaper`, as
  `~/.local/share/Steam/logs/gameprocess_log.txt` shows it) or `SteamAppId=N` in its environment, N > 0. The Steam
  client itself (`steam`, `steamwebhelper`) is ignored: Steam open without a game is fine;
- dunst notifications are paused (`dunstctl is-paused`): waybar's notifications button runs `hyperspace notify toggle`
  = `dunstctl set-paused toggle`, so do-not-disturb is also the GPU's quiet mode. A dunst that does not answer counts
  as not paused;
- `agentic gpu-gate override off` is set (`on` forces it open, `auto` goes back to detection; kept in
  `$XDG_STATE_HOME/agentic/gpu-gate.override`, survives reboots).

`agentic gpu-gate watch` (user unit `agentic-gpu-gate.service`) checks every 2 s and writes
`$XDG_RUNTIME_DIR/gpu-gate.json` atomically: `{"open", "reason": "game:<appid>|dnd|override", "since", "updated",
"override", "source"}`. It closes at once and opens only after 20 s of steady open readings (`--reopen`). On close, in
this order: the local lane's runs pause (`autopilot local sync`, so nothing asks for a model again), `szmelc-router ctl
disable ollama` (only on a live router: a dead one would make `ctl` edit the config; and only if ollama was not
disabled by hand), `ollama stop` for every model in `ollama ps` — and again on every check while closed. On open:
`ctl enable ollama` if the gate disabled it, then the lane resumes. Readers whose state file is older than 10 s
detect the gate themselves (`source: live`), so a stopped watcher never opens it.

```sh
agentic gpu-gate                    # open (watcher, since 18:02:11) | closed game:312520 (watcher)
agentic gpu-gate status -q && …     # exit 0 open, 1 closed
agentic gpu-gate wait --timeout 1h  # block until open
agentic gpu-gate run -- python3 benchmark.py   # wait for the gate and for the GPU, then have it alone
systemctl --user enable --now agentic-gpu-gate.service
```

### One GPU, one model

Ollama holds one model of ~20 GB: two programs with two models evict each other's on every turn, and each waits for the
other's answer plus a load. So whoever uses a model takes a **lease** on it first (`internal/gpulease`). Leases on the
same model go together; others wait for each other, first come, first served.

- **Benchmarks, scripts, anything that talks to ollama itself**: `agentic gpu-gate run [--model M] [--timeout D] [--name N]
  -- CMD`. It waits until the gate is open and the GPU is free, runs CMD, passes its exit code on and gives the GPU back. By
  default CMD has the whole GPU (another `num_ctx` reloads even the same model). `--model M` lets others use M too, and is
  needed when CMD asks for M through WrAPI, whose server would else wait for CMD; M is then the driver's `api.model`
  (`workhorse:latest`, say), not its id. The gate is looked at only at the
  start: when it closes, the watcher unloads CMD's models as before.
- **WrAPI** (`wrapi ask`, `wrapi agent`, chains, the local lane's runs): its server takes a lease for each request to a
  driver with `api.gpu: true` and keeps it for 60 s after the answer, so a conversation does not lose its model between
  two turns. A request waits for up to half of its timeout, then fails with `503` "gpu quiet"; `wrapi agent` tries again
  within its `--patience`.
- **szmelc-router**: its `ollama` provider takes a lease per request to an ollama on this host and keeps it for 30 s. A
  request waits for up to half of the provider's timeout, then the chain goes on to its next entry.
- **szajs-code** with an `ollama/…` model, and other programs that cannot `flock`: `agentic gpu-gate hold --model M
  [--timeout D] [--name N]` as a child process. It prints `held` once the GPU is M's and holds the lease until its stdin
  closes, so also when the parent dies; `overdue` on stdout means that M's turn is over and another model waits: close it
  after the current request. Exit code 75: no lease within `--timeout`. It does not look at the gate.
- **Turns**: while another model is waited for, one model keeps the GPU for 4 min; then its next requests queue
  behind the other's. A `run` is never cut short.
- **The local lane** pauses while a lease that does not go with `local_lane.model` is held or waited for (`lease:<owner>`).
- Programs without a lease (`ollama run` by hand, an agent CLI pointed at ollama) are not held back; the lane still gives way to
  them, see below.

`agentic gpu-gate` lists who holds and who waits. The contract, for other programs: `$XDG_RUNTIME_DIR/gpu-lease/` has per
lease `<id>.lock`, locked with `flock` for as long as its owner lives, and `<id>.json` `{"model" ("" = the whole GPU),
"owner", "pid", "since", "turn", "holding", "fixed" (never gives way, so leases on its model never queue)}`; every look and change happens under a `flock` on the file `mutex` there.

## Local lane

One local model on the GPU as a 24/7 worker: queue tasks (tag `autopilot`) with one of `local_lane.tags` (`via-local`,
`local`; they beat the WrAPI lane's tags) run as `wrapi agent` runs on **one** local driver (`local_lane.driver`, an
`api.kind: "openai"` WrAPI driver for ollama at `http://127.0.0.1:11434/v1` serving `local_lane.model`), one at a time
(one run per driver, like one ollama model at a time: `max` above 1 never starts a second run), outside the Claude budget, whenever the [GPU gate](#gpu-gate) is open. Each tick keeps the lane
busy while the gate is open and tasks wait. Opt-in:

```json
"local_lane": {"enabled": true}
```

Defaults: `driver: "ollama-uncensored"` (`~/.config/wrapi/drivers/ollama-uncensored.json`), `model:
"srchmnmichael/Qwen3.8-Uncensored:q4_K_M"` (19 GB; one tag for everything: a swap to another 17–23 GB model is slow),
`max: 1`, `timeout: 4h`, `attempts: 2`, `tags: ["via-local", "local"]`, `stall: "45m"`, `resume_after: "60s"`,
`resume_tries: 3`, `yield: "10m"`. **Never more than one local run**: keep `max`
at 1 and run nothing else on the GPU beside the lane.

Another model: set `driver` **and** `model` together. The driver file decides what runs; `model` is the name shown
in logs, briefs and the status, and the one model the lane does not give way to: keep both the same. Example for a shared ollama tag (here `workhorse`, a Modelfile with its own `num_ctx`),
with `"model": "workhorse:latest"` in `~/.config/wrapi/drivers/ollama-qwen.json` (a user file replaces the built-in):

```json
"local_lane": {"enabled": true, "driver": "ollama-qwen", "model": "workhorse:latest"}
```

- **Gate closed**: no new runs; running ones are stopped resumably (`wrapi agent stop`, row status `paused`, the task
  stays claimed and keeps its slot) and resumed with `wrapi agent resume RUN --bg` when it opens. Local tasks wait;
  they never fall back to Claude while the gate is shut. A run interrupted by a reboot is resumed too.
- **One model at a time**: the lane gives way to every [lease](#one-gpu-one-model) on something else than its model, and
  to programs that use another model without one: while `ollama` `/api/ps` shows a model on the
  GPU other than `local_lane.model` (small `*embed*` models aside), the lane sees the gate as closed (`model:<name>`) and pauses. It resumes
  `resume_after` later, once that model is gone or was not used for `yield` (default `10m`, `"0"` = never give way).
  Checked on every tick (~1 min). `model` must therefore be the tag the driver really asks for, else the lane gives way
  to itself. `yield: "0"` turns off both.
- **Self-heal** (the gate flaps: DND, games, `override`, `local stop/start`):
  - *Debounce*: pause at once on close; resume paused runs and start new ones only after the gate stayed open
    `resume_after` (default `60s`; the watcher's `since`, or the lane's own first-seen-open time for a live reading).
    The watcher's hook fires only on a change, so a debounced resume lands on the next timer tick (~1 min). Resume is
    always `wrapi agent resume` (the run keeps its context), never a restart.
  - *Dead runs*: a run that ended (`done`, `failed`) or was stopped outside the lane (`wrapi agent stop` by hand) is
    never paused or resumed: it stays `active`, and once the gate is open reconcile books it (done → review; else
    failed → next attempt). A paused run resumed by hand is adopted as running. A resume that never gets the run
    running (the command fails, or it stops again) is retried `resume_tries` times (default 3), then the run fails.
    (A run stopped by hand *while paused* looks like the lane's own pause and is resumed: stop the task instead.)
  - *Stall watchdog*: `stall` (default `45m`: healthy runs had gaps up to 21 min between agent lines; `"0"` = off) of open-gate time without new agent lines in
    `progress.md` → `wrapi agent stop`, failed, a `warn` notification, then the next attempt (same driver: the lane
    has one) or Claude. Blank lines, the lane's own `HH:MM:SS lane:` paragraphs, paused or closed time and the harness
    step count do not count (a looping model steps without progress; the T-0290 run sat 6.5 h at 710 steps).
  - `local start` clears the fast-failure stop and the runs' resume/stall counters, re-syncs with the gate and kicks
    a tick. The WrAPI lane needs none of this (no gate; its runs time out within `timeout` and a refusing driver is
    switched at once); the router lane is synchronous.
- **Onboarding**: the file `onboard` (default `~/.config/agentic/local/ONBOARD.md`: who the owner is, where things
  are, how to work) is copied into every run dir as `.lane/ONBOARD.md` (a dir git ignores, so it never lands in a diff) and the brief tells the agent to read it first (a file,
  not brief text: `wrapi agent` caps one message at 8000 chars); home paths become `~` for runs with helpers.
  A missing file means no onboarding (the run still starts); `"onboard": ""` turns it off.
  `agentic autopilot local onboard` prints the effective brief (the path plus its text), or `no onboarding (PATH missing)` / `onboarding off`.
- **Isolation** as on the WrAPI lane: a fresh dir under `out_dir`, or for a task with a `repo: PATH` line a fresh
  worktree on branch `local/<ID>-<attempt>` from `origin/main`; no `--net`; never a push, merge, tag or `done`.
- **Private tasks** may run here (`private: true`, the default): the run gets `--depth 0` (no `@delegate` helpers),
  so nothing of it leaves the machine. Other runs may hand dull sub-parts to WrAPI helpers; their brief has no home
  paths. The driver is never a list, `pool` or `auto` (those fail over to web sites); retries stay on it.
- **Read-only context**: a task body line `ro: PATH[,PATH…]` gives the run those directories read-only (`--ro`); the
  line itself stays out of the brief.
- **ATOMIC progress**: every run dir has `progress.md`, append-only. The brief (`local.md`) makes the agent append one
  short paragraph per step at once; the lane appends one per event (start, pause, resume, end). After a pause the
  agent goes on from its tail.
- **End**: done → back to the Claude lane tagged `verify` + `via-local-done` (`verify-diff` for a worktree); a failed
  run retries (`attempts`, default 2), then Claude takes the task. Three runs in a row that die within 2 min stop the
  lane (`local start` resumes it).
- **Harness**: `LocalAgents` (Prepare, Start, Runs, Stop, Resume, Remove) is the seam; the built-in one is `wrapi
  agent` (`harness: "wrapi"`, `cmd`, `addr`). szmelc-code or szajs-code plug in behind the same interface (T-0289).
- The WrAPI server loads drivers at start: after adding a driver to `~/.config/wrapi/drivers/`, restart it.

**From the interim runner** (`local-lane-interim.service`, queue `~/.local/state/local-lane/queue.txt` lines
`TASK|ro_dir,ro_dir|depth`, current run in `.../local-lane/current` as `TASK RUN DIR`), one model at a time throughout:

1. Install the new `agentic`, set `"local_lane": {"enabled": true}`, enable `agentic-gpu-gate.service`.
2. `systemctl --user stop local-lane-interim.service` (its `wrapi agent` run is its own unit and goes on).
3. `read -r t r d < ~/.local/state/local-lane/current && agentic autopilot local adopt "$t" "$r" "$d"`.
4. Each queue line → tag the task `autopilot,via-local` and add `ro: <dirs>` to its body (depth 0 = mark it private,
   or leave it: public runs may use helpers). The queue order becomes the autopilot rank (prio, scores).
5. `systemctl --user disable local-lane-interim.service`; the timer's next tick runs the lane.

## Router lane

Opt-in (`"router_lane": {"enabled": true}`): queue tasks (tag `autopilot` plus an exact lane tag,
default `via-router`) run as one chat completion on a non-Claude provider through szmelc-router
(`url`, default `http://127.0.0.1:8788/v1`; `model` `auto` or a model it lists). The router holds
every key; the lane sends none. v1 is text only: the answer goes to `<out_dir>/<ID>/<epoch>.md`
(default `~/.local/share/agentic/router-lane/out`) and the task log, then the task goes back to
Claude tagged `verify` and `via-router-done`; a failed run leaves the lane at once (tag
`via-router-failed`, no retries). Never private tasks, never a push. Runs are
synchronous, at most `max` per lane and pass, each under `timeout`. The pass is not in the tick: the
tick starts `agentic autopilot router tick` as its own transient unit `szmelc-autopilot-router`
(unless it still runs) and goes on at once, so a slow lane never delays the Claude hold/kill guard
(T-0362). That unit is not an `ap-*` worker: the kill does not stop it and it takes no slot.

Guards before every run (the Claude budget hold does not apply: the lane is outside that budget):
`agentic autopilot router stop`, and the usage
meter from `GET /v1/usage` (the `provider` row, or the totals row for `auto`): status must be `ok`,
today's requests below `max_daily` (0 = no own cap), the used fraction of every limit the router
knows below `hold`; at `kill` the lane stops itself and notifies. `agentic autopilot router` prints
the meter and the verdict; `agentic autopilot router run ID` runs one task now (also with the lane
off; `--force` skips the guard).

```json
"router_lane": {"enabled": true, "url": "http://127.0.0.1:8788/v1", "model": "auto",
  "max": 1, "tags": ["via-router"], "max_daily": 200, "hold": 0.9, "kill": 0.98}
```

### Provider lanes

`"provider_lanes"` adds more lanes of the same kind, each pinned to one router provider (T-0213):
GLM = `zai`, Gemini = `google`, `wrapi`, `ollama_cloud`, … Each lane has its own `name` (lowercase
slug), `provider` (its meter row, required), tags (default `autopilot-<name>`), assignee (default
`router-<name>`), guard and state files (`router/<name>.stopped`, `router/<name>.last`). `model`
defaults to the provider name (the router's pinned alias), for `wrapi` to `wrapi/pool` (the router knows no model
`wrapi` and answers it from another provider, even with the fallback off); every other empty field inherits
`router_lane`'s (`url`, `timeout`, `out_dir`, `max`, `max_tokens`, `hold`, `kill`). A tag routes to
one lane only (the config check refuses a shared tag). The router holds and rotates the keys (per
429); no lane ever sees one. Requests are pinned (`X-Freellm-Fallback: off`, `X-Freellm-Forever: on`): an
overloaded model is waited for until `timeout`, never replaced by another provider, and an answer from
another provider fails the run. Lanes run in config order after `router_lane`, each up to its own `max`.

```json
"provider_lanes": [
  {"name": "glm", "provider": "zai", "model": "zai/glm-4.7-flash", "enabled": true, "max_daily": 100},
  {"name": "gemini", "provider": "google", "enabled": true, "max_daily": 100},
  {"name": "wrapi", "provider": "wrapi", "enabled": true, "max_daily": 50, "timeout": "3m"},
  {"name": "ollama-cloud", "provider": "ollama_cloud", "enabled": false, "model": "ollama_cloud/nemotron-3-super"}
]
```

`wrapi` holds while a run of the WrAPI agent lane is active (never two runs on one site driver). `ollama_cloud` needs a
paid plan: without one every model tried answers HTTP 402 (2026-12-28), while the router's meter still says `ok`, so the
guard does not catch it. Keep it off until there is one.

GLM: name the model. `glm-4.7-flash` is free on the regular Z.ai API (often overloaded: 429 code 1305, short
waits); GLM-5.x needs a balance (429 code 1113). Do not point the router at the Coding Plan endpoint
(`/api/coding/paas/v4`): the [plan](https://docs.z.ai/devpack/usage-policy) allows only supported tools, and
repeated violations can get the account banned.

`agentic autopilot router lanes` lists every lane with its verdict; `--lane NAME` picks one for
`usage`, `run`, `stop` and `start` (`agentic autopilot router --lane glm run T-0042`).

### ZCode lane (kind `zcode`)

A provider lane with `"kind": "zcode"` is an agent run and not a chat completion: one turn of the ZCode CLI (GLM coding
plan) in a fresh worktree of the task's `repo: PATH` line, ending in a **draft PR**. Tags, stop/start, `router --lane
NAME`, the task's way back to Claude (`verify`, `verify-diff`, `via-router-done`) and "failed = off the lane at once" are
those of the other lanes. **Off by default, and never run live yet** (see Known gaps).

```json
{"name": "zcode", "kind": "zcode", "enabled": false, "max_daily": 10, "auth_cmd": []}
```

| Field | Default | Meaning |
|---|---|---|
| `auth_cmd` | empty | command (argv) that prints the model key; empty = the lane holds. The lane never mints or looks up a key itself |
| `model` | `account:zai-individual-coding-plan/GLM-5.3` | must be of that account: the meter sees no other |
| `cmd` | `zcode` | the wrapper; must know `--wrapper-info` |
| `timeout` | `45m` | the whole turn |

- **Guard:** the credit estimate of `agentic army`'s `zai` provider (5h and 7d windows from ZCode's local log) against
  `hold`; unknown usage holds. No kill: a plan window resets by itself. `max_daily` counts the lane's own runs.
- **Sandbox (bubblewrap, required):** only the worktree and ZCode's request log are writable, `.git` is read-only, home is
  empty, the environment is cleared. The model has file tools only: no shell, web or helpers. The network stays open
  (the CLI needs it). The key is passed over the protocol, not the environment.
- **PR:** the engine commits (no hooks), pushes `<name>/<ID>-<epoch>` and opens the draft with `gh`. Refused: an empty
  diff, anything under `.github/`, a nested `.git`. It never merges, and nothing was built or tested: the verifier does that.
- **Unit:** `szmelc-autopilot-router-<name>`, so a long run does not delay the chat lanes. A task still claimed when the
  next pass gets the lock is what a dead run left; it goes off the lane. Worktrees are kept in `<out_dir>/../wt`.

## Tests

`go test ./internal/autopilot` runs every tick path against stand-ins for all external commands. The engine replaces a
bash prototype with the same state files; to compare both on the same scenarios (commands with full prompts, state and
log must match):

```sh
AUTOPILOT_LEGACY=/path/to/prototype AUTOPILOT_LEGACY_CONFIG=~/.config/agentic/autopilot.json \
  go test -run LegacyParity ./internal/autopilot
```

## Known gaps

- Only Claude Code workers (through `centrala`), WrAPI agents and the local lane (`wrapi agent` on a local driver), and only systemd.
- Local runs pause/resume on the gate at a step boundary of WrAPI's agent; a reply in flight is cut (the model is
  stopped), and the resumed run starts a new chat with a hand-over.
- The ZCode lane has never finished a live run. Headless, the app-server refuses the account model at `session/create`
  ([agentic-zcode.md](agentic-zcode.md), Known gaps), so an `auth_cmd` alone is not enough.
- The TUI tab does not show the WrAPI lane yet (`autopilot status` and `autopilot wrapi` do).
- A lane run cannot reach the network for commands; research rests on what the web AI itself looks up.
- The budget is one Claude subscription; limits of other providers ([army](agentic-army.md)) are not used yet.
