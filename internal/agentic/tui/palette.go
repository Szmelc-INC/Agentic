package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/Agentic/internal/budget/ui"
)

// One color per provider, the same in every tab and section. Text colors for the dark background
// (contrast at least 4.5:1 on #0b0b0b), never purple, never the danger red. Overrides:
// "colors": {"providers": {"claude": "#…"}} in the claude-budget config, by canonical name.
var providerColors = map[string]string{
	"claude":     "#d97757",
	"wrapi":      "#2fb3a8",
	"ollama":     "#8bbf5a",
	"zai":        "#e0b84c",
	"google":     "#6ea3f5",
	"router":     "#a3a9b0",
	"codex":      "#e8e8e8",
	"openrouter": "#7fc4dd",
	"groq":       "#c9a27a",
}

// providerAliases map other names of a provider (lanes, CLIs, model families) to its canonical one.
var providerAliases = map[string]string{
	"anthropic": "claude", "claude-code": "claude",
	"local": "ollama", "qwen": "ollama",
	"glm": "zai", "z.ai": "zai", "zcode": "zai",
	"gemini": "google", "gemini-cli": "google",
	"szmelcrouter": "router", "szmelc-router": "router", "freellm": "router",
	"openai": "codex",
}

// canonProvider is the palette name of a provider, lane or harness ("router-glm" → "zai"; unknown names stay).
func canonProvider(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "router-")
	if a, ok := providerAliases[n]; ok {
		return a
	}
	return n
}

// providerStyle is the text style of a provider (silver for one without a color).
func providerStyle(st ui.Styles, name string) lipgloss.Style {
	n := canonProvider(name)
	if c := st.C.Providers[n]; c != "" {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(c))
	}
	if c, ok := providerColors[n]; ok {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(c))
	}
	return st.Silver
}
