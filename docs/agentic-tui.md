# agentic tui

Full-screen dashboard over the same `state.Report` as `agentic status`.

```
agentic tui [--refresh 30s] [--tab autopilot]     # bare `agentic` on a terminal (stdin and stdout TTY) opens it too
```

| Key | Action |
|---|---|
| `tab` / `shift+tab`, `1`..`9` | switch tab |
| `/` | filter the active tab (`enter` keeps, `esc` clears; switching tabs clears) |
| `:` | command palette: tab names, section names (`autopilots`, `permissions`, `discovery`, or `f3`..), `goto N`, `refresh`, `help`, `quit` (`Tab` completes) |
| `r` | refresh now (also automatic every `--refresh`) |
| `?`, `F1` | help overlay (markdown via glamour): all keys, commands, sections, docs links, keys of the open tab or section |
| `F2`..`F12` | open a section over the tabs (same key again or `esc`: back; `tab`/`1`..`9` also leave it, except in `F12`, where they switch autopilots) |
| `q`, `ctrl+c` | quit |

## Sections (F-keys)

F-keys work from any tab and from the help, palette and filter. The footer lists them. Each section loads only while open
(on open, on `r`, and on its own refresh interval), in a `tea.Cmd`.

| Key | Section | Shows | Keys |
|---|---|---|---|
| `F1` | help | the help overlay | |
| `F3` | Permissions | `centrala perm show`: the current workspace's `settings.local.json` (live) and the base settings: dirs, allow/ask/deny, hooks, env keys (values masked), backup count, change-log tail | `u` undo the newest workspace change (`centrala perm undo`, `y` confirms; the base is read-only here), `/` filter |
| `F4` | Discovery | harnesses (config detected, binary on PATH), `wrapi drivers --rank` (exclusions grouped), providers, local models (ollama installed/loaded), repos with sessions, open sessions | `r` re-scan, `/` filter |
| `F12` (or `F2`) | Autopilots | one tab per autopilot, see below | see below |

`F5`..`F11` are free (roster, SZTAB board).

### F12 Autopilots

`1`..`9`, `tab`/`shift+tab` and `←`/`→` switch autopilots here (`esc` or `F12` goes back to the main tabs). Tab 1 **Central**
is all of them: the Claude budget (5h/7d gauges, tier, 24h review), a table of the lanes, every running worker, verify
and review, the regulator (last decision, u5/u7/level sparklines). Then one tab per lane: 2 Claude, 3 WrAPI, 4 Local (ollama), 5 Router
(`router_lane`), 6 and up the `provider_lanes` of `autopilot.json` in order (GLM, Gemini, …). A lane the config leaves
out keeps its tab, in grey. Without an autopilot: the claude provider's windows from the Report.

A lane tab shows its state and why, guards (budget lines, caps, meter, GPU gate, fast failures), queue, last results, log
(WrAPI also: driver ratings, last `errors.jsonl` entries), and per worker: model, effort, identity (`Skajnet` when the
run's directory carries the identity pack), unit or agent id, elapsed time, and the full path of its worktrees
(`worktrees` in `autopilot.json`, default `/tmp/ap/{ID}-*`) and workspace, wrapped and never cut.

| Key | Action |
|---|---|
| `s` (Central: `p` Claude, `w` WrAPI) | stop / start the lane, `y` confirms; running workers finish |
| `↑`/`↓`, `x` | select a worker, kill it (`y` confirms, every other key is a no). A Claude task stays claimed and may be resumed on the next tick; a WrAPI or local run ends as `killed` (no rating, no failure, no attempt used) and its task goes back to the queue. Router runs are one request inside the tick and can't be killed |
| `+`/`-` (Central: Claude; `[`/`]` WrAPI) | cap of the lane (router lanes: config only) |
| `m`, `e`, `g` | Claude: next mode, escalate the worker's next run one effort up, regulate now |
| `t`, `/` | tick now; filter queue and results |

### Provider colors

One color per provider in every tab and section (`internal/agentic/tui/palette.go`): claude, wrapi, ollama (local), zai
(GLM), google (Gemini), router, codex, openrouter, groq; others are silver. Override by name in the claude-budget config:
`"colors": {"providers": {"zai": "#e0b84c"}}`.

Tabs: Status (providers with 5h/7d gauges, tier and max agents, running agents = `doing` tasks with a runner other
than `main`, with the last line of `logs/<runner>.md`), Sessions (every agent's sessions, see below; `b` flips to
the project's `.sessions/` boards: `enter` opens one: tasks, `GOALS.md`, last 3 lines of each `logs/*.md`; `esc` back). Profiles (M3) and Backups (M4) have their own screens. ARMY (M5) has six views (`←`/`→` or `[`/`]`): **Providers** (measured windows, state, session queue), **Roster** (the bulk workers of `army roster`; `↑`/`↓` picks one, its card is on the right, `J`/`K` scroll it), **Quota** (the shared quota ledger of `army take`: used, left, resets, closed buckets; `a` also shows untouched limits), **Plan** (`army plan` in the tab: `p` in any ARMY view asks for `PATH… [flags]`, the flags of the `army tui` palette, `enter` measures the paths in the background and shows pack sizes, requests, ETA, recommended workers and preflight; `p` again edits the last line, `a` lists skipped workers and all warnings; paths with spaces only work in `army plan`), **Events** (its log, newest first) and **Scan** (cached results of the [disk scan](agentic-army.md#disk-scan); `s` in any ARMY view lists the disks with the expected time and scans only after `y`, `space` takes a disk off, `x` stops, `a` shows every path). `/` filters the open view (not Plan) and `r` rereads the files (a plan is only recomputed with `p`, `enter`). Centrala (60) lists [centrala](centrala.md) workspaces: `enter` resumes one in claude (the TUI suspends meanwhile), `d` marks it done. `centrala tui` opens straight on that tab. Autopilot (70) shows the [worker pool](agentic-autopilot.md): `p` pauses or resumes, `m` next mode, `+`/`-` worker cap, `t` tick now, `x` stops the selected worker after a confirmation. Tasks (80, key `8`) is the SZTAB board: four views (`←`/`→` or `[`/`]`): **Queue** (running work first, then every
lane's queue in the autopilot's rank order, with lane, place `#N`, `⏸ unit` when parked on a long job and the lane's
state), **Not queued** (every other open task with the reason: blocked and on what, doing by someone else, no
`autopilot` tag, open deps; from `autopilot.Config.NotQueued`, which mirrors the ranker), **Done** (done and dropped,
newest first) and **Questions**. `enter` toggles a detail pane (`sz show`: body and log, `J`/`K` scroll). Actions ask
for a value where needed and then for `y`: `s` status, `p` prio, `t` tags, `d` deps, `a` assignee, `b` block with a
reason / unblock (back to `todo`), `c` comment (`sz log`), `A` answer a question, `e` effort of the next run (`agentic
autopilot escalate`), `x` kill the task's run. It reads `sz ls --all --json` and writes only through `sz set`, `sz log`
and `sz answer` (one writer, every change a git commit in the store, author `$SZ_BY` or sz's default, never the
autopilot); `🔒` marks private and secret items, and nothing the tab shows leaves the machine. Without an autopilot
it still lists and edits, without queue.

## Stale binary

Every full-screen TUI here (`agentic tui`, `army tui`, `claude-budget tui`, `ctp`) checks its own executable every
20 s (`internal/selfexe`). When a rebuild or upgrade replaced it (`/proc/self/exe` ends in ` (deleted)`, or the file
at that path has a new inode, mtime or size), a red line on top says so and `ctrl+r` quits, restores the terminal
and re-execs the new build with the same arguments. Without it a dashboard left open keeps running old code for hours.

## Adding a section

```go
func init() { tui.RegisterSection(5, func() tui.Section { return &mySection{} }) }
```

`tui.Section` is `Title`, `Keys`, `Update(msg, *state.Report)`, `View(*state.Report, w, h)` and `Refresh() time.Duration`.
It gets `tui.RefreshMsg` when it opens, on `r` and every `Refresh()` while open; keys the core does not use reach it.
`Configurable`, `Filterer` and `Addressed` (match the section title) work as for tabs. Registering a taken F-key
replaces the section; titles must differ from tab titles. `tui.RegisterSectionAlias(2, 12)` gives a section a second key;
`Capturer` lets it take keys before the core does (its own tabs on `1`..`9`, every key while it asks a question).

## Adding a tab

```go
func init() { tui.RegisterScreen(30, func() tui.Screen { return &myScreen{} }) }
```

`tui.Screen` is `Title`, `Update(msg, *state.Report)`, `View(*state.Report, w, h)`, `Keys`. Registering the order of a
placeholder (Profiles 30, Backups 40, ARMY 50) replaces it. Optional interfaces: `Configurable` (gets styles),
`Filterer` (gets the `/` filter), `Capturer` (takes every key, `q` and digits included, while it shows a prompt), `Activatable` (told when it becomes or stops being the visible tab; the Tasks tab skips reloads while hidden and catches up once when shown).
Screens get `tui.ReportMsg` after every refresh.
Messages from background loads reach only the active tab, unless they implement `Addressed`.

The TUI changes no config files except through `F3` `u` (restores the newest workspace settings backup, like
`centrala perm undo`); the other files it writes are the ARMY ledger (`$XDG_DATA_HOME/agentic/ledger.json`), like `agentic army status`, the scan cache next to it after a scan you confirmed, and a workspace's `MISSION.md` when you press `d` on the Centrala tab, and SZTAB through `sz` on the Tasks tab, and the autopilot state files behind the keys of its tab and of `F12` (mode, caps, pause, escalation, lane switches,
regulator). Data loads in a `tea.Cmd`, so the UI never blocks on a slow provider.

## Sessions: every agent, everywhere

The Sessions tab (and `agentic sessions`) lists the sessions of every agent harness on this machine, newest first,
one color per harness (the palette above; centrala and autopilot rows are Claude sessions, in Claude's color, with
the kind after a slash). Discovery (`internal/agentsess`) reads only bounded parts of files and never writes:

| harness | read from | resumed with (in the session's directory) |
|---|---|---|
| claude | `~/.claude/projects/*/*.jsonl` (head + tail: cwd, custom title, first prompt) | `claude --resume ID` |
| codex | `~/.codex/sessions/**/rollout-*.jsonl`, names from `session_index.jsonl` (`$CODEX_HOME`); `~/.codex/archived_sessions/` (status `archived`) | `codex resume ID`; an archived one after `codex unarchive ID` (Codex refuses it otherwise) |
| gemini | `~/.gemini/tmp/<project>/chats/session-*.json[l]`; project = `projects.json` name, sha256 of the path or `.project_root` | `gemini --resume UUID` |
| zcode | `~/.zcode/v2/sessions/*/sess_*.json` (the leading `meta` only), plus the interactive sessions only the CLI knows: `session` table of `~/.zcode/cli/db/db.sqlite`, read-only, needs `sqlite3` (skipped without it) | `zcode --resume sess_…` |
| wrapi | `~/.local/state/wrapi/agents/*/{run,status}.json` (agent runs; chats are not resumable) | `wrapi agent resume ID`; a running run opens `wrapi agent log ID -f` |
| local | WrAPI runs whose directory is under `~/.local/share/agentic/local-lane` | as wrapi |
| claude/centrala, claude/autopilot | `~/.centrala/ws/*` (`$CENTRALA_ROOT`): one row per workspace, folding its Claude sessions; workers are `-ap-t-` workspaces | centrala's own launch line with `--resume` of the newest session (`--continue` if none) and its env |

Keys: `enter` resumes the selected session in a **new window**: a tmux window inside tmux, else a new terminal
window; `o` resumes it here (the TUI suspends); `t` steps the harness filter (all, claude, codex, gemini, zcode,
wrapi, local, centrala, autopilot); `/` filters by words in harness, kind, id, title, cwd or status; `R` rescans
(also on showing the tab after a minute). A session written to in the last 2 minutes (a WrAPI run: status
`running`) shows `●`; `enter` on it first warns and opens a second window only on a second `enter`. Nothing
running is ever stopped. A session whose directory is gone is a flash, not a launch.

Where `enter` opens: `AGENTIC_SESSIONS_OPEN=auto|tmux|terminal|here` (default auto). The terminal is
`AGENTIC_TERMINAL`, a template with `{cwd}`, `{title}` and `{argv}` (e.g. `"kitty --directory {cwd} {argv}"`), else
`$TERMINAL`, else the first of kitty, foot, alacritty, wezterm, ghostty, konsole, gnome-terminal, xterm.

```
agentic sessions                         # table, newest first
agentic sessions --harness codex,gemini  # only these (harnesses or kinds)
agentic sessions T-0324 --json           # query words, JSON
agentic sessions open 4b62b294           # id, id prefix or harness:id; --mode here|tmux|terminal, --dry-run
```

A full scan of ~1000 sessions takes about 0.4 s. The szmelc-mem index is deliberately not used: it has no session
renames (`custom-title`), so every transcript would still have to be read, and at most ~0.2 s is left to save.
