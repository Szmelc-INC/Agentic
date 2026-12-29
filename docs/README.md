# docs

Reference and planning documents that do not belong to one topic folder.

| Doc | What |
|---|---|
| [ROADMAP.md](ROADMAP.md) | `agentic` spec, contracts and milestones (all done in v0.3.0) |
| [agentic-tui.md](agentic-tui.md) | `agentic tui`: tabs, F-key sections (autopilots, permissions, discovery), keys, pluggable screens; `agentic sessions` (every agent's sessions, resume) |
| [agentic-profiles.md](agentic-profiles.md) | `config`, `snapshot`, `profile`: safety model, what is never captured |
| [agentic-backup.md](agentic-backup.md) | `backup run/list/verify/restore/prune/schedule`, encryption |
| [agentic-army.md](agentic-army.md) | `army`, `provider`: providers, env vars, ledger, queue, worker roster, quota ledger (`take`), job sizing (`plan`) |
| [agentic-autopilot.md](agentic-autopilot.md) | `autopilot`: unattended worker pool, limits, queue order, prompts, contracts |
| [agentic-loops.md](agentic-loops.md) | layered feedback loops L0–L4 over the autopilot: contract, `loops.jsonl`, stability rules |
| [agentic-zcode.md](agentic-zcode.md) | `zcode run/usage/sessions`: headless ZCode app-server driver, result JSON, auth |
| [agentic-doctrine.md](agentic-doctrine.md) | `doctrine show/install`: how an agent works, one text per harness; `wrapi` passthrough |
| [agentic-harnesses.md](agentic-harnesses.md) | Supported harnesses, captured paths, `harness install` |
| [centrala.md](centrala.md) | `centrala`/`hq`: central session launcher, workspaces, `perm` self-config, plugin |
| [tts.md](tts.md) | `tts`: local text to speech, CLI, TUI and OpenAI-compatible server |
| [claude-budget.md](claude-budget.md) | Usage windows and `claude-budget` (sources oauth/probe/snapshots, plan) |

Topic docs live next to their topic: [agents](../agents/README.md), [providers](../providers/README.md),
[harnesses](../harnesses/README.md).
