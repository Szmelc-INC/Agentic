package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/army/scan"
)

// scanHost is replaced in tests.
var scanHost scan.Host

func armyScanCmd(e *Env) *cobra.Command {
	var yes, show, dry, all bool
	cmd := &cobra.Command{
		Use:   "scan [PATH...]",
		Short: "Deep discovery on whole disks: AI tools, harnesses, models, sessions, key names (asks first)",
		Long: "Walks every mounted local disk (or only PATH...) for AI tools, harness configs, models,\n" +
			"session stores and API keys (variable names and files, never values). It first lists the\n" +
			"disks with an estimated time and starts only after you type y (or with --yes).\n" +
			"Read-only, one thread with nice 19 and idle I/O; Ctrl-C stops it. A disk's results replace\n" +
			"the cached ones ($XDG_DATA_HOME/agentic/scan.json, mode 0600) once it was read completely.",
		Example: "  agentic army scan --dry-run\n  agentic army scan\n  agentic army scan ~/models --yes\n  agentic army scan --show --all",
		RunE: func(c *cobra.Command, args []string) error {
			cache, err := scan.Load(scan.CachePath())
			if show {
				if err != nil {
					return err
				}
				return printScan(e, cache, all)
			}
			plan, err := scanHost.MakePlan(args, cache)
			if err != nil {
				return err
			}
			if dry {
				if e.JSON {
					return e.PrintJSON(plan)
				}
				fmt.Fprint(e.Out, plan.Text(e.St))
				return nil
			}
			fmt.Fprint(e.Err, plan.Text(e.St))
			if !yes {
				if err := askScan(c.InOrStdin(), e.Err, plan); err != nil {
					return err
				}
			}
			ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := runScan(ctx, e, plan); err != nil {
				return err
			}
			if cache, err = scan.Load(scan.CachePath()); err != nil {
				return err
			}
			return printScan(e, cache, all)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&yes, "yes", "y", false, "start without asking (this is the consent)")
	f.BoolVar(&show, "show", false, "print the cached results, scan nothing")
	f.BoolVar(&dry, "dry-run", false, "print the disks and the estimate, scan nothing")
	f.BoolVar(&all, "all", false, "one row per path, no shortened lists")
	cmd.MarkFlagsMutuallyExclusive("show", "dry-run", "yes")
	return cmd
}

func printScan(e *Env, c scan.Cache, all bool) error {
	if e.JSON {
		return e.PrintJSON(c)
	}
	fmt.Fprint(e.Out, c.Text(e.St, all, nil))
	return nil
}

// askScan wants a typed y from a terminal; a pipe is no consent.
func askScan(in io.Reader, out io.Writer, plan scan.Plan) error {
	if f, ok := in.(*os.File); !ok || !isTTY(f) {
		return errors.New("a scan needs consent: run it in a terminal, or pass --yes")
	}
	fmt.Fprintf(out, "\nScan these %d paths now? Expected: %s. [y/N] ", len(plan.Roots), plan.ETAText())
	line, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		return errors.New("not started")
	}
	return nil
}

// runScan scans with a progress line on a terminal.
func runScan(ctx context.Context, e *Env, plan scan.Plan) error {
	var p scan.Progress
	path := scan.CachePath()
	errc := make(chan error, 1)
	go func() {
		errc <- scan.Run(ctx, plan, &p, func(r scan.RootResult) error { return scan.Save(path, r) })
	}()
	f, ok := e.Err.(*os.File)
	tty := ok && isTTY(f)
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case err := <-errc:
			if tty {
				fmt.Fprint(e.Err, "\r\x1b[K")
			}
			if errors.Is(err, context.Canceled) {
				return fmt.Errorf("stopped: %d of %d paths done, the rest keeps its older results", p.Root.Load(), len(plan.Roots))
			}
			return err
		case <-t.C:
			if tty {
				i := min(int(p.Root.Load()), len(plan.Roots)-1)
				fmt.Fprintf(e.Err, "\r\x1b[K%d/%d %s: %d entries, %d found", i+1, len(plan.Roots), scan.Clean(plan.Roots[i].Path), p.Entries.Load(), p.Found.Load())
			}
		}
	}
}
