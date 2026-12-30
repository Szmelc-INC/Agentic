package cli

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/autopilot"
	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

func init() { Register(76, gpuGateCmd) }

func gateNow(ctx context.Context) gpugate.State {
	return gpugate.Current(ctx, gpugate.StatePath(), gpugate.StateDir(), gpugate.DefaultProbe(), time.Now())
}

func gpuGateCmd(e *Env) *cobra.Command {
	var quiet bool
	status := func(cmd *cobra.Command, _ []string) error {
		g := gateNow(cmd.Context())
		if quiet {
			if g.Open {
				return nil
			}
			return ExitError{Code: 1}
		}
		if e.JSON {
			return e.PrintJSON(struct {
				gpugate.State
				Leases []gpulease.Entry `json:"leases,omitempty"`
			}{g, gpulease.List(gpulease.Dir())})
		}
		if err := say(e, "GPU gate: %s", autopilot.RenderGate(e.St, g)); err != nil {
			return err
		}
		for _, l := range gpulease.List(gpulease.Dir()) {
			if err := say(e, "  %s", l); err != nil {
				return err
			}
		}
		return nil
	}
	cmd := &cobra.Command{
		Use:     "gpu-gate",
		Aliases: []string{"gate"},
		Short:   "GPU quiet gate: local models run only while no game runs and notifications are on",
		Long: "The gate is closed while a Steam game runs (a process with `SteamLaunch AppId=N` in its command\n" +
			"line or SteamAppId=N in its environment, N > 0; the Steam client alone is fine), while dunst\n" +
			"notifications are paused (waybar's do-not-disturb button = `hyperspace notify toggle`), or while\n" +
			"the override is off. `watch` (the user unit agentic-gpu-gate.service) checks every 2 s and writes\n" +
			"$XDG_RUNTIME_DIR/gpu-gate.json {open, reason, since}. On close it pauses the autopilot's local\n" +
			"lane, takes ollama out of szmelc-router (live server only) and stops every loaded ollama model\n" +
			"(again on every check while closed); on open it puts ollama back (if the gate took it out) and\n" +
			"resumes the lane. Readers detect the gate themselves when the file is older than 10 s.\n" +
			"Programs that use a model take turns with a lease on the GPU: `run` holds one for a command.\n" +
			"Without a subcommand it prints the status and the leases (docs/agentic-autopilot.md, \"GPU gate\").",
		Example: "  agentic gpu-gate\n  agentic gpu-gate status -q && ollama run qwen3.8:27b\n  agentic gpu-gate wait --timeout 1h\n" +
			"  agentic gpu-gate run -- python3 benchmark.py\n" +
			"  agentic gpu-gate override off   # quiet until `override auto`",
		Args: cobra.NoArgs,
		RunE: status,
	}
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing; exit 0 when open, 1 when closed")
	st := &cobra.Command{Use: "status", Short: "Open or closed, and why; who uses the GPU", Args: cobra.NoArgs, RunE: status}
	st.Flags().BoolVarP(&quiet, "quiet", "q", false, "print nothing; exit 0 when open, 1 when closed")
	cmd.AddCommand(st, gateWait(e), gateRun(e), gateHold(e), gateWatch(e), gateOverride(e))
	return cmd
}

func gateWait(e *Env) *cobra.Command {
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "wait",
		Short: "Block until the gate is open (exit 1 on --timeout)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			for {
				if g := gateNow(ctx); g.Open {
					return say(e, "GPU gate: open")
				}
				select {
				case <-ctx.Done():
					return ExitError{Code: 1, Err: fmt.Errorf("gpu-gate: still closed after %s", timeout)}
				case <-time.After(2 * time.Second):
				}
			}
		},
	}
	c.Flags().DurationVar(&timeout, "timeout", 0, "give up after this long (0 = never)")
	return c
}

func gateWatch(e *Env) *cobra.Command {
	var every, reopen time.Duration
	var noEffects bool
	c := &cobra.Command{
		Use:   "watch",
		Short: "Check every 2 s, write the state file, apply the effects (the user unit runs this)",
		Long: "Closes at once, opens only after --reopen of steady open readings (a game relaunch does not\n" +
			"flap it). --no-effects only writes the state file (no lane, router or ollama changes).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			lg := log.New(e.Err, "", log.LstdFlags)
			act := gpugate.DefaultActions(gpugate.StateDir())
			act.Log = lg.Printf
			if noEffects {
				act = gpugate.Actions{Log: lg.Printf}
			} else {
				act.Hook = func(ctx context.Context, _ gpugate.State) error {
					ap, err := openAutopilot()
					if err != nil {
						return err
					}
					return ap.LocalSync(ctx)
				}
			}
			w := &gpugate.Watcher{Path: gpugate.StatePath(), Dir: gpugate.StateDir(), Probe: gpugate.DefaultProbe(),
				Reopen: reopen, Act: act, Now: time.Now}
			lg.Printf("gpu-gate: watching every %s, state %s", every, w.Path)
			return w.Watch(ctx, every)
		},
	}
	c.Flags().DurationVar(&every, "every", 2*time.Second, "check interval")
	c.Flags().DurationVar(&reopen, "reopen", 20*time.Second, "steady open time before the gate opens again")
	c.Flags().BoolVar(&noEffects, "no-effects", false, "only write the state file")
	return c
}

func gateOverride(e *Env) *cobra.Command {
	return &cobra.Command{
		Use:       "override on|off|auto",
		Short:     "Force the gate open (on) or closed (off), or back to detection (auto); survives reboots",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"on", "off", "auto"},
		RunE: func(_ *cobra.Command, a []string) error {
			if err := gpugate.SetOverride(gpugate.StateDir(), a[0]); err != nil {
				return err
			}
			return say(e, "GPU gate override: %s (the watcher applies it within 2 s)", a[0])
		},
	}
}
