package tts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const (
	loadLimit  = 10 * time.Minute // the first load may download the model
	quietLimit = 2 * time.Minute  // longest wait for the next piece of audio
	watchEvery = 2 * time.Second
)

// ErrBlocked means the GPU engine may not run now; the text says why.
type ErrBlocked struct{ Why string }

func (e ErrBlocked) Error() string { return e.Why }

type slot struct {
	e    Engine
	turn chan struct{} // one request at a time per engine

	mu   sync.Mutex
	w    *worker
	busy bool
	last time.Time
}

// Pool owns the workers: loads them on demand, unloads idle ones, clears the GPU when it is not ours.
type Pool struct {
	cfg   Config
	log   io.Writer
	slots map[string]*slot

	blocked func(context.Context) string // GPUBlocked; tests swap these
	command func(Engine) ([]string, error)
	free    func() (uint64, bool)
	lock    func() (*os.File, error)
	now     func() time.Time
}

// NewPool starts nothing yet.
func NewPool(cfg Config, log io.Writer) *Pool {
	p := &Pool{cfg: cfg, log: log, slots: map[string]*slot{}, blocked: GPUBlocked, command: Engine.command,
		free: func() (uint64, bool) { return freeVRAM(vramGlob) }, lock: lockGPU, now: time.Now}
	for n, e := range Engines {
		p.slots[n] = &slot{e: e, turn: make(chan struct{}, 1)}
	}
	return p
}

// Order is what to try for an engine name: auto prefers the GPU engine and always ends with the CPU engine.
func (p *Pool) Order(name string) ([]Engine, error) {
	if name == "" {
		name = p.cfg.Engine
	}
	if name != Auto && name != "" {
		e, ok := Engines[name]
		if !ok {
			return nil, fmt.Errorf("unknown engine %q (have %v)", name, EngineNames())
		}
		return []Engine{e}, nil
	}
	var out []Engine
	if e, ok := Engines[p.cfg.GPUEngine]; ok && e.Ready() {
		out = append(out, e)
	}
	return append(out, Engines[p.cfg.CPUEngine]), nil
}

// Say runs one request on one engine. emit gets the PCM pieces with their sample rate.
func (p *Pool) Say(ctx context.Context, e Engine, q request, emit func(rate int, pcm []byte) error) error {
	s := p.slots[e.Name]
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.turn }()
	if e.GPU {
		if why := p.blocked(ctx); why != "" {
			return ErrBlocked{why}
		}
	}
	w, err := p.worker(s)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.busy = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.busy, s.last = false, p.now()
		s.mu.Unlock()
	}()
	return w.say(q, func(b []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return emit(w.rate, b)
	})
}

// worker returns the loaded worker of a slot or loads it. The caller holds the slot's turn.
func (p *Pool) worker(s *slot) (*worker, error) {
	s.mu.Lock()
	w := s.w
	s.mu.Unlock()
	if w != nil && !w.dead() {
		return w, nil
	}
	if w != nil {
		<-w.gone // its memory and lock are released
	}
	argv, err := p.command(s.e)
	if err != nil {
		return nil, err
	}
	var lock *os.File
	if s.e.GPU {
		if free, ok := p.free(); ok && free < s.e.NeedVRAM {
			return nil, ErrBlocked{fmt.Sprintf("only %.1f GB of video memory free, %s needs %.1f GB", float64(free)/1e9, s.e.Name, float64(s.e.NeedVRAM)/1e9)}
		}
		if lock, err = p.lock(); err != nil {
			return nil, ErrBlocked{err.Error()}
		}
	}
	t0 := p.now()
	stop := make(chan struct{})
	// The gate also counts while the model loads.
	w, err = startWorker(argv, p.log, loadLimit, quietLimit, lock, func(w *worker) {
		if s.e.GPU {
			go p.guard(w, stop)
		}
	})
	close(stop)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.e.Name, err)
	}
	fmt.Fprintf(p.log, "%s loaded in %.1fs\n", s.e.Name, p.now().Sub(t0).Seconds())
	s.mu.Lock()
	s.w, s.last = w, p.now()
	s.mu.Unlock()
	return w, nil
}

func (p *Pool) guard(w *worker, stop <-chan struct{}) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if why := p.blocked(context.Background()); why != "" {
				w.kill(why)
				return
			}
		}
	}
}

// Step is one round of the watcher: yield the GPU, unload what is idle.
func (p *Pool) Step(ctx context.Context) {
	for _, s := range p.slots {
		s.mu.Lock()
		w, idle := s.w, !s.busy && p.now().Sub(s.last) > p.cfg.idle(s.e)
		s.mu.Unlock()
		if w == nil || w.dead() {
			continue
		}
		why := ""
		if s.e.GPU {
			why = p.blocked(ctx)
		}
		if why == "" && idle {
			// Take the turn, so that no request gets a worker that is being unloaded.
			select {
			case s.turn <- struct{}{}:
				w.kill("idle")
				<-s.turn
				fmt.Fprintf(p.log, "%s unloaded: idle\n", s.e.Name)
			default:
			}
			continue
		}
		if why != "" {
			w.kill(why)
			fmt.Fprintf(p.log, "%s unloaded: %s\n", s.e.Name, why)
		}
	}
}

// Watch runs Step until ctx ends, then stops every worker.
func (p *Pool) Watch(ctx context.Context) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, s := range p.slots {
				s.mu.Lock()
				if s.w != nil {
					s.w.kill("the server stops")
				}
				s.mu.Unlock()
			}
			return
		case <-t.C:
			p.Step(ctx)
		}
	}
}

// EngineState is one row of `tts engines` and /health.
type EngineState struct {
	Name    string   `json:"name"`
	About   string   `json:"about"`
	License string   `json:"license"`
	GPU     bool     `json:"gpu"`
	Ready   bool     `json:"installed"`
	Loaded  bool     `json:"loaded"`
	Blocked string   `json:"blocked,omitempty"` // GPU engines: why it may not run now
	Voices  []string `json:"voices"`
}

// States describes all engines.
func (p *Pool) States(ctx context.Context) []EngineState {
	var out []EngineState
	for _, n := range EngineNames() {
		s := p.slots[n]
		s.mu.Lock()
		loaded := s.w != nil && !s.w.dead()
		s.mu.Unlock()
		st := EngineState{Name: n, About: s.e.About, License: s.e.License, GPU: s.e.GPU, Ready: s.e.Ready(), Loaded: loaded, Voices: s.e.Voices()}
		if s.e.GPU {
			st.Blocked = p.blocked(ctx)
		}
		out = append(out, st)
	}
	return out
}

func isRequestError(err error) bool { return errors.As(err, new(errRequest)) }
