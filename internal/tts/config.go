// Package tts is local text to speech: an OpenAI-compatible server that runs one Python worker per
// engine, keeps the GPU engine under the quiet gate and falls back to the CPU engine.
package tts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Auto picks the GPU engine when the card is free, else the CPU engine.
const Auto = "auto"

// Config is ~/.config/tts/config.json; missing fields keep their defaults.
type Config struct {
	Listen    string `json:"listen"`     // host:port; anything but loopback needs api_key
	APIKey    string `json:"api_key"`    // when set, requests need "Authorization: Bearer KEY"
	Engine    string `json:"engine"`     // auto, or one engine for every request that names none
	GPUEngine string `json:"gpu_engine"` // what auto uses on the GPU ("" = never the GPU)
	CPUEngine string `json:"cpu_engine"` // what auto uses otherwise
	Lang      string `json:"lang"`       // pl, en: when the text gives no hint
	Voice     string `json:"voice"`      // "" = the engine's default
	GPUIdle   string `json:"gpu_idle"`   // unload the GPU engine after this long without a request
	CPUIdle   string `json:"cpu_idle"`
	Player    string `json:"player"` // command that plays a WAV file from stdin; "" = first of mpv, ffplay, pw-play
}

// DefaultConfig is used without a config file.
func DefaultConfig() Config {
	return Config{Listen: "127.0.0.1:8177", Engine: Auto, CPUEngine: "supertonic", Lang: "pl", GPUIdle: "3m", CPUIdle: "30m"}
}

func xdg(env string, fallback ...string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return filepath.Join(d, "tts")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(append(append([]string{home}, fallback...), "tts")...)
}

// ConfigPath is $TTS_CONFIG or ~/.config/tts/config.json.
func ConfigPath() string {
	if p := os.Getenv("TTS_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "config.json")
}

// DataDir holds the engines' virtualenvs, StateDir the logs and locks.
func DataDir() string  { return xdg("XDG_DATA_HOME", ".local", "share") }
func StateDir() string { return xdg("XDG_STATE_HOME", ".local", "state") }

// LoadConfig reads path over the defaults; a missing file is fine.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, c.Check()
}

// InitConfig writes the defaults to path; an existing file is an error. 0600: it may hold a key.
func InitConfig(path string) error {
	b, err := json.MarshalIndent(DefaultConfig(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// Check validates what a typo could break.
func (c Config) Check() error {
	for _, n := range []string{c.Engine, c.GPUEngine, c.CPUEngine} {
		if _, ok := Engines[n]; !ok && n != "" && n != Auto {
			return fmt.Errorf("config: unknown engine %q (have %v)", n, EngineNames())
		}
	}
	if e, ok := Engines[c.CPUEngine]; !ok || e.GPU {
		return fmt.Errorf("config: cpu_engine %q is not a CPU engine", c.CPUEngine)
	}
	for _, d := range []string{c.GPUIdle, c.CPUIdle} {
		if v, err := time.ParseDuration(d); err != nil || v <= 0 {
			return fmt.Errorf("config: bad idle time %q (like 3m)", d)
		}
	}
	if c.Lang != "pl" && c.Lang != "en" {
		return fmt.Errorf("config: lang %q (pl or en)", c.Lang)
	}
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("config: listen: %w", err)
	}
	if c.APIKey == "" && !loopback(host) {
		return fmt.Errorf("config: listen %s is reachable from the network: set api_key first", c.Listen)
	}
	return nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (c Config) idle(e Engine) time.Duration {
	s := c.CPUIdle
	if e.GPU {
		s = c.GPUIdle
	}
	d, _ := time.ParseDuration(s)
	return d
}
