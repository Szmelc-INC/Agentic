package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Szmelc-INC/Agentic/internal/autopilot"
)

// viewPanels are the panels `autopilot view` prints (ex szmelc-autopilot view/loop).
var viewPanels = []string{"budget", "workers", "queue", "log", "all"}

// apTUI opens the dashboard on the Autopilot tab; `control` is its alias (the
// tab has the pause/tick/mode/cap/kill keys the old control pane had).
func apTUI(e *Env) *cobra.Command {
	var refresh time.Duration
	cmd := &cobra.Command{
		Use:     "tui",
		Aliases: []string{"control", "dashboard"},
		Short:   "Full-screen dashboard on the Autopilot tab (p pause, t tick, m mode, +/- cap, x kill)",
		Long: "Opens `agentic tui` on the Autopilot tab: budget gauges, workers, queue and log, with\n" +
			"keys p pause/resume, t tick now, m next mode, +/- worker cap, j/k pick a worker, x stop it.\n" +
			"F12 opens the per-lane Autopilots section. For a single panel in a pane use `view`.",
		Example: "  agentic autopilot tui\n  agentic autopilot tui --refresh 10s",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runTUI(e, refresh, "autopilot")
		},
	}
	cmd.Flags().DurationVar(&refresh, "refresh", 10*time.Second, "auto refresh interval (0 = off)")
	return cmd
}

// apView prints one panel once, or redraws it every --watch interval (a pane
// of a terminal multiplexer). `loop PANEL SECONDS` is the old spelling.
func apView(e *Env) *cobra.Command {
	var watch time.Duration
	cmd := &cobra.Command{
		Use:       "view [budget|workers|queue|log|all]",
		Short:     "Print one dashboard panel (budget, workers, queue, log); --watch redraws it",
		Long:      "Prints one panel of the status (default budget). --watch 10s redraws it in place,\nclipped to the terminal, until interrupted: for a tmux or ultui pane. --json prints the view.",
		Example:   "  agentic autopilot view workers\n  agentic autopilot view queue --watch 30s",
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: viewPanels,
		RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
			panel := "budget"
			if len(a) == 1 {
				panel = a[0]
			}
			return viewPanel(e, cmd, ap, panel, watch)
		}),
	}
	cmd.Flags().DurationVar(&watch, "watch", 0, "redraw every interval until interrupted (0 = print once)")
	return cmd
}

// apLoop is the old `loop PANEL SECONDS` spelling of `view PANEL --watch`.
func apLoop(e *Env) *cobra.Command {
	return &cobra.Command{
		Use:    "loop [PANEL] [SECONDS]",
		Short:  "Same as view PANEL --watch SECONDS (default budget, 10)",
		Hidden: true,
		Args:   cobra.MaximumNArgs(2),
		RunE: withAutopilot(func(cmd *cobra.Command, ap *autopilot.Engine, a []string) error {
			panel, secs := "budget", 10
			if len(a) > 0 {
				panel = a[0]
			}
			if len(a) > 1 {
				n, err := strconv.Atoi(a[1])
				if err != nil || n < 1 {
					return fmt.Errorf("loop: SECONDS must be a positive number")
				}
				secs = n
			}
			return viewPanel(e, cmd, ap, panel, time.Duration(secs)*time.Second)
		}),
	}
}

func viewPanel(e *Env, cmd *cobra.Command, ap *autopilot.Engine, panel string, watch time.Duration) error {
	known := false
	for _, p := range viewPanels {
		known = known || p == panel
	}
	if !known {
		return fmt.Errorf("view: panel is one of %s", strings.Join(viewPanels, ", "))
	}
	if watch <= 0 {
		return printPanel(e, cmd.Context(), ap, panel, 0, 0)
	}
	if e.JSON {
		return fmt.Errorf("view: --watch does not combine with --json")
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, _ = io.WriteString(e.Out, "\x1b[?25l\x1b[?7l")
	defer func() { _, _ = io.WriteString(e.Out, "\x1b[?25h\x1b[?7h\n") }()
	t := time.NewTicker(watch)
	defer t.Stop()
	for {
		cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
		if err != nil || rows <= 0 {
			cols, rows = 120, 40
		}
		_, _ = io.WriteString(e.Out, "\x1b[H\x1b[2J")
		if err := printPanel(e, ctx, ap, panel, cols, rows); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// printPanel writes a panel; cols/rows > 0 clip it to that size.
func printPanel(e *Env, ctx context.Context, ap *autopilot.Engine, panel string, cols, rows int) error {
	logLines := 5
	if panel == "log" {
		logLines = 40
		if rows > 0 {
			logLines = rows
		}
	}
	v := ap.Look(ctx, logLines)
	if e.JSON {
		return e.PrintJSON(v)
	}
	s := e.St
	var b strings.Builder
	switch panel {
	case "all":
		b.WriteString(autopilot.Render(s, ap.Cfg, v, 15))
	case "budget":
		b.WriteString(autopilot.RenderBudget(s, ap.Cfg, v))
	case "workers":
		if len(v.Workers) == 0 {
			b.WriteString(s.Dim.Render("  none running") + "\n")
		}
		for i, w := range v.Workers {
			fmt.Fprintf(&b, "%s %s\n", s.Dim.Render(strconv.Itoa(i+1)), autopilot.RenderWorker(s, w))
		}
	case "queue":
		if len(v.Queue) == 0 {
			b.WriteString(s.Dim.Render("  empty: the curator fills it on the next tick with a free slot") + "\n")
		}
		for _, q := range v.Queue {
			b.WriteString("  " + autopilot.RenderQueued(s, q) + "\n")
		}
	case "log":
		for _, l := range v.Log {
			b.WriteString(autopilot.RenderLog(s, l) + "\n")
		}
	}
	out := b.String()
	if cols > 0 && rows > 0 {
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(lines) > rows {
			lines = lines[:rows]
		}
		for i, l := range lines {
			lines[i] = ansi.Truncate(l, cols-1, "")
		}
		out = strings.Join(lines, "\n")
	}
	_, err := io.WriteString(e.Out, out)
	return err
}
