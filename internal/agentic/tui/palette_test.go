package tui

import (
	"math"
	"strconv"
	"testing"

	"github.com/charmbracelet/lipgloss"

	bconfig "github.com/Szmelc-INC/Agentic/internal/budget/config"
	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

func rgb(t *testing.T, hex string) (r, g, b float64) {
	t.Helper()
	n, err := strconv.ParseUint(hex[1:], 16, 32)
	if err != nil || len(hex) != 7 {
		t.Fatalf("bad color %q", hex)
	}
	return float64(n>>16) / 255, float64(n>>8&255) / 255, float64(n&255) / 255
}

func luminance(t *testing.T, hex string) float64 {
	r, g, b := rgb(t, hex)
	lin := func(c float64) float64 {
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

func hueSat(t *testing.T, hex string) (h, s float64) {
	r, g, b := rgb(t, hex)
	hi, lo := max(r, g, b), min(r, g, b)
	d := hi - lo
	if d == 0 {
		return 0, 0
	}
	switch hi {
	case r:
		h = math.Mod((g-b)/d+6, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	return h * 60, d / hi
}

func TestProviderColors(t *testing.T) {
	c := bconfig.Default().Colors
	seen := map[string]string{c.DangerText: "danger", c.Danger: "danger fill", c.Silver: "silver", c.Dim: "dim"}
	for name, hex := range providerColors {
		if o, dup := seen[hex]; dup {
			t.Errorf("%s has the color of %s", name, o)
		}
		seen[hex] = name
		if k := (luminance(t, hex) + 0.05) / (luminance(t, c.Bg) + 0.05); k < 4.5 {
			t.Errorf("%s %s: contrast %.1f on %s, want 4.5", name, hex, k, c.Bg)
		}
		if h, s := hueSat(t, hex); s > 0.15 && h > 245 && h < 335 {
			t.Errorf("%s %s is purple (hue %.0f)", name, hex, h)
		}
	}
	for alias, name := range providerAliases {
		if _, ok := providerColors[name]; !ok {
			t.Errorf("alias %s → %s has no color", alias, name)
		}
	}
	for in, want := range map[string]string{"router-glm": "zai", "Gemini": "google", "local": "ollama", "router": "router", "nobody": "nobody"} {
		if got := canonProvider(in); got != want {
			t.Errorf("canonProvider(%q) = %q, want %q", in, got, want)
		}
	}
	c.Providers = map[string]string{"zai": "#ffffff"}
	st := ui.New(c)
	if got := providerStyle(st, "glm").GetForeground(); got != lipgloss.Color("#ffffff") {
		t.Errorf("config override ignored: %v", got)
	}
	if got := providerStyle(st, "claude").GetForeground(); got != lipgloss.Color(providerColors["claude"]) {
		t.Errorf("claude: %v", got)
	}
}
