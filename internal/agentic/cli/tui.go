package cli

import (
	"os"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Szmelc-INC/Agentic/internal/agentic/tui"
)

func init() {
	Register(100, tuiCmd)
	// Bare `agentic` opens the TUI on a terminal, else prints status.
	DefaultCmd = func(e *Env, cmd *cobra.Command) error {
		if isTTY(os.Stdin) && isTTY(os.Stdout) && !e.JSON {
			return runTUI(e, 30*time.Second, "")
		}
		return runStatus(e, statusOpts{sessions: 5})
	}
}

func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func tuiCmd(e *Env) *cobra.Command {
	var (
		refresh time.Duration
		tab     string
	)
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Full-screen dashboard: status, sessions, profiles, backups, ARMY, centrala, autopilot, tasks",
		Long: "Opens a navigable terminal UI over the same data as `agentic status`.\n" +
			"Keys: tab/shift+tab or 1-9 switch tabs, / filters, : opens the command palette,\n" +
			"r refreshes, ? or F1 shows help, q quits. Bare `agentic` on a terminal opens it too.\n" +
			"F-key sections (from any tab; again or esc returns): F12 (or F2) autopilots: tab 1 all of them,\n" +
			"then one tab per lane (Claude, WrAPI, local, router lanes) with its workers, queue and switches;\n" +
			"F3 permissions (centrala perm, u = undo), F4 discovery (harnesses, wrapi drivers, providers, models).",
		Example: "  agentic tui\n  agentic tui --refresh 10s --root ~/code/x",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runTUI(e, refresh, tab)
		},
	}
	cmd.Flags().DurationVar(&refresh, "refresh", 30*time.Second, "auto refresh interval (0 = off)")
	cmd.Flags().StringVar(&tab, "tab", "", "open on this tab, e.g. autopilot")
	_ = cmd.RegisterFlagCompletionFunc("tab", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return tui.Titles(), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func runTUI(e *Env, refresh time.Duration, tab string) error {
	return tui.Run(tui.Options{
		Root:    e.ProjectRoot(),
		Refresh: refresh,
		Tab:     tab,
		St:      e.St,
		NoColor: e.NoColor || os.Getenv("NO_COLOR") != "",
	})
}
