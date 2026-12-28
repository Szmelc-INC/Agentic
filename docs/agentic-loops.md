# Layered feedback loops (L0–L4)

The autopilot is regulated by several feedback loops, one per layer. Each outer loop measures the
loops below it and tunes them; none of them may override the hard budget guards. This page is the
contract: what each loop senses, steers and logs. Code: `internal/autopilot/loops.go` (SZTAB T-0210).

Status: **L1 runs and logs, L2 logs its sensor only, L0, L3 and L4 are designed but not built.** Each loop is
added on its own and verified on real `loops.jsonl` data before the next one goes on top of it.

## Contract

Every loop step appends one JSON line to `<state_dir>/loops.jsonl` (`agentic autopilot loops`):

| Field | Meaning |
|---|---|
| `at` | epoch seconds of the reading |
| `loop` | `L0-worker`, `L1-scheduler`, `L2-pace`, `L3-ranker`, `L4-meta`; `L1-wrapi-timeout`, `L1-wrapi-patience` ([WrAPI calibration](agentic-autopilot.md#calibration)) |
| `sensor` | the raw readings the step used (name → number) |
| `setpoint`, `error` | what the loop steers to; error = setpoint − measured (sign per loop below) |
| `actuator`, `from`, `to` | what it moves and its value before/after (`from` = `to` when it held) |
| `gain`, `cadence_s` | step size (0 = discrete step) and configured interval |
| `measured` | false = no valid error this step (first sample, stale sensor, too soon) |
| `frozen`, `reversals` | the kill switch or a freeze kept the actuator; direction reversals this window |
| `why` | the rule that decided |

Rules:

- An outer loop reads only `loops.jsonl` records of the loops below it, never their state files.
- **Kill switch:** `agentic autopilot loops off` creates the flag `loops-off`. Every loop still measures and logs (`frozen: true`) but
  none actuates. `loops on` clears it.
- **Hard guards are not loops.** Spawn stop, hold and kill (u5 88/97/99%, u7 98.5/99.3%; `engine.go` `guard`) and
  the escalation guard run whatever the loops say, kill switch or not.
- Every actuator is bounded (clamped range), rate-limited (at most one step per cadence), has a dead band
  and hysteresis, and freezes after more than two direction reversals in one window.

## Stability bounds (T-0224)

Notation: for level *i*, *a* is the one-step lag, *b* the input gain and *d* the delay, in samples of level *i−1*.
The critical gain is g_crit = (1−a)/b.

- Two levels, no delay: stable for any cadence iff g < g_crit. With a delay d = m (cadence ratio m),
  the safe gain is ≈0.52–0.61·g_crit; with a 2-block delay ≈0.36–0.44·g_crit.
- Four levels (L1–L4), measured: ≈0.20·g_crit without delay, 0.10 with a 1-block delay, 0.07 with 2 blocks. Keep
  every outer gain below these. The n ≥ 3 bounds are measured, not proven.
- Cadence ratio m ≥ 4 between neighbouring levels (telemetry jitter). Judge stability by the monodromy product over
  one outer period, not by the per-step spectral radius.
- Clamp every outer output (saturation).

Code and derivation: `Szmelc-INC/Research`, `Cybernetics/algorithms/cybernetics/hierarchy.py`. The cards of the
existing loops are in `Cybernetics/loops/`.

## The loops

### L0 worker (not built)

| | |
|---|---|
| Sensor | logged steps of the task (sz log) vs. the plan in its brief; run time; budget used by the run |
| Setpoint | progress per unit of budget at the planned effort |
| Error | planned − actual progress rate |
| Actuator | worker effort (`autopilot escalate`), at most once per run |
| Cadence | once per run (the worker's own judgement today) |
| Log | one record per finished run: effort from → to, run time, outcome |

Today the worker escalates itself. The loop would log every run, so that L3 and L4 can see escalations.

### L1 scheduler (`regulate.go`, logging)

| | |
|---|---|
| Sensor | u5, u7, h7, minutes to the 5h reset; 5h burn rate since the last sample |
| Setpoint | `target = min(land5, u5 + need7·min(t5, t7))` |
| Error | `target − proj`, with `proj = u5 + rate·t5`; > 0 = under target |
| Actuator | ladder level (worker cap × mode), ±1 per step (−2 near the hold limit) |
| Gain | discrete, one level per step |
| Cadence | `limits.regulate_every_s` (30 min) |
| Guards | dead band `band5`; frozen after 3 reversals in a 5h window; never stops running workers |

### L2 budget pace (`pace.go`, sensor only)

| | |
|---|---|
| Sensor | u7, h7, ratio (one 5h window as a share of 7d), need and have (full windows) |
| Setpoint | fill = need/have = 1 (the 7d allowance is used up at its reset) |
| Error | `need/have − 1`; > 0 = the allowance expires even with every window full |
| Actuator | today: speedrun on/off (hysteresis 0.90/0.75 in `plan/burn.go`). Planned: duty (which 5h windows run workers) and the `BP_*` constants |
| Cadence | each L1 step (the record is written then); its actuator should move at most once per 5h window (m ≥ 4 over L1) |

T-0211 found that the pace law cannot pace the week: the floor of one agent already spends it in ~19 h of steady
work. Duty, meaning when agents run, is the knob that works, and that is what the planned L2 actuator moves. The measured ratio feeds the
setpoint. Recalibrating the BP_* constants is a slow outer step, once per 7d window.

### L3 ranker (not built)

| | |
|---|---|
| Sensor | predicted score (V I C R in `scores.tsv`) vs. the actual cost (runs, run time, budget) and outcome (done / blocked / attempts) |
| Setpoint | predicted C and R match the measured ones |
| Error | per-dimension bias, e.g. mean(actual cost rank − predicted C) |
| Actuator | weights of V I C R in the priority, clamped to [0.5, 2] per weight |
| Cadence | once per 7d window; needs ≥ 20 finished tasks |

Today this loop is open: nobody compares the scores with what the tasks later cost.

### L4 meta (not built)

| | |
|---|---|
| Sensor | the L0–L3 records: reversals per window, overshoot past the setpoint, time to settle in band |
| Setpoint | ≤ 1 reversal per window, no overshoot into the hold limit |
| Error | oscillation and overshoot counts |
| Actuator | gains and dead bands of L1–L3 (e.g. `band5`), kept within the T-0224 bounds |
| Cadence | daily at most; every change is logged and has to be undone by hand |

## Plan

1. Contract and logging (this page, `loops.jsonl`, kill switch, `autopilot loops`): done.
2. L1 verified on several days of `loops.jsonl`: settle time, reversals, overshoot.
3. L2 actuator (duty) and the BP_* recalibration, then L3, then L0 logging, and last L4. Each one ships only after
   the loop below it has been verified on real records.
