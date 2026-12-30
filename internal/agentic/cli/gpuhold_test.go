package cli

import (
	"bufio"
	"context"
	"io"
	"testing"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/gpulease"
)

func TestGateHold(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv(leaseEnv, "")
	slice := gpulease.Slice
	gpulease.Slice = 100 * time.Millisecond
	defer func() { gpulease.Slice = slice }()

	in, closeIn := io.Pipe()
	out, outw := io.Pipe()
	ended := make(chan error, 1)
	go func() {
		ended <- holdGPU(t.Context(), in, outw, gpulease.Entry{Model: "a", Owner: "test"}, time.Minute)
	}()
	lines := bufio.NewScanner(out)
	if !lines.Scan() || lines.Text() != "held" {
		t.Fatalf("got %q, want held", lines.Text())
	}

	// Another model does not get the GPU, and gives up with its own code.
	never, stop := io.Pipe()
	defer stop.Close()
	err := holdGPU(t.Context(), never, io.Discard, gpulease.Entry{Model: "b"}, 50*time.Millisecond)
	if got := ExitCode(err, io.Discard); got != exitBusy {
		t.Errorf("GPU taken: exit %d (%v), want %d", got, err, exitBusy)
	}

	// While one waits, the holder hears that its turn is over; it lets go when its stdin closes.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	next := make(chan error, 1)
	go func() {
		l, err := gpulease.Acquire(ctx, gpulease.Dir(), gpulease.Entry{Model: "b", Owner: "next"})
		l.Release()
		next <- err
	}()
	if !lines.Scan() || lines.Text() != "overdue" {
		t.Fatalf("got %q, want overdue", lines.Text())
	}
	closeIn.Close()
	if err := <-ended; err != nil {
		t.Errorf("hold: %v", err)
	}
	if err := <-next; err != nil {
		t.Errorf("the one that waited: %v", err)
	}
}

// Inside `gpu-gate run` its lease counts: to wait for it would never end.
func TestGateHoldInsideRun(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	l, err := gpulease.Acquire(t.Context(), gpulease.Dir(), gpulease.Entry{Owner: "run"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	t.Setenv(leaseEnv, l.ID)
	in, closeIn := io.Pipe()
	closeIn.Close()
	if err := holdGPU(t.Context(), in, io.Discard, gpulease.Entry{Model: "a"}, time.Second); err != nil {
		t.Errorf("inside a run: %v", err)
	}
}
