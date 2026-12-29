package tts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/sys"
)

// GPUBlocked says why the card is not ours right now, "" when it is free: the quiet gate is closed or
// ollama holds a model (one model on the card at a time). It only looks, it never stops anything.
func GPUBlocked(ctx context.Context) string {
	g := gpugate.Current(ctx, gpugate.StatePath(), gpugate.StateDir(), gpugate.DefaultProbe(), time.Now())
	if !g.Open {
		return "the GPU gate is closed (" + g.Reason + ")"
	}
	return ollamaBusy(ctx, ollamaURL())
}

func ollamaURL() string {
	h := os.Getenv("OLLAMA_HOST")
	h = strings.TrimSuffix(strings.TrimPrefix(h, "http://"), "/")
	if h == "" || strings.HasPrefix(h, "0.0.0.0") || strings.Contains(h, "://") {
		h = "127.0.0.1:11434"
	}
	if !strings.Contains(h, ":") {
		h += ":11434"
	}
	return "http://" + h
}

func ollamaBusy(ctx context.Context, base string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/api/ps", nil)
	if err != nil {
		return err.Error()
	}
	res, err := http.DefaultClient.Do(req)
	if sys.Refused(err) {
		return "" // not running
	}
	if err != nil {
		return "ollama does not answer"
	}
	defer res.Body.Close()
	var ps struct {
		Models []struct {
			Name string `json:"name"`
			VRAM int64  `json:"size_vram"`
		} `json:"models"`
	}
	if err := json.NewDecoder(res.Body).Decode(&ps); err != nil {
		return "ollama's answer is unreadable"
	}
	for _, m := range ps.Models {
		if m.VRAM > 0 {
			return "ollama holds " + m.Name
		}
	}
	return ""
}

// freeVRAM is that of the biggest card (amdgpu sysfs); ok is false when no card reports it.
func freeVRAM(glob string) (free uint64, ok bool) {
	var best uint64
	files, _ := filepath.Glob(glob)
	read := func(p string) uint64 {
		b, _ := os.ReadFile(p)
		n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return n
	}
	for _, f := range files {
		if total := read(f); total > best {
			best, ok = total, true
			free = total - min(total, read(strings.TrimSuffix(f, "total")+"used"))
		}
	}
	return free, ok
}

const vramGlob = "/sys/class/drm/card*/device/mem_info_vram_total"

// lockGPU makes sure only one GPU worker of `tts` exists on the machine.
func lockGPU() (*os.File, error) {
	p := filepath.Join(StateDir(), "gpu.lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if ok, err := sys.TryLock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", p, err)
	} else if !ok {
		f.Close()
		return nil, fmt.Errorf("another tts server uses the GPU")
	}
	return f, nil
}
