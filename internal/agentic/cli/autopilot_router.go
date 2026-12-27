package cli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/autopilot"
)

// apRouter is `agentic autopilot router …`: the router lane (szmelc-router providers).
func apRouter(e *Env) *cobra.Command {
	var lane string
	pick := func(ap *autopilot.Engine) (autopilot.Router, error) { return ap.Cfg.RouterLane(lane) }
	usage := withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
		r, err := pick(ap)
		if err != nil {
			return err
		}
		u, err := ap.RouterMeter(cmd.Context(), r)
		if err != nil {
			return err
		}
		v, why := ap.RouterGuard(cmd.Context(), r)
		row, _ := u.Row(r.Provider)
		if e.JSON {
			return e.PrintJSON(map[string]any{"lane": r.ID(), "enabled": r.Enabled, "url": r.URL, "model": r.Model, "provider": r.Provider,
				"tags": r.Tags, "guard": v, "why": why, "meter": row, "used": row.Used()})
		}
		return say(e, "%s lane: enabled=%v url=%s model=%s meter=%s tags=%v\nguard: %s %s\nmeter: status=%s today=%d req (%d err) last_1h=%d req used=%.0f%% (hold %.0f%%, kill %.0f%%, max_daily %d)",
			r.ID(), r.Enabled, r.URL, r.Model, cmp.Or(r.Provider, "total"), r.Tags, v, why,
			cmp.Or(row.Status, "-"), row.Today.Requests, row.Today.Errors, row.Hour.Requests, row.Used()*100, r.Hold*100, r.Kill*100, r.MaxDaily)
	})
	lanes := withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
		var rows []map[string]any
		for _, r := range ap.Cfg.Routers() {
			v, why := "off", ""
			if r.Enabled {
				v, why = ap.RouterGuard(cmd.Context(), r)
			}
			rows = append(rows, map[string]any{"lane": r.ID(), "enabled": r.Enabled, "provider": cmp.Or(r.Provider, "total"),
				"model": r.Model, "tags": r.Tags, "guard": v, "why": why})
			if !e.JSON {
				if err := say(e, "%-16s %-5v provider=%-10s model=%-10s tags=%v guard=%s %s", r.ID(), r.Enabled,
					cmp.Or(r.Provider, "total"), r.Model, r.Tags, v, why); err != nil {
					return err
				}
			}
		}
		if e.JSON {
			return e.PrintJSON(rows)
		}
		return nil
	})
	cmd := &cobra.Command{
		Use:   "router",
		Short: "The router lanes: text tasks on non-Claude providers via szmelc-router",
		Long: "Queue tasks with a lane tag (router_lane.tags: via-router) run as one chat completion on\n" +
			"szmelc-router (router_lane.url, model router_lane.model: `auto` or a model it lists; the router\n" +
			"holds the keys). The answer goes to <out_dir>/<ID>/<epoch>.md and the task log; the task goes back\n" +
			"to Claude tagged `verify`. Never private tasks, never a push. Guards: the autopilot hold, `router\n" +
			"stop`, and the router's usage meter (status, max_daily, hold/kill fractions of known limits).\n" +
			"provider_lanes add lanes pinned to one router provider (GLM = zai, Gemini = google, …), each with its own\n" +
			"tags (default autopilot-<name>), meter row and guard; pick one with --lane NAME. A lane of kind `zcode` is\n" +
			"an agent run (GLM, sandboxed, task needs a `repo:` line) that ends in a draft PR.\n" +
			"Without a subcommand it prints the meter and the guard (docs/agentic-autopilot.md, \"Router lane\").",
		Example: "  agentic autopilot router\n  agentic autopilot router lanes\n  agentic autopilot router --lane glm run T-0042\n  agentic autopilot router stop",
		Args:    cobra.NoArgs,
		RunE:    usage,
	}
	var force bool
	run := &cobra.Command{Use: "run ID", Short: "Run one task on the router now (works with the lane off; checks the guard unless --force)", Args: cobra.ExactArgs(1),
		RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
			ctx := cmd.Context()
			r, err := pick(ap)
			if err != nil {
				return err
			}
			if v, why := ap.RouterGuard(ctx, r); v != "ok" && !force {
				return fmt.Errorf("%s lane guard: %s (%s)", r.ID(), v, why)
			}
			tasks, err := ap.Tasks.List(ctx)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(tasks, func(t autopilot.Task) bool { return t.ID == a[0] })
			if i < 0 {
				return fmt.Errorf("no task %s", a[0])
			}
			out, err := ap.RouterRunNow(ctx, r, tasks[i])
			if err != nil {
				return err
			}
			return say(e, "%s lane: %s done → %s", r.ID(), a[0], out)
		})}
	run.Flags().BoolVar(&force, "force", false, "skip the guard (hold, stopped, meter)")
	cmd.PersistentFlags().StringVar(&lane, "lane", "", "router-kind lane: a provider_lanes name (default router_lane)")
	onoff := func(on bool) func(*cobra.Command, *autopilot.Engine, []string) error {
		return func(_ *cobra.Command, ap *autopilot.Engine, _ []string) error {
			r, err := pick(ap)
			if err != nil {
				return err
			}
			if err := ap.SetRouter(r, on); err != nil {
				return err
			}
			if on {
				return say(e, "%s lane: on", r.ID())
			}
			return say(e, "%s lane: stopped", r.ID())
		}
	}
	cmd.AddCommand(
		&cobra.Command{Use: "usage", Short: "The usage meter and the guard verdict", Args: cobra.NoArgs, RunE: usage},
		&cobra.Command{Use: "lanes", Short: "Every router-kind lane with its guard verdict", Args: cobra.NoArgs, RunE: lanes},
		run,
		&cobra.Command{Use: "tick", Short: "One pass of the chat lanes, or of the zcode lane --lane NAME (the tick starts it in its own unit)", Args: cobra.NoArgs,
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if lane == "" {
					return ap.RouterTick(cmd.Context())
				}
				r, err := pick(ap)
				if err != nil {
					return err
				}
				return ap.AgentTick(cmd.Context(), r)
			})},
		&cobra.Command{Use: "stop", Short: "Stop starting runs", Args: cobra.NoArgs, RunE: withAutopilot(onoff(false))},
		&cobra.Command{Use: "start", Short: "Start runs again", Args: cobra.NoArgs, RunE: withAutopilot(onoff(true))},
	)
	return cmd
}
