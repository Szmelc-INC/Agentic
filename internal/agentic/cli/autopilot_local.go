package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/autopilot"
)

// apLocal is `agentic autopilot local …`: the local lane.
func apLocal(e *Env) *cobra.Command {
	status := withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
		v, err := ap.LocalStatus(cmd.Context())
		if v == nil {
			return err
		}
		if e.JSON {
			return e.PrintJSON(v)
		}
		if _, werr := io.WriteString(e.Out, strings.TrimPrefix(autopilot.RenderLocal(e.St, *v, 15), "\n")); werr != nil {
			return werr
		}
		return err
	})
	cmd := &cobra.Command{
		Use:   "local",
		Short: "The local lane: tasks on a local model while the GPU gate is open",
		Long: "Queue tasks with a lane tag (local_lane.tags: via-local, local; they beat the WrAPI lane's)\n" +
			"run as `wrapi agent` runs on one local driver (local_lane.driver, serving local_lane.model) in a\n" +
			"fresh directory or worktree, one at a time, outside the Claude budget, whenever the GPU gate\n" +
			"(`agentic gpu-gate`) is open. Gate closed: no new runs, running ones pause and resume when it\n" +
			"opens. Private tasks are allowed and get no helpers. A finished run goes back to the Claude lane\n" +
			"tagged `verify`; after 2 failed runs Claude takes the task. Every run dir has an append-only\n" +
			"progress.md. Without a subcommand it prints the lane status (docs/agentic-autopilot.md, \"Local lane\").",
		Example: "  agentic autopilot local\n  agentic autopilot local sync\n  agentic autopilot local adopt T-0290 agent-1226-2338-4a18 ~/.local/share/local-lane/out/T-0290/1798324730\n  agentic autopilot local clean T-0042",
		Args:    cobra.NoArgs,
		RunE:    status,
	}
	cmd.AddCommand(
		&cobra.Command{Use: "status", Short: "Gate, lane runs and queue", Args: cobra.NoArgs, RunE: status},
		&cobra.Command{Use: "sync", Short: "Pause or resume the lane's runs to match the gate now (the gate's watcher does this)", Args: cobra.NoArgs,
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if err := ap.LocalSync(cmd.Context()); err != nil {
					return err
				}
				return say(e, "local lane: synced with the gate (%s)", autopilot.RenderGate(e.St, ap.GateState(cmd.Context())))
			})},
		&cobra.Command{Use: "stop", Short: "Stop starting runs (running ones go on, the gate still pauses them)", Args: cobra.NoArgs,
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if err := ap.LocalToggle(cmd.Context(), false); err != nil {
					return err
				}
				return say(e, "local lane: stopped")
			})},
		&cobra.Command{Use: "start", Short: "Start runs again: clears the fast-failure and resume/stall counters, re-syncs with the gate, kicks a tick", Args: cobra.NoArgs,
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, _ []string) error {
				if err := ap.LocalToggle(cmd.Context(), true); err != nil {
					return err
				}
				return say(e, "local lane: on")
			})},
		&cobra.Command{Use: "max [N]", Short: "Show or set the lane cap", Args: cobra.MaximumNArgs(1),
			RunE: withAutopilot(func(_ *cobra.Command, ap *autopilot.Engine, a []string) error {
				if len(a) == 1 {
					n, err := strconv.Atoi(a[0])
					if err != nil {
						return fmt.Errorf("max: %q is not a number", a[0])
					}
					if err := ap.SetLocalMax(n); err != nil {
						return err
					}
				}
				return say(e, "local lane cap: %d", ap.LocalMax())
			})},
		&cobra.Command{Use: "adopt ID RUN [DIR]", Short: "Take over a running `wrapi agent` run started elsewhere (e.g. the interim runner)", Args: cobra.RangeArgs(2, 3),
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
				dir := ""
				if len(a) == 3 {
					dir = a[2]
				}
				if err := ap.LocalAdopt(cmd.Context(), a[0], a[1], dir); err != nil {
					return err
				}
				return say(e, "local lane: %s now follows run %s", a[0], a[1])
			})},
		&cobra.Command{Use: "clean ID", Short: "Remove the dirs of a task's ended local runs (after the review; branches stay)", Args: cobra.ExactArgs(1),
			RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
				gone, err := ap.LocalClean(cmd.Context(), a[0])
				for _, d := range gone {
					if werr := say(e, "removed %s", d); werr != nil {
						return werr
					}
				}
				return err
			})},
		&cobra.Command{Use: "onboard", Short: "Print the effective onboarding brief (path + text)", Args: cobra.NoArgs,
			RunE: withAutopilot(func(_ *cobra.Command, ap *autopilot.Engine, _ []string) error {
				path := ap.Cfg.Local.Onboard
				if path == "" {
					return say(e, "onboarding off")
				}
				b, err := os.ReadFile(path)
				if err != nil {
					return say(e, "no onboarding (%s missing)", path)
				}
				if werr := say(e, "%s", path); werr != nil {
					return werr
				}
				if _, werr := io.WriteString(e.Out, strings.TrimSpace(string(b))+"\n"); werr != nil {
					return werr
				}
				return nil
			})},
	)
	return cmd
}
