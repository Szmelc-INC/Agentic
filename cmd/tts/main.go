// Command tts is local text to speech with an OpenAI-compatible server.
package main

import (
	"os"

	"github.com/Szmelc-INC/Agentic/internal/tts/cli"
)

func main() { os.Exit(cli.Execute()) }
