package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Client talks to a tts server.
type Client struct {
	Base string // http://host:port
	Key  string
}

// NewClient is for the configured server.
func NewClient(c Config) Client { return Client{Base: "http://" + c.Listen, Key: c.APIKey} }

// Health is GET /health.
type Health struct {
	Status  string        `json:"status"`
	Version string        `json:"version"`
	PID     int           `json:"pid"`
	Engine  string        `json:"engine"`
	Engines []EngineState `json:"engines"`
}

func (c Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	defer res.Body.Close()
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&e) != nil || e.Error.Message == "" {
		return nil, fmt.Errorf("%s answers %s; is it a tts server?", c.Base, res.Status)
	}
	if e.Error.Code == "engine_blocked" {
		return nil, ErrBlocked{e.Error.Message}
	}
	return nil, errors.New(e.Error.Message)
}

// Health asks the server for its state.
func (c Client) Health(ctx context.Context) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var h Health
	res, err := c.do(ctx, "GET", "/health", nil)
	if err != nil {
		return h, err
	}
	defer res.Body.Close()
	return h, json.NewDecoder(res.Body).Decode(&h)
}

// Speak returns the audio stream; the caller closes it.
func (c Client) Speak(ctx context.Context, q Speech) (*http.Response, error) {
	return c.do(ctx, "POST", "/v1/audio/speech", q)
}

// Ensure starts `tts serve` in the background when nothing listens yet. It ends itself when unused.
func (c Client) Ensure(ctx context.Context) error {
	_, err := c.Health(ctx)
	if err == nil || !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log := LogPath()
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(exe, "serve", "--exit-idle", "1h")
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	for i := 0; i < 100; i++ {
		if _, err = c.Health(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("the server did not start (log: %s): %w", log, err)
}

// LogPath is the log of a server that `tts say` started.
func LogPath() string { return filepath.Join(StateDir(), "serve.log") }
