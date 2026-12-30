// Package config loads ~/.config/army/config.toml. Every key is optional;
// missing keys keep the defaults from Default().
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Colors are hex strings (Szmelc palette by default, never purple).
type Colors struct {
	Accent     string `toml:"accent"`      // fills, white text on top
	AccentText string `toml:"accent_text"` // text and links on dark
	Danger     string `toml:"danger"`
	DangerText string `toml:"danger_text"`
	Silver     string `toml:"silver"`
	Highlight  string `toml:"highlight"` // aquamarine, black text, 1-2 per screen
	Bg         string `toml:"bg"`
	Panel      string `toml:"panel"`
	Raised     string `toml:"raised"`
	Line       string `toml:"line"`
	Dim        string `toml:"dim"`
}

// Config is the whole user config.
type Config struct {
	Roster        string             `toml:"roster"`          // user roster overlay (TOML), merged over the built-in one
	Ledger        string             `toml:"ledger"`          // shared quota ledger (JSON, flock'd)
	AtomicLedger  string             `toml:"atomic_ledger"`   // read-only import of ATOMIC's gemini-ledger.json ("" = off)
	Timezone      string             `toml:"timezone"`        // where "09:00" reset times live
	RetryFactor   float64            `toml:"retry_factor"`    // requests × this for retries
	MaxPack       int                `toml:"max_pack"`        // pack cap until a bigger pack is proven
	MinQuality    float64            `toml:"min_quality"`     // plan: a worker below this is never the whole job
	TopShare      float64            `toml:"top_share"`       // plan: share of items reserved for strong workers
	PromptChars   int                `toml:"prompt_chars"`    // plan default: prompt template size
	AnswerTokens  int                `toml:"answer_tokens"`   // plan default: tokens per answer per item
	CharsPerToken map[string]float64 `toml:"chars_per_token"` // by --lang
	Colors        Colors             `toml:"colors"`
}

// Default is the built-in config.
func Default() Config {
	return Config{
		Roster:       filepath.Join(Dir(), "roster.toml"),
		Ledger:       filepath.Join(StateDir(), "ledger.json"),
		AtomicLedger: "", // set atomic_ledger in config.toml to import a gemini-ledger.json
		Timezone:     "Europe/Warsaw",
		RetryFactor:  1.15,
		MaxPack:      8,
		MinQuality:   0.85,
		TopShare:     0.10,
		PromptChars:  3400,
		AnswerTokens: 900,
		CharsPerToken: map[string]float64{
			"code": 2.7, // measured, technical text and code
			"pl":   3.5, // measured, Polish prose
			"en":   4.0, // not measured: the usual rule of thumb
		},
		Colors: Colors{
			Accent:     "#105c5c",
			AccentText: "#1f8a8a",
			Danger:     "#750f0f",
			DangerText: "#b83a3a",
			Silver:     "#c0c0c0",
			Highlight:  "#7fffd4",
			Bg:         "#0b0b0b",
			Panel:      "#131313",
			Raised:     "#1b1b1b",
			Line:       "#262626",
			Dim:        "#6c6c6c",
		},
	}
}

// Home is $HOME (or "." when unset).
func Home() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "."
}

// Dir is the config directory.
func Dir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(Home(), ".config")
	}
	return filepath.Join(dir, "army")
}

// Path is the config file location.
func Path() string { return filepath.Join(Dir(), "config.toml") }

// StateDir holds the ledger.
func StateDir() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		dir = filepath.Join(Home(), ".local", "state")
	}
	return filepath.Join(dir, "army")
}

// DiscoveredPath is the cache of workers found on this machine (`army roster --sync`).
func DiscoveredPath() string { return filepath.Join(StateDir(), "discovered.json") }

// Expand resolves a leading "~/".
func Expand(p string) string {
	if p == "~" {
		return Home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(Home(), p[2:])
	}
	return p
}

// Load reads path ("" = Path()). A missing file is not an error; unknown keys are.
func Load(path string) (Config, error) {
	c := Default()
	if path == "" {
		path = Path()
	}
	md, err := toml.DecodeFile(path, &c)
	if errors.Is(err, os.ErrNotExist) {
		return c.withEnv(), nil
	}
	if err != nil {
		return c, fmt.Errorf("config %s: %w", path, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		var keys []string
		for _, k := range und {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		return c, fmt.Errorf("config %s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	c.Roster, c.Ledger, c.AtomicLedger = Expand(c.Roster), Expand(c.Ledger), Expand(c.AtomicLedger)
	return c.withEnv(), c.Validate()
}

// withEnv applies ARMY_LEDGER / ARMY_ROSTER (scripts and tests point them at their own files).
func (c Config) withEnv() Config {
	if v := os.Getenv("ARMY_LEDGER"); v != "" {
		c.Ledger = Expand(v)
	}
	if v := os.Getenv("ARMY_ROSTER"); v != "" {
		c.Roster = Expand(v)
	}
	return c
}

// Validate rejects values that would make plans meaningless.
func (c Config) Validate() error {
	switch {
	case c.RetryFactor < 1 || c.RetryFactor > 3:
		return fmt.Errorf("retry_factor %.2f: want 1.0-3.0", c.RetryFactor)
	case c.MaxPack < 1 || c.MaxPack > 200:
		return fmt.Errorf("max_pack %d: want 1-200", c.MaxPack)
	case c.MinQuality < 0 || c.MinQuality > 1:
		return fmt.Errorf("min_quality %.2f: want 0-1", c.MinQuality)
	case c.TopShare < 0 || c.TopShare > 1:
		return fmt.Errorf("top_share %.2f: want 0-1", c.TopShare)
	case c.PromptChars < 0 || c.AnswerTokens < 1:
		return errors.New("prompt_chars must be >= 0 and answer_tokens >= 1")
	}
	for k, v := range c.CharsPerToken {
		if v <= 0 {
			return fmt.Errorf("chars_per_token.%s must be > 0", k)
		}
	}
	return nil
}

// Location is the configured time zone (Local if it cannot be loaded).
func (c Config) Location() *time.Location {
	if loc, err := time.LoadLocation(c.Timezone); err == nil {
		return loc
	}
	return time.Local
}

// Sample is a commented config file with every key at its default.
func Sample() string {
	d := Default()
	return fmt.Sprintf(`# army config (all keys optional). Path: %s
roster        = %q   # your roster overlay, merged over the built-in one
ledger        = %q   # shared quota ledger; env ARMY_LEDGER overrides
atomic_ledger = %q   # read-only ATOMIC import ("" = off)
timezone      = %q
retry_factor  = %.2f   # requests x this for retries
max_pack      = %d      # items per request until a bigger pack is proven
min_quality   = %.2f   # a worker below this never gets the whole job
top_share     = %.2f   # share of items kept for strong workers
prompt_chars  = %d
answer_tokens = %d

[chars_per_token]
code = 2.7
pl   = 3.5
en   = 4.0

[colors]
accent = %q
accent_text = %q
danger = %q
danger_text = %q
silver = %q
highlight = %q
line = %q
dim = %q
`, Path(), d.Roster, d.Ledger, d.AtomicLedger, d.Timezone, d.RetryFactor, d.MaxPack, d.MinQuality, d.TopShare,
		d.PromptChars, d.AnswerTokens, d.Colors.Accent, d.Colors.AccentText, d.Colors.Danger, d.Colors.DangerText,
		d.Colors.Silver, d.Colors.Highlight, d.Colors.Line, d.Colors.Dim)
}
