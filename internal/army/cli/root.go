// Package cli wires the cobra command tree of `army`.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/muesli/termenv"
	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/army/config"
	"github.com/Szmelc-INC/Agentic/internal/army/quota"
	"github.com/Szmelc-INC/Agentic/internal/army/roster"
	"github.com/Szmelc-INC/Agentic/internal/army/ui"
)

// Version is set by -ldflags "-X .../cli.Version=...".
var Version = "dev"

// Exit codes scripts can rely on.
const (
	ExitOK     = 0
	ExitErr    = 1
	ExitUsage  = 2
	ExitNoRoom = 3 // take: no room now (stderr says until when)
	ExitTooBig = 4 // take: this request can never pass the bucket
)

// exitError carries an exit code through cobra.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

type env struct {
	cfgPath    string
	ledgerPath string
	rosterPath string
	noColor    bool
	cfg        config.Config
	st         ui.Styles
	r          roster.Roster
	loc        *time.Location
	now        func() time.Time
}

func (e *env) load() error {
	c, err := config.Load(e.cfgPath)
	if err != nil {
		return err
	}
	if e.ledgerPath != "" {
		c.Ledger = config.Expand(e.ledgerPath)
	}
	if e.rosterPath != "" {
		c.Roster = config.Expand(e.rosterPath)
	}
	if e.noColor || !ui.ColorWanted() {
		ui.DisableColor()
	}
	r, err := roster.LoadWith(c.Roster, config.DiscoveredPath())
	if err != nil {
		return err
	}
	e.cfg, e.st, e.r, e.loc = c, ui.New(c.Colors), r, c.Location()
	return nil
}

// view reads the ledger for display, with ATOMIC's refusals overlaid in memory.
func (e *env) view() (*quota.State, error) {
	st, warn, err := e.read()
	if warn != nil {
		fmt.Fprintln(os.Stderr, "army: warning:", warn)
	}
	return st, err
}

// quietView is view for a TUI: the import warning is returned next to the
// state instead of printed over the screen.
func (e *env) quietView() (*quota.State, error) {
	st, warn, err := e.read()
	if err == nil && warn != nil {
		err = fmt.Errorf("warning: %w", warn)
	}
	return st, err
}

func (e *env) read() (st *quota.State, warn, err error) {
	if st, err = quota.Read(e.cfg.Ledger); err != nil {
		return nil, nil, err
	}
	_, warn = st.AtomicImport(e.cfg.AtomicLedger, e.r, e.now(), e.loc)
	return st, warn, nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ExitCode lets the agentic root map an error to this CLI's exit code.
func (e *exitError) ExitCode() int { return e.code }

// Execute runs the CLI standalone (as `army`) and returns the process exit code.
func Execute() int { return run(os.Args[1:]) }

func run(args []string) int {
	root := NewRoot()
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			if ee.msg != "" {
				fmt.Fprintln(os.Stderr, "army:", ee.msg)
			}
			return ee.code
		}
		fmt.Fprintln(os.Stderr, "army:", err)
		if strings.Contains(err.Error(), "unknown command") || strings.Contains(err.Error(), "flag") || strings.Contains(err.Error(), "arg") {
			return ExitUsage
		}
		return ExitErr
	}
	return ExitOK
}

// NewRoot builds the command tree; `agentic army` mounts its subcommands.
// `quota` is the ledger view (`status` in the old standalone army; in agentic
// `army status` probes providers).
func NewRoot() *cobra.Command {
	e := &env{now: time.Now}
	root := &cobra.Command{
		Use:   "army",
		Short: "Size bulk AI jobs to the workers and keep one shared quota ledger",
		Long: "`army plan` measures a job and picks workers, pack size, number of requests and ETA.\n" +
			"`army take` asks the shared quota ledger before every quota'd call, so no job starts a\n" +
			"request without allowance and no refused call repeats.",
		Example: "  army plan ~/data/chats --lines --lang pl --levels 2\n" +
			"  key=$(army take gemini gemini-3.8-flash) && call_gemini \"$key\"\n" +
			"  army mark gemini/3 gemini-3.8-flash --retry-after 41s\n" +
			"  army quota gemini\n" +
			"  army tui",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRunE: func(c *cobra.Command, _ []string) error {
			if c.Name() == "completion" || c.Parent() != nil && c.Parent().Name() == "completion" {
				return nil
			}
			return e.load()
		},
	}
	pf := root.PersistentFlags()
	pf.StringVar(&e.cfgPath, "config", "", "config file (default "+config.Path()+")")
	pf.StringVar(&e.ledgerPath, "ledger", "", "quota ledger file (default from config; env ARMY_LEDGER)")
	pf.StringVar(&e.rosterPath, "roster", "", "roster overlay (default from config; env ARMY_ROSTER)")
	pf.BoolVar(&e.noColor, "no-color", false, "disable colors (also NO_COLOR)")

	root.AddCommand(rosterCmd(e), showCmd(e), quotaCmd(e), takeCmd(e), freeCmd(e), markCmd(e), resetCmd(e),
		planCmd(e), preflightCmd(e), eventsCmd(e), configCmd(e), tuiCmd(e))
	styleHelp(root)
	return root
}

// styleHelp colors cobra's help/usage output per command.
func styleHelp(root *cobra.Command) {
	paint := func(code string) func(string) string {
		return func(s string) string {
			if !ui.ColorWanted() || hasFlag("--no-color") || termenv.NewOutput(os.Stdout).Profile == termenv.Ascii {
				return s
			}
			return "\x1b[" + code + "m" + s + "\x1b[0m"
		}
	}
	cobra.AddTemplateFunc("hdr", paint("1;38;2;31;138;138"))
	cobra.AddTemplateFunc("cmd", paint("38;2;192;192;192"))
	cobra.AddTemplateFunc("dim", paint("38;2;108;108;108"))
	root.SetUsageTemplate(`{{hdr "Usage:"}}{{if .Runnable}}
  {{cmd .UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{cmd .CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

{{hdr "Aliases:"}}
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

{{hdr "Examples:"}}
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}

{{hdr "Commands:"}}{{range .Commands}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{cmd (rpad .Name .NamePadding)}} {{dim .Short}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

{{hdr "Flags:"}}
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

{{hdr "Global Flags:"}}
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

{{dim (printf "Use \"%s [command] --help\" for more information about a command." .CommandPath)}}{{end}}
`)
}

func hasFlag(name string) bool {
	for _, a := range os.Args[1:] {
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}

// Attach mounts the quota/plan commands on parent (`agentic army`): their
// persistent flags go on parent and the config/roster load runs before them
// only. pre runs first for every command under parent (the host's own setup,
// which a child PersistentPreRunE would otherwise shadow).
func Attach(parent *cobra.Command, pre func(*cobra.Command, []string)) {
	e := &env{now: time.Now}
	pf := parent.PersistentFlags()
	pf.StringVar(&e.cfgPath, "config", "", "army config file (default "+config.Path()+")")
	pf.StringVar(&e.ledgerPath, "ledger", "", "quota ledger file (default from config; env ARMY_LEDGER)")
	pf.StringVar(&e.rosterPath, "roster", "", "roster overlay (default from config; env ARMY_ROSTER)")
	cmds := []*cobra.Command{rosterCmd(e), showCmd(e), quotaCmd(e), takeCmd(e), freeCmd(e), markCmd(e), resetCmd(e),
		planCmd(e), preflightCmd(e), eventsCmd(e), configCmd(e), tuiCmd(e)}
	own := map[*cobra.Command]bool{}
	for _, c := range cmds {
		own[c] = true
	}
	parent.AddCommand(cmds...)
	parent.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		if pre != nil {
			pre(c, args)
		}
		top := c
		for top.Parent() != nil && top.Parent() != parent {
			top = top.Parent()
		}
		if !own[top] {
			return nil
		}
		if f := c.Flags().Lookup("no-color"); f != nil && f.Value.String() == "true" {
			e.noColor = true
		}
		return e.load()
	}
}
