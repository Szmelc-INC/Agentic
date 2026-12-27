package cli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic-101/internal/autopilot"
)

// apRouter is `agentic autopilot router …`: the router lane (szmelc-router providers).
func apRouter(e *Env) *cobra.Command {
	usage := withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
		r := ap.Cfg.Router
		u, err := ap.Router.Usage(cmd.Context())
		if err != nil {
			return err
		}
		v, why := ap.RouterGuard(cmd.Context())
		row, _ := u.Row(r.Provider)
		if e.JSON {
			return e.PrintJSON(map[string]any{"enabled": r.Enabled, "url": r.URL, "model": r.Model, "provider": r.Provider,
				"guard": v, "why": why, "meter": row, "used": row.Used()})
		}
		return say(e, "router lane: enabled=%v url=%s model=%s meter=%s\nguard: %s %s\nmeter: status=%s today=%d req (%d err) last_1h=%d req used=%.0f%% (hold %.0f%%, kill %.0f%%, max_daily %d)",
			r.Enabled, r.URL, r.Model, cmp.Or(r.Provider, "total"), v, why,
			cmp.Or(row.Status, "-"), row.Today.Requests, row.Today.Errors, row.Hour.Requests, row.Used()*100, r.Hold*100, r.Kill*100, r.MaxDaily)
	})
	cmd := &cobra.Command{
		Use:   "router",
		Short: "The router lane: text tasks on non-Claude providers via szmelc-router",
		Long: "Queue tasks with a lane tag (router_lane.tags: via-router) run as one chat completion on\n" +
			"szmelc-router (router_lane.url, model router_lane.model: `auto` or a model it lists; the router\n" +
			"holds the keys). The answer goes to <out_dir>/<ID>/<epoch>.md and the task log; the task goes back\n" +
			"to Claude tagged `verify`. Never private tasks, never a push. Guards: the autopilot hold, `router\n" +
			"stop`, and the router's usage meter (status, max_daily, hold/kill fractions of known limits).\n" +
			"Without a subcommand it prints the meter and the guard (docs/agentic-autopilot.md, \"Router lane\").",
		Example: "  agentic autopilot router\n  agentic autopilot router run T-0042\n  agentic autopilot router stop",
		Args:    cobra.NoArgs,
		RunE:    usage,
	}
	var force bool
	run := &cobra.Command{Use: "run ID", Short: "Run one task on the router now (works with the lane off; checks the guard unless --force)", Args: cobra.ExactArgs(1),
		RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
			ctx := cmd.Context()
			if v, why := ap.RouterGuard(ctx); v != "ok" && !force {
				return fmt.Errorf("router lane guard: %s (%s)", v, why)
			}
			tasks, err := ap.Tasks.List(ctx)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(tasks, func(t autopilot.Task) bool { return t.ID == a[0] })
			if i < 0 {
				return fmt.Errorf("no task %s", a[0])
			}
			out, err := ap.RouterRun(ctx, tasks[i])
			if err != nil {
				return err
			}
			return say(e, "router lane: %s done → %s", a[0], out)
		})}
	run.Flags().BoolVar(&force, "force", false, "skip the guard (hold, stopped, meter)")
	cmd.AddCommand(
		&cobra.Command{Use: "usage", Short: "The usage meter and the guard verdict", Args: cobra.NoArgs, RunE: usage},
		run,
		&cobra.Command{Use: "stop", Short: "Stop starting runs", Args: cobra.NoArgs,
			RunE: withAutopilot(func(_ *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if err := ap.SetRouter(false); err != nil {
					return err
				}
				return say(e, "router lane: stopped")
			})},
		&cobra.Command{Use: "start", Short: "Start runs again", Args: cobra.NoArgs,
			RunE: withAutopilot(func(_ *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if err := ap.SetRouter(true); err != nil {
					return err
				}
				return say(e, "router lane: on")
			})},
	)
	return cmd
}
