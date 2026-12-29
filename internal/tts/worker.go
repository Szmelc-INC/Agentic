package tts

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// request is one line to worker.py.
type request struct {
	Text  string `json:"text"`
	Lang  string `json:"lang"`
	Voice string `json:"voice"`
}

// worker is a running worker.py. say calls must not overlap.
type worker struct {
	rate  int
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	lock  *os.File // GPU lock, nil for CPU engines
	timer time.Duration
	once  sync.Once
	mu    sync.Mutex
	why   string // why it was killed
	gone  chan struct{}
}

const maxFrame = 1 << 28

// errRequest means the worker refused one request but lives on.
type errRequest struct{ msg string }

func (e errRequest) Error() string { return e.msg }

// startWorker runs argv and waits until its model is loaded; it takes over lock. quiet is the longest silence it may keep.
func startWorker(argv []string, log io.Writer, load, quiet time.Duration, lock *os.File, started func(*worker)) (*worker, error) {
	fail := func(err error) (*worker, error) {
		if lock != nil {
			lock.Close()
		}
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = log
	// Own group, so the kill also reaches helpers. If the server dies, the closed pipes end the worker.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	w := &worker{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<16), lock: lock, timer: load, gone: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	if started != nil {
		started(w)
	}
	kind, b, err := w.frame()
	if err != nil {
		w.kill("it failed to start")
		return nil, err
	}
	var ready struct {
		Rate int `json:"rate"`
	}
	if kind == 'X' {
		w.kill("it failed to load")
		return nil, errors.New(string(b))
	}
	if err := json.Unmarshal(b, &ready); err != nil || kind != 'R' || ready.Rate <= 0 {
		w.kill("bad greeting")
		return nil, fmt.Errorf("worker: bad greeting %q", b)
	}
	w.rate, w.timer = ready.Rate, quiet
	return w, nil
}

// frame reads one frame; a worker silent for too long is killed.
func (w *worker) frame() (byte, []byte, error) {
	t := time.AfterFunc(w.timer, func() { w.kill("no answer for " + w.timer.String()) })
	defer t.Stop()
	var h [5]byte
	if _, err := io.ReadFull(w.out, h[:]); err != nil {
		return 0, nil, w.died(err)
	}
	n := binary.LittleEndian.Uint32(h[1:])
	if n > maxFrame {
		w.kill("broken frame")
		return 0, nil, w.died(errors.New("broken frame"))
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(w.out, b); err != nil {
		return 0, nil, w.died(err)
	}
	return h[0], b, nil
}

func (w *worker) died(err error) error {
	w.kill("it exited")
	w.mu.Lock()
	defer w.mu.Unlock()
	return fmt.Errorf("worker stopped: %s (%w)", w.why, err)
}

// say streams the PCM of one request to emit. When emit fails (the client left) the rest is read and dropped,
// which is cheaper than loading the model again.
func (w *worker) say(q request, emit func([]byte) error) error {
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	if _, err := w.in.Write(append(b, '\n')); err != nil {
		return w.died(err)
	}
	var lost error
	for {
		kind, b, err := w.frame()
		switch {
		case err != nil:
			return err
		case kind == 'E':
			return lost
		case kind == 'X':
			return errRequest{string(b)}
		case kind == 'A' && lost == nil && len(b) > 0:
			lost = emit(b)
		}
	}
}

// kill ends the process and with it every byte of its (video) memory.
func (w *worker) kill(why string) {
	w.once.Do(func() {
		w.mu.Lock()
		w.why = why
		w.mu.Unlock()
		_ = syscall.Kill(-w.cmd.Process.Pid, syscall.SIGKILL)
		go func() {
			_ = w.cmd.Wait()
			if w.lock != nil {
				w.lock.Close()
			}
			close(w.gone)
		}()
	})
}

func (w *worker) dead() bool {
	select {
	case <-w.gone:
		return true
	default:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.why != ""
}
