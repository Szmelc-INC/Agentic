# agentic tui

Full-screen dashboard over the same `state.Report` as `agentic status`.

```
agentic tui [--refresh 30s] [--tab autopilot]     # bare `agentic` on a terminal (stdin and stdout TTY) opens it too
```

| Key | Action |
|---|---|
| `tab` / `shift+tab`, `1`..`9` | switch tab |
| `/` | filter the active tab (`enter` keeps, `esc` clears; switching tabs clears) |
| `:` | command palette: tab names, section names (`autopilots`, `permissions`, `discovery`, or `f2`..), `goto N`, `refresh`, `help`, `quit` (`Tab` completes) |
| `r` | refresh now (also automatic every `--refresh`) |
| `?`, `F1` | help overlay (markdown via glamour): all keys, commands, sections, docs links, keys of the open tab or section |
| `F2`..`F12` | open a section over the tabs (same key again or `esc`: back; `tab`/`1`..`9` also leave it) |
| `q`, `ctrl+c` | quit |

## Sections (F-keys)

F-keys work from any tab and from the help, palette and filter. The footer lists them. Each section loads only while open
(on open, on `r`, and on its own refresh interval), in a `tea.Cmd`.

| Key | Section | Shows | Keys |
|---|---|---|---|
| `F1` | help | the help overlay | |
| `F2` | Autopilots | Claude autopilot (state, mode, cap, budget plan with 5h/7d gauges, reset countdowns and tier, 24h review, workers, queue head), regulator (last `regulate` decision, u5/u7/level sparklines from the log), WrAPI lane (runs, queue, ratings table, last `errors.jsonl` entries), local lane and GPU gate, log tail. Without an autopilot: the claude provider's windows from the Report. | `p` pause/resume, `m` next mode, `+`/`-` worker cap, `g` regulate now, `↑`/`↓` select worker, `x` kill it (`y` confirms), `e` escalate its next run one effort up, `w` WrAPI lane on/off, `[`/`]` lane cap, `t` tick now |
| `F3` | Permissions | `centrala perm show`: the current workspace's `settings.local.json` (live) and the base settings: dirs, allow/ask/deny, hooks, env keys (values masked), backup count, change-log tail | `u` undo the newest workspace change (`centrala perm undo`, `y` confirms; the base is read-only here), `/` filter |
| `F4` | Discovery | harnesses (config detected, binary on PATH), `wrapi drivers --rank` (exclusions grouped), providers, local models (ollama installed/loaded), repos with sessions, open sessions | `r` re-scan, `/` filter |

`F5`+ are free (roster, SZTAB board).

Tabs: Status (providers with 5h/7d gauges, tier and max agents, running agents = `doing` tasks with a runner other
than `main`, with the last line of `logs/<runner>.md`), Sessions (table; `enter` opens the board: tasks, `GOALS.md`,
last 3 lines of each `logs/*.md`; `esc` back). Profiles (M3), Backups (M4) and ARMY (M5) have their own screens; Centrala (60) lists [centrala](centrala.md) workspaces: `enter` resumes one in claude (the TUI suspends meanwhile), `d` marks it done. `centrala tui` opens straight on that tab. Autopilot (70) shows the [worker pool](agentic-autopilot.md): `p` pauses or resumes, `m` next mode, `+`/`-` worker cap, `t` tick now, `x` stops the selected worker after a confirmation.

## Adding a section

```go
func init() { tui.RegisterSection(5, func() tui.Section { return &mySection{} }) }
```

`tui.Section` is `Title`, `Keys`, `Update(msg, *state.Report)`, `View(*state.Report, w, h)` and `Refresh() time.Duration`.
It gets `tui.RefreshMsg` when it opens, on `r` and every `Refresh()` while open; keys the core does not use reach it.
`Configurable`, `Filterer` and `Addressed` (match the section title) work as for tabs. Registering a taken F-key
replaces the section; titles must differ from tab titles.

## Adding a tab

```go
func init() { tui.RegisterScreen(30, func() tui.Screen { return &myScreen{} }) }
```

`tui.Screen` is `Title`, `Update(msg, *state.Report)`, `View(*state.Report, w, h)`, `Keys`. Registering the order of a
placeholder (Profiles 30, Backups 40, ARMY 50) replaces it. Optional interfaces: `Configurable` (gets styles),
`Filterer` (gets the `/` filter). Screens get `tui.ReportMsg` after every refresh.
Messages from background loads reach only the active tab, unless they implement `Addressed`.

The TUI changes no config files except through `F3` `u` (restores the newest workspace settings backup, like
`centrala perm undo`); the other files it writes are the ARMY ledger (`$XDG_DATA_HOME/agentic/ledger.json`), like `agentic army status`, and a workspace's `MISSION.md` when you press `d` on the Centrala tab, and the autopilot state files behind the keys of its tab and of `F2` (mode, caps, pause, escalation, lane switches,
regulator). Data loads in a `tea.Cmd`, so the UI never blocks on a slow provider.
