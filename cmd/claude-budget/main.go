// Command claude-budget tracks Claude Code 5h/7d usage limits and plans agent load.
package main

import (
	"os"

	"github.com/Szmelc-INC/Agentic/internal/budget/cli"
)

func main() { os.Exit(cli.Execute()) }
