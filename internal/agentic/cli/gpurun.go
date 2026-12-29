package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

// leaseEnv names the lease a command started by `gpu-gate run` works under.
const leaseEnv = "GPU_LEASE"

func gateRun(e *Env) *cobra.Command {
	var model, name string
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "run [flags] -- CMD [ARG…]",
		Short: "Wait for the gate and for the GPU, then run a command that has it to itself",
		Long: "Ollama holds one model: two programs with two models swap ~20 GB on every turn. `run` waits until\n" +
			"the gate is open and nobody else uses the GPU, holds the lease on it while CMD runs, and exits with\n" +
			"CMD's code. The local lane pauses meanwhile and WrAPI's GPU drivers wait or answer \"gpu quiet\".\n" +
			"With --model others may use the same model at the same time: needed when CMD itself asks for it\n" +
			"through WrAPI (`wrapi agent run --driver ollama-…`), whose server would otherwise wait for CMD;\n" +
			"M is then the api.model of that driver in its driver file, not its id.\n" +
			"The gate is checked only at the start: on close its watcher still unloads CMD's models.",
		Example: "  agentic gpu-gate run -- python3 ab.py run -o out.jsonl -m qwen3.8:27b\n" +
			"  agentic gpu-gate run --model qwen3.8:27b --timeout 1h -- ollama run qwen3.8:27b 'hi'",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := exec.LookPath(args[0])
			if err != nil {
				return ExitError{Code: 127, Err: fmt.Errorf("gpu-gate run: %w", err)}
			}
			if name == "" {
				name = commandName(args)
			}
			run := exec.Command(path, args[1:]...)
			run.Stdin, run.Stdout, run.Stderr = os.Stdin, os.Stdout, os.Stderr
			outer, err := outerLease(gpulease.List(gpulease.Dir()), os.Getenv(leaseEnv), model)
			if err != nil {
				return err
			}
			if !outer {
				l, err := waitGPU(cmd.Context(), e, model, name, timeout)
				if err != nil {
					return err
				}
				defer l.Release()
				run.Env = append(os.Environ(), leaseEnv+"="+l.ID)
			}
			return runPassing(run)
		},
	}
	c.Flags().SetInterspersed(false) // flags after CMD belong to it
	c.Flags().StringVarP(&model, "model", "m", "", "the one ollama model CMD uses; others may use it too (default: the whole GPU)")
	c.Flags().StringVar(&name, "name", "", "what others see as the holder (default: the command's name)")
	c.Flags().DurationVar(&timeout, "timeout", 0, "give up waiting after this long, exit 1 (0 = never)")
	return c
}

// commandName is a command for others to read: the program and the script it
// runs. The rest may hold secrets.
func commandName(args []string) string {
	s := filepath.Base(args[0])
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		if _, err := os.Stat(args[1]); err == nil {
			s += " " + filepath.Base(args[1])
		}
	}
	return s
}

// outerLease reports whether the command runs under a `gpu-gate run` whose
// lease covers model. One that does not would wait for itself.
func outerLease(all []gpulease.Entry, id, model string) (bool, error) {
	for _, l := range all {
		if id == "" || l.ID != id || !l.Holding {
			continue
		}
		if l.Model == "" || l.Fits(model) {
			return true, nil
		}
		return false, fmt.Errorf("gpu-gate run: inside a run that holds only %s; start that one without --model", l.Model)
	}
	return false, nil
}

// waitGPU waits for an open gate and a lease at once.
func waitGPU(ctx context.Context, e *Env, model, name string, timeout time.Duration) (*gpulease.Lease, error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	said := ""
	tell := func(s string) {
		if s != said {
			fmt.Fprintf(e.Err, "gpu-gate run: waiting: %s\n", s)
			said = s
		}
	}
	for {
		for g := gateNow(ctx); !g.Open; g = gateNow(ctx) {
			tell("the gate is closed (" + g.Reason + ")")
			select {
			case <-ctx.Done():
				return nil, ExitError{Code: 1, Err: errors.New("gpu-gate run: gave up, the gate is still closed")}
			case <-time.After(2 * time.Second):
			}
		}
		for _, l := range gpulease.List(gpulease.Dir()) {
			if !l.Fits(model) {
				tell(l.String())
				break
			}
		}
		l, err := gpulease.Acquire(ctx, gpulease.Dir(), gpulease.Entry{Model: model, Owner: name, Fixed: true})
		if err != nil {
			return nil, ExitError{Code: 1, Err: fmt.Errorf("gpu-gate run: %w", err)}
		}
		if gateNow(ctx).Open { // it may have closed during the wait
			return l, nil
		}
		l.Release()
	}
}

// runPassing runs cmd and takes over its exit code. The terminal sends Ctrl+C
// to both; a SIGTERM or SIGHUP for this process alone is handed on, so the
// lease lasts as long as the command.
func runPassing(cmd *exec.Cmd) error {
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	if err := cmd.Start(); err != nil {
		return ExitError{Code: 126, Err: fmt.Errorf("gpu-gate run: %w", err)}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-sig:
			if s != os.Interrupt {
				_ = cmd.Process.Signal(s)
			}
		case err := <-done:
			var x *exec.ExitError
			switch {
			case err == nil:
				return nil
			case !errors.As(err, &x):
				return err
			}
			if st, ok := x.Sys().(syscall.WaitStatus); ok && st.Signaled() {
				return ExitError{Code: 128 + int(st.Signal())}
			}
			return ExitError{Code: x.ExitCode()}
		}
	}
}
