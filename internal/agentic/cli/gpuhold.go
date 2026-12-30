package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

// exitBusy tells a parent "try later" (EX_TEMPFAIL) from any other failure.
const exitBusy = 75

func gateHold(e *Env) *cobra.Command {
	var model, name string
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "hold --model M",
		Short: "Hold the GPU for a model until stdin closes (for programs that cannot lock files)",
		Long: "For a program that talks to ollama but cannot take the lease itself: start this as a child with a\n" +
			"pipe on stdin. It prints `held` once the GPU is free for the model, then `overdue` when the model's\n" +
			"turn is over and another one waits, and gives the GPU back when stdin closes, so also when the\n" +
			"parent dies. Exit code 75: no lease within --timeout. Unlike `run` it does not look at the gate.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return holdGPU(ctx, os.Stdin, e.Out, gpulease.Entry{Model: model, Owner: name}, timeout)
		},
	}
	c.Flags().StringVarP(&model, "model", "m", "", "the ollama model to hold the GPU for; others may use it too")
	c.Flags().StringVar(&name, "name", "gpu-gate hold", "what others see as the holder")
	c.Flags().DurationVar(&timeout, "timeout", 0, "give up waiting after this long, exit 75 (0 = never)")
	_ = c.MarkFlagRequired("model")
	return c
}

// holdGPU holds the lease from the moment it is free until in or ctx ends.
func holdGPU(ctx context.Context, in io.Reader, out io.Writer, want gpulease.Entry, timeout time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, in)
		cancel()
	}()
	dir := gpulease.Dir()
	outer, err := outerLease(gpulease.List(dir), os.Getenv(leaseEnv), want.Model)
	if err != nil {
		return ExitError{Code: exitBusy, Err: err}
	}
	if outer {
		fmt.Fprintln(out, "held")
		<-ctx.Done()
		return nil
	}
	wait := ctx
	if timeout > 0 {
		var stop context.CancelFunc
		wait, stop = context.WithTimeout(ctx, timeout)
		defer stop()
	}
	l, err := gpulease.Acquire(wait, dir, want)
	var busy *gpulease.BusyError
	switch {
	case err != nil && ctx.Err() != nil:
		return nil // nobody waits for it any more
	case errors.As(err, &busy):
		return ExitError{Code: exitBusy, Err: fmt.Errorf("gpu-gate hold: %w", err)}
	case err != nil:
		return err
	}
	defer l.Release()
	fmt.Fprintln(out, "held")
	look := time.NewTicker(time.Second)
	defer look.Stop()
	for said := false; ; {
		select {
		case <-ctx.Done():
			return nil
		case <-look.C:
			if !said && l.Overdue() {
				fmt.Fprintln(out, "overdue")
				said = true
			}
		}
	}
}
