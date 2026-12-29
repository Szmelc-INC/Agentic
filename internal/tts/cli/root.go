// Package cli is the `tts` command tree.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
	"github.com/Szmelc-INC/Agentic/internal/tts"
)

// Version is set by -ldflags "-X .../tts/cli.Version=...".
var Version = "dev"

// Env is shared by all commands.
type Env struct {
	JSON    bool
	NoColor bool
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	St      ui.Styles
	Cfg     tts.Config
}

// PrintJSON writes v indented to Out.
func (e *Env) PrintJSON(v any) error {
	enc := json.NewEncoder(e.Out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// NewRoot builds the command tree.
func NewRoot(in io.Reader, out, errw io.Writer) *cobra.Command {
	e := &Env{In: in, Out: out, Err: errw, Cfg: tts.DefaultConfig()}
	root := &cobra.Command{
		Use:   "tts",
		Short: "Local text to speech, Polish and English: CLI, TUI and an OpenAI-compatible server",
		Long: "tts speaks with models that run on this machine. `tts say` talks to a small local server, which it\n" +
			"starts when none runs; other programs use the same server through POST /v1/audio/speech.\n" +
			"Without a command it opens the TUI. First run: `tts setup`.",
		Example:       "  tts setup\n  tts say \"Cześć, co dzisiaj robimy?\"\n  git log -1 --format=%s | tts say\n  tts say -o hello.mp3 -v M1 \"Hello there\"",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if e.NoColor || !ui.ColorWanted() {
				ui.DisableColor()
			}
			e.St = ui.New(bconfig.Default().Colors)
			cfg, err := tts.LoadConfig(tts.ConfigPath())
			if p := cmd.Parent(); p != nil && p.Name() == "config" || cmd.Name() == "completion" {
				err = nil // must work with a broken file
			}
			e.Cfg = cfg
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f, ok := e.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
				return runTUI(cmd.Context(), e)
			}
			return cmd.Help()
		},
	}
	root.SetIn(in)
	root.SetOut(out)
	root.SetErr(errw)
	pf := root.PersistentFlags()
	pf.BoolVar(&e.JSON, "json", false, "print JSON instead of text")
	pf.BoolVar(&e.NoColor, "no-color", false, "disable colors (also NO_COLOR)")
	for _, f := range []func(*Env) *cobra.Command{sayCmd, serveCmd, stopCmd, enginesCmd, setupCmd, configCmd, tuiCmd} {
		root.AddCommand(f(e))
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(completionCmd(root))
	ui.StyleHelp(root)
	return root
}

func completionCmd(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use: "completion zsh|bash|fish", Short: "Shell completion script",
		Args: cobra.ExactArgs(1), ValidArgs: []string{"zsh", "bash", "fish"},
		RunE: func(cmd *cobra.Command, args []string) error {
			switch out := cmd.OutOrStdout(); args[0] {
			case "zsh":
				return root.GenZshCompletion(out)
			case "bash":
				return root.GenBashCompletionV2(out, true)
			case "fish":
				return root.GenFishCompletion(out, true)
			}
			return fmt.Errorf("unsupported shell %q (zsh, bash, fish)", args[0])
		},
	}
}

// Execute runs the CLI and returns the exit code.
func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := NewRoot(os.Stdin, os.Stdout, os.Stderr).ExecuteContext(ctx)
	switch {
	case err == nil:
		return 0
	case ctx.Err() != nil:
		return 130
	case errors.As(err, new(tts.ErrBlocked)):
		fmt.Fprintln(os.Stderr, "tts:", err)
		return 3
	}
	fmt.Fprintln(os.Stderr, "tts:", err)
	return 1
}
