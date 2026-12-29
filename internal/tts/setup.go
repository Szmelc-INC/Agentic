package tts

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Setup installs an engine into its own virtualenv with uv and loads it once, which downloads the model.
func Setup(e Engine, out io.Writer) error {
	run := func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Stdout, cmd.Stderr = out, out
		cmd.Env = append(os.Environ(), "UV_HTTP_TIMEOUT=600")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s: %w", name, args[0], err)
		}
		return nil
	}
	if _, err := exec.LookPath("uv"); err != nil {
		return fmt.Errorf("uv is needed to install the engines (https://docs.astral.sh/uv/): %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(e.Dir()), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(e.python()); err != nil {
		if err := run("uv", "venv", "-p", "3.12", e.Dir()); err != nil {
			return err
		}
	}
	if err := run("uv", append([]string{"pip", "install", "-p", e.python()}, e.Packages...)...); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(e.Dir(), ".tts-ok"), []byte(strings.Join(e.Packages, "\n")), 0o644); err != nil {
		return err
	}
	argv, err := e.command()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "loading %s once (the first time downloads the model)\n", e.Name)
	w, err := startWorker(argv, out, loadLimit, quietLimit, nil, nil)
	if err != nil {
		return err
	}
	w.kill("setup is done")
	return nil
}
