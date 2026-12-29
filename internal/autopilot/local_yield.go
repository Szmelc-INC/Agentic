package autopilot

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/gpulease"
	"github.com/Szmelc-INC/Agentic/internal/provider/ollama"
)

// Ollama swaps models on request: two programs asking for two models evict
// each other's on every turn, and each waits for the other's answer plus a
// load of ~20 GB. The lane is the one that can wait, so it gives way.

// GPUModel is a model ollama holds on the GPU.
type GPUModel struct {
	Name    string
	Expires string // keep-alive end; ollama moves it with every request
}

// loadedModels asks ollama's /api/ps.
func loadedModels(ctx context.Context) ([]GPUModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ollama.Host(os.Getenv("OLLAMA_HOST"))+"/api/ps", nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama /api/ps: %s", res.Status)
	}
	var ps struct {
		Models []struct {
			Name    string `json:"name"`
			VRAM    int64  `json:"size_vram"`
			Expires string `json:"expires_at"`
		} `json:"models"`
	}
	if err := json.NewDecoder(res.Body).Decode(&ps); err != nil {
		return nil, fmt.Errorf("ollama /api/ps: %w", err)
	}
	var out []GPUModel
	for _, m := range ps.Models {
		if m.VRAM > 0 {
			out = append(out, GPUModel{Name: m.Name, Expires: cmp.Or(m.Expires, "-")})
		}
	}
	return out, nil
}

// leasedAway is a lease on the GPU, held or waited for, that does not go with
// the lane's model. The lane's own runs hold theirs through WrAPI's server.
func (e *Engine) leasedAway() (gpulease.Entry, bool) {
	if e.Leases == nil {
		return gpulease.Entry{}, false
	}
	for _, l := range e.Leases() {
		if !l.Fits(e.Cfg.Local.Model) {
			return l, true
		}
	}
	return gpulease.Entry{}, false
}

// localGate is the GPU gate as the lane sees it: closed too while another
// program holds or waits for a lease on the GPU for something else than the
// lane's model, or uses another model without one. Not in use = its expiry did not move for `yield`;
// a longer single answer looks idle, then the lane only queues behind it.
// After it is gone the gate counts as open since it was last seen, so
// resume_after debounces the lane as after a game. An ollama that does not
// answer closes nothing: the runs have their own patience for that. record
// keeps what was seen (needs the lane's lock); a status view only looks.
func (e *Engine) localGate(ctx context.Context, record bool) gpugate.State {
	g := e.GateState(ctx)
	yield := e.Cfg.Local.yieldAfter()
	if !g.Open || yield <= 0 {
		return g
	}
	now := e.St.Now()
	if l, away := e.leasedAway(); away {
		if record {
			_ = e.St.Put("local/leased", now.Unix())
		}
		g.Open, g.Reason, g.Since = false, "lease:"+l.Owner, l.Since
		return g
	}
	if last := time.Unix(e.St.Int("local/leased", 0), 0); last.After(g.Since) {
		g.Since = last
	}
	if e.Loaded == nil {
		return g
	}
	models, err := e.Loaded(ctx)
	if err != nil {
		return g
	}
	var key, expires string // the other model seen last
	var moved, seen int64   // when its expiry last moved, when it last held the lane back
	if f := strings.Fields(e.St.Get("local/foreign")); len(f) == 4 {
		key, expires = f[0], f[1]
		_, _ = fmt.Sscan(f[2], &moved)
		_, _ = fmt.Sscan(f[3], &seen)
	}
	for _, m := range models {
		if gpulease.SameModel(m.Name, e.Cfg.Local.Model) || strings.Contains(strings.ToLower(m.Name), "embed") {
			continue // its own, or a small embedding model that is done in seconds (wrapi's memory search)
		}
		if m.Name != key || m.Expires != expires {
			key, expires, moved = m.Name, m.Expires, now.Unix()
		}
		busy := now.Sub(time.Unix(moved, 0)) < yield
		if busy {
			seen = now.Unix()
		}
		if record {
			_ = e.St.Put("local/foreign", fmt.Sprintf("%s %s %d %d", key, expires, moved, seen))
		}
		if busy {
			g.Open, g.Reason, g.Since = false, "model:"+m.Name, time.Unix(moved, 0)
			return g
		}
		break // one model at a time: there is no second one to look at
	}
	if last := time.Unix(seen, 0); seen > 0 && last.After(g.Since) {
		g.Since = last
	}
	return g
}
