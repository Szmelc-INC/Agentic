// Package all links every built-in provider into the binary. A new provider
// package adds one blank import here.
package all

import (
	_ "github.com/Szmelc-INC/Agentic/internal/provider/claude"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/gemini"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/groq"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/ollama"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/openrouter"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/szmelcrouter"
	_ "github.com/Szmelc-INC/Agentic/internal/provider/zai"
)
