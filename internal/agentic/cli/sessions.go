package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/agentsess"
)

func init() { Register(25, sessionsCmd) }

// sessionsCmd lists the sessions of every agent harness and resumes one.
func sessionsCmd(e *Env) *cobra.Command {
	var harnesses []string
	var limit int
	list := func(args []string) ([]agentsess.Session, error) {
		ss, err := agentsess.Discover(agentsess.Options{Harnesses: harnesses})
		if err != nil && e.Verbose {
			fmt.Fprintln(e.Err, e.St.Dim.Render("sessions: "+err.Error()))
		}
		q := strings.Join(args, " ")
		out := ss[:0]
		for _, s := range ss {
			if s.Match(q) {
				out = append(out, s)
			}
		}
		return out, nil
	}
	ls := func(_ *cobra.Command, args []string) error {
		ss, err := list(args)
		if err != nil {
			return err
		}
		if limit > 0 && len(ss) > limit {
			ss = ss[:limit]
		}
		if e.JSON {
			if ss == nil {
				ss = []agentsess.Session{}
			}
			return e.PrintJSON(ss)
		}
		if len(ss) == 0 {
			fmt.Fprintln(e.Out, e.St.Dim.Render("no sessions"))
			return nil
		}
		now := time.Now()
		rows := make([][]string, len(ss))
		for i, s := range ss {
			live := ""
			if s.Running(now) {
				live = "live"
			}
			rows[i] = []string{s.Label(), shortID(s.ID), age(now.Sub(s.Updated)), live, clip(s.Title, 60), clip(tildeHome(s.Cwd), 40)}
		}
		fmt.Fprint(e.Out, e.St.Table([]string{"HARNESS", "ID", "AGE", "", "TITLE", "CWD"}, rows, nil))
		return nil
	}
	cmd := &cobra.Command{
		Use:   "sessions [QUERY...]",
		Short: "Sessions of every agent harness (Claude, Codex, Gemini, zcode, WrAPI, local lane, centrala), newest first",
		Long: "Finds the sessions of every agent harness on this machine: Claude Code (~/.claude/projects),\n" +
			"Codex (~/.codex/sessions, archived_sessions), Gemini CLI (~/.gemini/tmp), zcode/GLM (~/.zcode/v2/sessions,\n" +
			"and with sqlite3 installed the CLI's ~/.zcode/cli/db), WrAPI agent runs\n" +
			"(~/.local/state/wrapi/agents; runs of the local lane are harness local), centrala workspaces and\n" +
			"autopilot workers (~/.centrala/ws, one row each instead of their Claude sessions). QUERY words must\n" +
			"all occur in harness, kind, id, title, cwd or status.\n\n" +
			"`open` resumes one in its own harness: a new tmux window inside tmux, else a new terminal window\n" +
			"(" + agentsess.EnvMode + "=auto|tmux|terminal|here; " + agentsess.EnvTerminal + "=\"kitty --directory {cwd} {argv}\").\n" +
			"A running WrAPI run opens its log instead; an archived Codex session is unarchived first; nothing running is ever stopped.",
		Example: "  agentic sessions\n" +
			"  agentic sessions --harness codex,gemini\n" +
			"  agentic sessions T-0324\n" +
			"  agentic sessions open 4b62b294\n" +
			"  agentic sessions open claude:4b62b294-… --mode here",
		Args: cobra.ArbitraryArgs,
		RunE: ls,
	}
	cmd.PersistentFlags().StringSliceVar(&harnesses, "harness", nil, "only these harnesses or kinds ("+strings.Join(agentsess.Names(), ",")+",centrala,autopilot)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "show at most N sessions (0: all)")
	lsCmd := &cobra.Command{Use: "ls [QUERY...]", Short: "List sessions (the default)", Args: cobra.ArbitraryArgs, RunE: ls}
	lsCmd.Flags().IntVarP(&limit, "limit", "n", 0, "show at most N sessions (0: all)")

	var mode string
	var dry bool
	open := &cobra.Command{
		Use:   "open REF",
		Short: "Resume a session in its harness (REF: id, id prefix or harness:id)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			ss, err := list(nil)
			if err != nil {
				return err
			}
			s, err := agentsess.Find(ss, args[0])
			if err != nil {
				return err
			}
			c, m, err := agentsess.Opener{Mode: mode}.Command(s)
			if err != nil {
				return err
			}
			if dry {
				if e.JSON {
					return e.PrintJSON(map[string]any{"session": s, "mode": m, "dir": c.Dir, "argv": c.Args})
				}
				fmt.Fprintf(e.Out, "cd %s && %s\n", shellWord(c.Dir), shellWords(c.Args))
				return nil
			}
			if m == agentsess.ModeHere {
				c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
				return c.Run()
			}
			if err := agentsess.Detach(c); err != nil {
				return err
			}
			fmt.Fprintln(e.Out, e.St.Accent.Render("opened ")+s.Key()+e.St.Dim.Render(" in a new "+m+" window"))
			return nil
		},
	}
	open.Flags().StringVar(&mode, "mode", "", "auto, tmux, terminal or here (default $"+agentsess.EnvMode+", else auto)")
	open.Flags().BoolVar(&dry, "dry-run", false, "print the command instead of running it")
	cmd.AddCommand(lsCmd, open)
	return cmd
}

// shellWords joins argv into a line that can be pasted into a shell.
func shellWords(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = shellWord(a)
	}
	return strings.Join(out, " ")
}

func shellWord(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\n'\"`$\\;&|<>()*?[]{}!#~") {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

func shortID(id string) string {
	if len(id) > 20 {
		return id[:20] + "…"
	}
	return id
}

func tildeHome(p string) string {
	if h, _ := os.UserHomeDir(); h != "" && strings.HasPrefix(p, h) {
		return "~" + p[len(h):]
	}
	return p
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
